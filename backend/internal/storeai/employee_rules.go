package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

type employeeRuleAction struct {
	subject Subject
	body    string
	tier    string
	draftOp string
	draftIn json.RawMessage
}

// settleEmployeeRequest 是员工收件箱的零模型确定性快路径：
// 对标准的 inform/review 交办（预约确认/爽约、挂单提醒、日结提醒、到期卡提醒，以及能唯一匹配挂单的团购券关联），
// 直接由代码生成脱敏提醒正文并按本人权限可选预起草（confirm_appointment、mark_no_show、link_coupon_order），
// 省去两轮模型与分类器调用；存在歧义、草稿反馈或不支持的对象时返回 handled=false 交给模型判断。
func (rc *runContext) settleEmployeeRequest(ctx context.Context) (RunResult, bool, error) {
	if rc.kind != RunEmployee || len(rc.in.Session.RunEventIds) > 0 || len(rc.events) != 1 {
		return RunResult{}, false, nil
	}
	event := rc.events[0]
	if event.Kind != EventRequest || event.SubjectKind == nil || event.SubjectID == nil {
		return RunResult{}, false, nil
	}
	payload, err := inboxevent.DecodePayload[inboxevent.RequestPayload](event.Payload)
	if err != nil || payload.RequestID == uuid.Nil {
		slog.Error("invalid request event payload", "event_id", event.ID, "err", err)
		return RunResult{}, false, err
	}
	if payload.Kind != "inform" && payload.Kind != "review" {
		return RunResult{}, false, nil
	}
	subject := Subject{Kind: *event.SubjectKind, ID: *event.SubjectID}

	var action *employeeRuleAction
	var reminderID uuid.UUID
	if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
		var err error
		action, err = rc.planEmployeeRule(ctx, q, subject, payload.DueAt)
		if err != nil || action == nil {
			return err
		}
		if err := subjectInStore(ctx, q, rc.in.StoreID, rc.in.Now, subject); err != nil {
			return err
		}
		rem, err := PutReminder(ctx, q, rc.in.Now, PutReminderInput{
			StoreID: rc.in.StoreID, RecipientID: rc.caller.StaffID,
			Tier: action.tier, Subject: subject, Body: action.body, SessionID: &rc.in.Session.ID,
		})
		if err != nil {
			return err
		}
		reminderID = rem.ID
		return nil
	}); err != nil {
		var ruleErr *ops.RuleError
		if errors.As(err, &ruleErr) {
			return RunResult{}, false, nil
		}
		return RunResult{}, false, err
	}
	if action == nil {
		return RunResult{}, false, nil
	}

	if action.draftOp != "" && rc.runner.Registry != nil && reminderID != uuid.Nil {
		notified, _, err := rc.runner.executePreDrafts(ctx, rc.in, []preDraftTask{{
			caller: rc.caller, reminderID: reminderID, subject: subject,
			opName: action.draftOp, args: action.draftIn,
		}})
		if err != nil {
			return RunResult{}, false, err
		}
		notifyInboxBatch(notified)
	}

	history, err := sessionMessages(rc.in.Session.Messages)
	if err != nil {
		return RunResult{}, false, err
	}
	input, err := eventBatch(rc.events, rc.facts)
	if err != nil {
		return RunResult{}, false, err
	}
	remArgs, _ := json.Marshal(map[string]any{
		"subject_kind": subject.Kind, "subject_id": subject.ID, "body": action.body,
	})
	remRes, _ := json.Marshal(map[string]any{"id": reminderID, "tier": action.tier})
	callID := fmt.Sprintf("emp-rule-%d", len(history)+1)
	history = append(history,
		ai.Message{Role: ai.RoleUser, Content: string(input)},
		ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: callID, Name: "remind_me", Arguments: string(remArgs)}}},
		ai.Message{Role: ai.RoleTool, ToolCallID: callID, Content: string(remRes)},
	)
	saved, err := json.Marshal(history)
	if err != nil {
		return RunResult{}, false, err
	}
	waiting := "等待员工处理提醒"
	return RunResult{Messages: saved, Status: "waiting", WaitingFor: &waiting, EndReason: EndNatural}, true, nil
}

