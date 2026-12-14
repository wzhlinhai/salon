package filler

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/rotation"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

type rotationFill struct {
	outcome
	slots slotfill.RotationSlots

	staffID   uuid.UUID
	staffName string
	queueID   uuid.UUID
	queueName string
}

func cloneRotationSlots(in slotfill.RotationSlots) slotfill.RotationSlots {
	out := in
	if in.Staff != nil {
		s := *in.Staff
		out.Staff = &s
	}
	if in.Queue != nil {
		q := *in.Queue
		out.Queue = &q
	}
	if in.Minutes != nil {
		m := *in.Minutes
		out.Minutes = &m
	}
	return out
}

func (f *rotationFill) card() slotfill.FillCard {
	slots := f.slots
	return slotfill.FillCard{Op: slotfill.OpFillRotation, Rotation: &slots}
}

// fillRotation 解析轮牌到岗、离岗、临时休息、结束休息槽位：自动解析员工（支持「我」）和默认/指定轮牌队列，
// 全部确定后交由员工对话直接执行器（ADR-0014）或在非对话场景起草。
func fillRotation(ctx context.Context, env ops.Env, registry *ops.Registry, in slotfill.RotationSlots) (*FillResult, error) {
	f := &rotationFill{slots: cloneRotationSlots(in)}
	if f.slots.Staff == nil {
		f.miss("staff", "哪位员工？")
	} else {
		got, err := f.staffSlot(ctx, env, f.slots.Staff, "staff")
		if err != nil {
			return nil, err
		}
		if got != nil {
			f.staffID, f.staffName = got.id, got.label
		}
	}
	if f.slots.Action == "rest" && f.slots.Minutes == nil {
		f.miss("minutes", "休息多少分钟？")
	}
	if err := f.resolveQueue(ctx, env); err != nil {
		return nil, err
	}
	if out := f.unresolved(f.card()); out != nil {
		return out, nil
	}
	var op string
	var params any
	var summary string
	switch f.slots.Action {
	case "join":
		op = "join_rotation"
		params = rotation.JoinRotationInput{QueueID: f.queueID, StaffID: f.staffID}
		summary = fmt.Sprintf("到岗加入轮牌：%s（%s）", f.staffName, f.queueName)
	case "leave":
		op = "leave_rotation"
		params = rotation.LeaveRotationInput{QueueID: f.queueID, StaffID: f.staffID}
		summary = fmt.Sprintf("轮牌离岗：%s（%s）", f.staffName, f.queueName)
	case "rest":
		op = "rest_staff"
		params = rotation.RestStaffInput{QueueID: f.queueID, StaffID: f.staffID, Minutes: *f.slots.Minutes}
		summary = fmt.Sprintf("临时休息：%s 休息 %d 分钟（%s）", f.staffName, *f.slots.Minutes, f.queueName)
	case "end_rest":
		op = "end_rest"
		params = rotation.EndRestInput{QueueID: f.queueID, StaffID: f.staffID}
		summary = fmt.Sprintf("结束休息：%s（%s）", f.staffName, f.queueName)
	default:
		return nil, &ops.ToolError{Messages: []string{"action 只能是 join、leave、rest 或 end_rest"}}
	}
	if f.slots.Summary != "" {
		summary = f.slots.Summary
	}
	return finishDraftOrDirect(ctx, env, registry, op, params, f.slots.Utterance, summary)
}

// resolveQueue 解析轮牌队列：给了编号只认它；给了名称按全名→包含在启用队列里找；
// 没给队列名时，优先找该员工所在的启用队列，唯一就自动选中，多个出点选卡片。
func (f *rotationFill) resolveQueue(ctx context.Context, env ops.Env) error {
	queues, err := env.Q.ListRotationQueues(ctx, env.Caller.StoreID)
	if err != nil {
		return err
	}
	var active []dbgen.RotationQueue
	byID := map[uuid.UUID]dbgen.RotationQueue{}
	for _, q := range queues {
		if q.Active {
			active = append(active, q)
			byID[q.ID] = q
		}
	}
	if ref := f.slots.Queue; ref != nil {
		if ref.ID != nil {
			q, ok := byID[*ref.ID]
			if !ok {
				return &ops.ToolError{Messages: []string{"queue.id 不是本店启用的轮牌队列；不确定就不要填编号，只填队列名称"}}
			}
			f.queueID, f.queueName = q.ID, q.Name
			return nil
		}
		term := strings.TrimSpace(ref.Text)
		var exact, contains []candidate
		for _, q := range active {
			switch {
			case strings.EqualFold(q.Name, term):
				exact = append(exact, candidate{id: q.ID, label: q.Name})
			case term != "" && (strings.Contains(strings.ToLower(q.Name), strings.ToLower(term)) || strings.Contains(strings.ToLower(term), strings.ToLower(q.Name))):
				contains = append(contains, candidate{id: q.ID, label: q.Name})
			}
		}
		cands := exact
		if len(cands) == 0 {
			cands = contains
		}
		got := f.pick(ref, "queue", cands, "没找到轮牌队列"+quote(ref.Text)+"，是哪个队列？")
		if got != nil {
			f.queueID, f.queueName = got.id, got.label
		}
		return nil
	}
	if len(active) == 0 {
		f.miss("queue", "店里还没有启用的轮牌队列。")
		return nil
	}
	// 员工还没唯一确定时先不挑队列。
	if f.staffID == uuid.Nil {
		return nil
	}
	members, err := env.Q.ListAllRotationMembers(ctx, env.Caller.StoreID)
	if err != nil {
		return err
	}
	var mine []candidate
	seen := map[uuid.UUID]bool{}
	for _, m := range members {
		if m.StaffID != f.staffID || seen[m.QueueID] {
			continue
		}
		if q, ok := byID[m.QueueID]; ok {
			seen[m.QueueID] = true
			mine = append(mine, candidate{id: q.ID, label: q.Name})
		}
	}
	if len(mine) == 1 {
		f.queueID, f.queueName = mine[0].id, mine[0].label
		f.slots.Queue = &slotfill.FillRef{Text: mine[0].label, ID: idPtr(mine[0].id)}
		return nil
	}
	if len(mine) > 1 {
		f.slots.Queue = &slotfill.FillRef{Text: "轮牌队列"}
		field := cardField("queue", "轮牌队列", mine)
		field.Question = f.staffName + "在哪一个轮牌队列里操作？"
		f.fields = append(f.fields, field)
		return nil
	}
	if len(active) == 1 {
		f.queueID, f.queueName = active[0].ID, active[0].Name
		f.slots.Queue = &slotfill.FillRef{Text: active[0].Name, ID: idPtr(active[0].ID)}
		return nil
	}
	all := make([]candidate, len(active))
	for i, q := range active {
		all[i] = candidate{id: q.ID, label: q.Name}
	}
	f.slots.Queue = &slotfill.FillRef{Text: "轮牌队列"}
	field := cardField("queue", "轮牌队列", all)
	field.Question = "操作哪一个轮牌队列？"
	f.fields = append(f.fields, field)
	return nil
}
