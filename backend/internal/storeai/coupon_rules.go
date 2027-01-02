package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 团购券流程里按规则就能办完的几步不叫醒模型（工单 #478）：
//   - coupon_redeemed、coupon_unlinked：照 schedule_follow_up 工具的同一条路径按门店设置定跟进，不结束会话（模型办完这步也是自然结束，会话保持 active）。
//   - coupon_linked、coupon_revoked：finish closed。
//   - 跟进到点：仍未关联的给核销人建交办，时限是撤销时限；都已关联或已撤销就 finish closed。核销人已不在店时交给模型另找人。
//
// 一批事件里混着别的事件、或规则定不了的情况，都照旧跑模型。

// couponRuleKind 是一批事件按规则能不能办：不能办（couponRuleNone）就跑模型。
type couponRuleKind int

const (
	couponRuleNone couponRuleKind = iota
	// couponRuleClose：全是 coupon_linked、coupon_revoked。
	couponRuleClose
	// couponRuleSchedule：全是 coupon_redeemed、coupon_unlinked。
	couponRuleSchedule
	// couponRuleDue：全是券对象上的跟进到点。
	couponRuleDue
)

// couponRuleOf 判断这批事件属于哪一种可按规则办的情况；每条事件都必须有券对象。
func couponRuleOf(events []dbgen.AiInboxEvent) couponRuleKind {
	if len(events) == 0 {
		return couponRuleNone
	}
	kind := couponRuleNone
	for _, event := range events {
		if event.SubjectKind == nil || *event.SubjectKind != SubjectCouponRedemption || event.SubjectID == nil {
			return couponRuleNone
		}
		var next couponRuleKind
		switch event.Kind {
		case EventCouponLinked, EventCouponRevoked:
			next = couponRuleClose
		case EventCouponRedeemed, EventCouponUnlinked:
			next = couponRuleSchedule
		case EventFollowUpDue:
			next = couponRuleDue
		default:
			return couponRuleNone
		}
		if kind != couponRuleNone && kind != next {
			return couponRuleNone
		}
		kind = next
	}
	return kind
}