func (rc *runContext) planEmployeeRule(ctx context.Context, q *dbgen.Queries, subject Subject, dueAt *time.Time) (*employeeRuleAction, error) {
	tier := ReminderTier(rc.in.Now, subject.Kind, dueAt)
	switch subject.Kind {
	case SubjectAppointment:
		row, err := q.GetAppointment(ctx, dbgen.GetAppointmentParams{StoreID: rc.in.StoreID, ID: subject.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		dateStr := row.StartsAt.Time.In(settings.Location).Format(settings.DateLayout)
		startStr := row.StartsAt.Time.In(settings.Location).Format("15:04")
		endStr := row.EndsAt.Time.In(settings.Location).Format("15:04")
		switch row.Status {
		case "pending":
			act := &employeeRuleAction{
				subject: subject, tier: "now",
				body: fmt.Sprintf("顾客自助预约了 %s %s-%s，请及时确认。", dateStr, startStr, endStr),
			}
			if rc.runner.Registry != nil && canManageBooking(rc.caller, row.StaffID) && rc.caller.Has(perm.CustomerView) {
				rawArgs, _ := json.Marshal(map[string]any{
					"id":      row.ID,
					"summary": fmt.Sprintf("确认预约（%s %s-%s）", dateStr, startStr, endStr),
				})
				act.draftOp = "confirm_appointment"
				act.draftIn = rawArgs
				act.body = fmt.Sprintf("顾客自助预约了 %s %s-%s，已为您起草确认预约草稿，请确认。", dateStr, startStr, endStr)
			}
			return act, nil
		case "confirmed":
			if row.OrderID == nil && rc.in.Now.Sub(row.StartsAt.Time) > lateArrivalDraftAfter {
				act := &employeeRuleAction{
					subject: subject, tier: "now",
					body: fmt.Sprintf("%s 预约已迟到超过 30 分钟仍未到店，请及时处理。", startStr),
				}
				if rc.runner.Registry != nil && canManageBooking(rc.caller, row.StaffID) {
					rawArgs, _ := json.Marshal(map[string]any{
						"id":      row.ID,
						"summary": fmt.Sprintf("记为爽约（%s 预约迟到超 30 分钟）", startStr),
					})
					act.draftOp = "mark_no_show"
					act.draftIn = rawArgs
					act.body = fmt.Sprintf("%s 预约已迟到超过 30 分钟仍未到店，已为您起草爽约草稿，请确认。", startStr)
				}
				return act, nil
			}
			return &employeeRuleAction{
				subject: subject, tier: tier,
				body: fmt.Sprintf("请留意 %s %s-%s 的已确认预约安排。", dateStr, startStr, endStr),
			}, nil
		default:
			return nil, nil
		}

	case SubjectOrder:
		row, err := q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: rc.in.StoreID, ID: subject.ID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.Status != "open") {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &employeeRuleAction{
			subject: subject, tier: tier,
			body: fmt.Sprintf("%s %s 开立的挂单尚未结账，请及时核对。", row.BusinessDate.Time.Format(settings.DateLayout), row.OpenedAt.Time.In(settings.Location).Format("15:04")),
		}, nil

	case aibriefs.SubjectClosingDay:
		day, closed, found, err := aibriefs.ClosingDayBySubject(ctx, q, rc.in.StoreID, rc.in.Now, subject.ID)
		if err != nil || !found || closed {
			return nil, err
		}
		return &employeeRuleAction{
			subject: subject, tier: tier,
			body: fmt.Sprintf("%s 营业日尚未完成日结，请前往日结页核对。", day.Format(settings.DateLayout)),
		}, nil

	case SubjectCard:
		row, err := q.GetCard(ctx, dbgen.GetCardParams{StoreID: rc.in.StoreID, ID: subject.ID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.Status != "active") {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if row.ExpiresOn.Valid {
			return &employeeRuleAction{
				subject: subject, tier: tier,
				body: fmt.Sprintf("有会员卡将于 %s 到期且尚有余量，请及时提醒顾客到店使用。", row.ExpiresOn.Time.Format(settings.DateLayout)),
			}, nil
		}
		return &employeeRuleAction{
			subject: subject, tier: tier,
			body: "有会员卡待跟进，请及时查看处理。",
		}, nil

	case SubjectCouponRedemption:
		// 团购券仅在「唯一匹配一张当日挂单 + 唯一团购商品 + 具备关联权限」时走零模型快路径并预起草 link_coupon_order；
		// 其余（多张挂单、无挂单或无唯一商品）属于歧义场景，回退给模型判断。
		if rc.runner.Registry == nil || !rc.caller.Has(perm.GroupBuyRedeem) || !rc.caller.Has(perm.OrderCreate) {
			return nil, nil
		}
		row, err := q.GetRedemptionByID(ctx, dbgen.GetRedemptionByIDParams{StoreID: rc.in.StoreID, ID: subject.ID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (row.Status != "redeemed" || row.OrderID != nil)) {
			return nil, err
		}
		if err != nil {
			return nil, err
		}
		openOrders, err := q.ListOpenOrders(ctx, rc.in.StoreID)
		if err != nil {
			return nil, err
		}
		var todayOpen []dbgen.Order
		for _, o := range openOrders {
			if o.Status == "open" && o.BusinessDate.Time.Equal(rc.businessDay) {
				todayOpen = append(todayOpen, o)
			}
		}
		if len(todayOpen) != 1 {
			return nil, nil
		}
		dealID := uuid.Nil
		if row.DealID != nil {
			dealID = *row.DealID
		} else {
			deals, err := q.ListGroupbuyDeals(ctx, rc.in.StoreID)
			if err != nil {
				return nil, err
			}
			for _, d := range deals {
				if d.Active && d.Platform == row.Platform {
					if dealID != uuid.Nil {
						return nil, nil
					}
					dealID = d.ID
				}
			}
		}
		if dealID == uuid.Nil {
			return nil, nil
		}
		rawArgs, _ := json.Marshal(map[string]any{
			"redemption_id": row.ID,
			"deal_id":       dealID,
			"order_id":      todayOpen[0].ID,
			"summary":       "将已核销团购券关联到当前唯一挂单",
		})
		return &employeeRuleAction{
			subject: subject, tier: "now",
			body:    "检测到未关联的团购核销券与今日唯一挂单匹配，已为您起草关联草稿，请确认。",
			draftOp: "link_coupon_order",
			draftIn: rawArgs,
		}, nil

	default:
		return nil, nil
	}
}
