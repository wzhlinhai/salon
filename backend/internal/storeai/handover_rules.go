package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// handoverRulePrefix 是交办到点规则写进会话的调用编号前缀；重跑时靠它认出上次已经提交的是规则办的。
const handoverRulePrefix = "handover-rule"

// followUpRequestID 取跟进到点事件里的交办编号；对象自己的跟进（没有 request_id）返回 uuid.Nil。
func followUpRequestID(event dbgen.AiInboxEvent) uuid.UUID {
	if event.Kind != EventFollowUpDue {
		return uuid.Nil
	}
	payload, err := inboxevent.DecodePayload[struct {
		Payload struct {
			RequestID uuid.UUID `json:"request_id"`
		} `json:"payload"`
	}](event.Payload)
	if err != nil {
		slog.Error("invalid follow_up_due event payload", "event_id", event.ID, "err", err)
		return uuid.Nil
	}
	return payload.Payload.RequestID
}

// settleHandovers 办一批交办到点事件：整批一个事务，同一条交办只办一次，下一步由 HandOverHandoff 决定。
// 规则拒绝（没有可改交的人、对象已办完等）时整批回滚，handled 为假，交给后面的规则或模型；数据库故障照常返回。
// 结果和接进会话的事件编号在同一个事务里存下，提交后、事件标完成前崩溃，重跑时不会再转交一次。
func (rc *runContext) settleHandovers(ctx context.Context) (RunResult, bool, error) {
	if rc.kind != RunStore || len(rc.in.Events) == 0 {
		return RunResult{}, false, nil
	}
	history, err := sessionMessages(rc.in.Session.Messages)
	if err != nil {
		return RunResult{}, false, err
	}
	fed := rc.in.Session.RunEventIds
	if len(fed) > 0 && (len(history) == 0 || !strings.HasPrefix(history[len(history)-1].ToolCallID, handoverRulePrefix)) {
		// 上次是模型跑到一半，由模型接着跑。
		return RunResult{}, false, nil
	}
	var fresh []dbgen.AiInboxEvent
	var requests []uuid.UUID
	for _, event := range rc.in.Events {
		if slices.Contains(fed, event.ID) {
			continue
		}
		id := followUpRequestID(event)
		if id == uuid.Nil {
			return RunResult{}, false, nil
		}
		fresh = append(fresh, event)
		if !slices.Contains(requests, id) {
			requests = append(requests, id)
		}
	}
	if len(fresh) == 0 {
		// 这批上次已经办完并提交。
		return RunResult{Messages: rc.in.Session.Messages, Status: handoverRuleStatus(history), EndReason: EndNatural}, true, nil
	}
	input, err := eventBatch(fresh, nil)
	if err != nil {
		return RunResult{}, false, err
	}
	history = append(history, ai.Message{Role: ai.RoleUser, Content: string(input)})

	var saved []byte
	if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
		pending := false
		for _, id := range requests {
			result, err := HandOverHandoff(ctx, q, rc.in.Now, rc.in.StoreID, id)
			if err != nil {
				return toolStoreError(err)
			}
			pending = pending || result.NextFollowUp != nil
			args, err := json.Marshal(map[string]any{"request_id": id})
			if err != nil {
				return err
			}
			raw, err := handoverResultJSON(result)
			if err != nil {
				return err
			}
			history = appendRuleToolCall(history, handoverRulePrefix, "hand_over", string(args), raw)
		}
		if !pending {
			raw, err := rc.execute(ctx, "finish", `{"status":"closed"}`)
			if err != nil {
				return err
			}
			history = appendRuleToolCall(history, handoverRulePrefix, "finish", `{"status":"closed"}`, raw)
		}
		var err error
		if saved, err = json.Marshal(history); err != nil {
			return err
		}
		return q.SaveSessionCheckpoint(ctx, dbgen.SaveSessionCheckpointParams{
			Messages: saved, RunEventIds: append(slices.Clone(fed), eventIDs(fresh)...), UpdatedAt: timestamp(rc.in.Now),
			ID: rc.in.Session.ID, StoreID: rc.in.StoreID,
		})
	}); err != nil {
		var rule *ops.RuleError
		if errors.As(err, &rule) {
			return RunResult{}, false, nil
		}
		return RunResult{}, false, err
	}
	return RunResult{Messages: saved, Status: handoverRuleStatus(history), EndReason: EndNatural}, true, nil
}

// handoverRuleStatus 是规则办完后的会话状态：还定着下次跟进就保持 active，同模型办完 hand_over 后自然结束一样；没有下文的最后一步是 finish，关掉。
func handoverRuleStatus(history []ai.Message) string {
	last := history[len(history)-1].ToolCallID
	for _, message := range history {
		for _, call := range message.ToolCalls {
			if call.ID == last && call.Name == "finish" {
				return "closed"
			}
		}
	}
	return "active"
}

func handoverResultJSON(result HandoverResult) (json.RawMessage, error) {
	return json.Marshal(map[string]any{
		"action": result.Action, "request_id": result.Request.ID,
		"to_staff_id": result.Request.ToStaffID, "next_follow_up": result.NextFollowUp,
	})
}