// couponUnlinked 读券当前的状态：unlinked 表示已核销、还没关联单据；found 为假表示不在本店。
func (rc *runContext) couponUnlinked(ctx context.Context, id uuid.UUID) (unlinked, found bool, err error) {
	err = rc.in.Tx(ctx, func(q *dbgen.Queries) error {
		row, err := q.GetRedemptionByID(ctx, dbgen.GetRedemptionByIDParams{StoreID: rc.in.StoreID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		unlinked = couponIsUnlinked(row)
		return nil
	})
	return unlinked, found, err
}

// settleCoupon 按规则办团购券事件；handled 为假表示要跑模型（此时没有留下任何痕迹，除了已按同一路径定好的幂等跟进）。
// 办的过程和模型的一样走 execute，结果以事件、工具调用、工具结果的形式记进会话消息，运行记录页照常能看到。
func (rc *runContext) settleCoupon(ctx context.Context) (RunResult, bool, error) {
	kind := couponRuleOf(rc.in.Events)
	if rc.kind != RunStore || kind == couponRuleNone || len(rc.in.Session.RunEventIds) > 0 {
		return RunResult{}, false, nil
	}
	var calls []ai.ToolCall
	var results []ai.Message
	run := func(name, args string) error {
		raw, err := rc.execute(ctx, name, args)
		if err != nil {
			return err
		}
		recordCouponCall(&calls, &results, name, args, raw)
		return nil
	}
	closeRun := func() error { return run("finish", `{"status":"closed"}`) }

	switch kind {
	case couponRuleClose:
		if err := closeRun(); err != nil {
			return RunResult{}, false, err
		}
	case couponRuleDue:
		ok, err := rc.informRedeemers(ctx, &calls, &results)
		if err != nil || !ok {
			return RunResult{}, false, err
		}
		if len(calls) == 0 {
			if err := closeRun(); err != nil {
				return RunResult{}, false, err
			}
		}
	case couponRuleSchedule:
		scheduled := map[uuid.UUID]bool{}
		for _, event := range rc.in.Events {
			id := *event.SubjectID
			if scheduled[id] {
				continue
			}
			scheduled[id] = true
			unlinked, found, err := rc.couponUnlinked(ctx, id)
			if err != nil {
				return RunResult{}, false, err
			}
			if !found {
				return RunResult{}, false, nil
			}
			if !unlinked {
				continue
			}
			args, err := json.Marshal(map[string]any{
				"subject_kind": SubjectCouponRedemption, "subject_id": id, "minutes": rc.rules.AICouponLinkWaitMinutes(),
			})
			if err != nil {
				return RunResult{}, false, err
			}
			if err := run("schedule_follow_up", string(args)); err != nil {
				var rule *ops.RuleError
				if errors.As(err, &rule) {
					// 规则拒绝（比如跟进会晚于撤销时限）：交给模型判断。
					return RunResult{}, false, nil
				}
				// 数据库、超时等故障不吞，照常交给事件重试。
				return RunResult{}, false, err
			}
		}
		if len(calls) == 0 {
			// 券已关联或已撤销，没有要定的跟进：结束。
			if err := closeRun(); err != nil {
				return RunResult{}, false, err
			}
		}
	}

	history, err := sessionMessages(rc.in.Session.Messages)
	if err != nil {
		return RunResult{}, false, err
	}
	input, err := eventBatch(rc.in.Events, nil)
	if err != nil {
		return RunResult{}, false, err
	}
	history = append(history, ai.Message{Role: ai.RoleUser, Content: string(input)}, ai.Message{Role: ai.RoleAssistant, ToolCalls: calls})
	history = append(history, results...)
	saved, err := json.Marshal(history)
	if err != nil {
		return RunResult{}, false, err
	}
	status := rc.status
	if status == "" {
		status = "active"
	}
	return RunResult{Messages: saved, Status: status, WaitingFor: rc.waitingFor, EndReason: EndNatural}, true, nil
}

func recordCouponCall(calls *[]ai.ToolCall, results *[]ai.Message, name, args string, raw json.RawMessage) {
	id := fmt.Sprintf("rule-%d", len(*calls)+1)
	*calls = append(*calls, ai.ToolCall{ID: id, Name: name, Arguments: args})
	*results = append(*results, ai.Message{Role: ai.RoleTool, ToolCallID: id, Content: string(raw)})
}

// informRedeemers 给这批到点仍未关联的券各建一条交办给核销人，整批一个事务；已关联或已撤销的跳过。
// 返回假表示办不了（券不在本店、核销人已不在职等规则拒绝，或未关联的券上还有交办到点），已整批回滚，交给模型。
func (rc *runContext) informRedeemers(ctx context.Context, calls *[]ai.ToolCall, results *[]ai.Message) (bool, error) {
	next := rc.in.Now.Add(time.Duration(rc.rules.AIHandoverRemindMinutes()) * time.Minute)
	err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
		done := map[uuid.UUID]bool{}
		for _, event := range rc.in.Events {
			id := *event.SubjectID
			handover := followUpRequestID(event) != uuid.Nil
			if done[id] && !handover {
				continue
			}
			done[id] = true
			row, err := q.GetRedemptionByID(ctx, dbgen.GetRedemptionByIDParams{StoreID: rc.in.StoreID, ID: id})
			if errors.Is(err, pgx.ErrNoRows) {
				return errRequestRuleFallback
			}
			if err != nil {
				return err
			}
			if !couponIsUnlinked(row) {
				continue
			}
			if handover {
				// 交办到点要走转交，不能另给核销人建一条。
				return errRequestRuleFallback
			}
			subject := Subject{Kind: SubjectCouponRedemption, ID: id}
			due := couponRevocableUntil(row.Platform, row.RedeemedAt.Time)
			out, err := CreateHandoff(ctx, q, rc.in.Now, rc.in.StoreID, CreateHandoffInput{
				ToStaffID: row.RedeemedBy, Kind: "inform", Subject: subject, DueAt: due, NextFollowUp: next,
			})
			if err != nil {
				return toolStoreError(err)
			}
			args := map[string]any{"to_staff_id": row.RedeemedBy, "kind": "inform", "subject_kind": subject.Kind, "subject_id": id}
			if due != nil {
				args["due_at"] = due.In(settings.Location)
			}
			rawArgs, err := json.Marshal(args)
			if err != nil {
				return err
			}
			raw, err := createHandoffResultJSON(out)
			if err != nil {
				return err
			}
			recordCouponCall(calls, results, "create_request", string(rawArgs), raw)
		}
		return nil
	})
	var rule *ops.RuleError
	if errors.Is(err, errRequestRuleFallback) || errors.As(err, &rule) {
		return false, nil
	}
	return err == nil, err
}

// couponIsUnlinked 报告这张券已核销、还没关联单据。
func couponIsUnlinked(row dbgen.CouponRedemption) bool {
	return row.Status == "redeemed" && row.OrderID == nil
}
