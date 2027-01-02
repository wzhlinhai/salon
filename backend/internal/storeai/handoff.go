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
	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// CreateHandoffInput 是在门店收件箱事务里创建一条交办的入参。
type CreateHandoffInput struct {
	ToStaffID            uuid.UUID
	Kind                 string
	Subject              Subject
	Options              []string
	DueAt                *time.Time
	NextFollowUp         time.Time
	OriginStaffID        uuid.UUID
	OriginConversationID uuid.UUID
}

// CreateHandoffResult 是 CreateHandoff 的返回结果：Duplicate 为 true 时未新建交办也未再排跟进。
type CreateHandoffResult struct {
	Request      dbgen.AiRequest
	Duplicate    bool
	NextFollowUp *time.Time
}

// CreateHandoff 在调用方已有的事务 q 里执行「锁对象 → 业务校验 → 同对象同人去重 → 建交办 → 排跟进定时器」。
// 模型工具 create_request、规则路径 settleRequests、informRedeemers 和员工升级 handleStaffEscalationEvent 共用这一处（#712）。
func CreateHandoff(ctx context.Context, q *dbgen.Queries, now time.Time, storeID uuid.UUID, in CreateHandoffInput) (CreateHandoffResult, error) {
	if in.ToStaffID == uuid.Nil {
		return CreateHandoffResult{}, ops.Rule("要指定收件人")
	}
	status, err := lockSubject(ctx, q, storeID, now, in.Subject)
	if err != nil {
		return CreateHandoffResult{}, err
	}
	// 审批交办只给还在待审批的售后单；批准后的回访 inform 不受限。
	if in.Subject.Kind == SubjectAftersale && in.Kind == "review" && status != "pending" {
		return CreateHandoffResult{}, ops.Rule("这张售后单已处理")
	}
	if in.Subject.Kind == aibriefs.SubjectPayrollMonth && status == "locked" {
		return CreateHandoffResult{}, ops.Rule("这个结算月已经锁定")
	}
	existing, err := q.GetOpenRequestForSubjectAndStaff(ctx, dbgen.GetOpenRequestForSubjectAndStaffParams{
		StoreID: storeID, SubjectKind: in.Subject.Kind, SubjectID: in.Subject.ID, ToStaffID: in.ToStaffID,
	})
	if err == nil {
		return CreateHandoffResult{Request: existing, Duplicate: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return CreateHandoffResult{}, err
	}
	req, err := CreateRequest(ctx, q, now, CreateRequestInput{
		StoreID: storeID, ToStaffID: in.ToStaffID, Kind: in.Kind,
		Subject: in.Subject, Options: in.Options, DueAt: in.DueAt,
	})
	if err != nil {
		return CreateHandoffResult{}, err
	}
	if err := scheduleHandoffFollowUp(ctx, q, now, storeID, in.Subject, req.ID, in.NextFollowUp, in.OriginStaffID, in.OriginConversationID); err != nil {
		return CreateHandoffResult{}, err
	}
	next := in.NextFollowUp
	return CreateHandoffResult{Request: req, NextFollowUp: &next}, nil
}

// createHandoffResultJSON 是建交办的结果写法，create_request 工具和规则路径共用。
func createHandoffResultJSON(out CreateHandoffResult) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"request_id": out.Request.ID, "to_staff_id": out.Request.ToStaffID, "next_follow_up": out.NextFollowUp})
}

// HandOverHandoff 在事务 q 里执行「查本店交办 → 锁对象 → 按策略转交 → 若转给新人则继承升级来源并排跟进」。
func HandOverHandoff(ctx context.Context, q *dbgen.Queries, now time.Time, storeID, requestID uuid.UUID) (HandoverResult, error) {
	request, err := getStoreRequest(ctx, q, storeID, requestID)
	if err != nil {
		return HandoverResult{}, err
	}
	subject := Subject{Kind: request.SubjectKind, ID: request.SubjectID}
	if err := subjectInStore(ctx, q, storeID, now, subject); err != nil {
		return HandoverResult{}, err
	}
	originStaffID, originConvID, err := findEscalationOrigin(ctx, q, storeID, requestID)
	if err != nil {
		return HandoverResult{}, err
	}
	result, err := NextHandover(ctx, q, now, requestID)
	if err != nil || result.Action == HandoverNone || result.NextFollowUp == nil {
		return result, err
	}
	if err := scheduleHandoffFollowUp(ctx, q, now, storeID,
		Subject{Kind: result.Request.SubjectKind, ID: result.Request.SubjectID}, result.Request.ID, *result.NextFollowUp,
		originStaffID, originConvID); err != nil {
		return HandoverResult{}, err
	}
	return result, nil
}

// CancelHandoff 在事务 q 里取消交办、撤掉该交办尚未触发的跟进定时器，并在源自员工升级时回执「已驳回」。
func CancelHandoff(ctx context.Context, q *dbgen.Queries, now time.Time, storeID, requestID uuid.UUID) error {
	request, err := getStoreRequest(ctx, q, storeID, requestID)
	if err != nil {
		return err
	}
	cancelled, err := CancelRequest(ctx, q, requestID)
	if err != nil {
		return err
	}
	if err := notifyEscalationForRequest(ctx, q, now, cancelled, "rejected"); err != nil {
		return err
	}
	inbox, err := EnsureInbox(ctx, q, storeID, nil)
	if err != nil {
		return err
	}
	kind, subjectID := request.SubjectKind, request.SubjectID
	return q.CancelFollowUpForRequest(ctx, dbgen.CancelFollowUpForRequestParams{
		StoreID: storeID, InboxID: inbox.ID,
		SubjectKind: &kind, SubjectID: &subjectID, RequestID: request.ID.String(),
	})
}

func scheduleHandoffFollowUp(ctx context.Context, q *dbgen.Queries, now time.Time, storeID uuid.UUID, subject Subject, requestID uuid.UUID, due time.Time, originStaffID, originConvID uuid.UUID) error {
	inbox, err := EnsureInbox(ctx, q, storeID, nil)
	if err != nil {
		return err
	}
	body := map[string]any{"request_id": requestID}
	if originStaffID != uuid.Nil && originConvID != uuid.Nil {
		body["origin_staff_id"] = originStaffID
		body["origin_conversation_id"] = originConvID
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	_, err = ScheduleFollowUp(ctx, q, now, inbox, subject, due, payload)
	return err
}

func findEscalationOrigin(ctx context.Context, q *dbgen.Queries, storeID, requestID uuid.UUID) (uuid.UUID, uuid.UUID, error) {
	inbox, err := EnsureInbox(ctx, q, storeID, nil)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	timers, err := q.ListTimers(ctx, inbox.ID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	want := requestID.String()
	for i := len(timers) - 1; i >= 0; i-- {
		t := timers[i]
		if t.Kind != "follow_up" || len(t.Payload) == 0 {
			continue
		}
		var meta struct {
			RequestID            string    `json:"request_id"`
			OriginStaffID        uuid.UUID `json:"origin_staff_id"`
			OriginConversationID uuid.UUID `json:"origin_conversation_id"`
		}
		if json.Unmarshal(t.Payload, &meta) == nil && meta.RequestID == want && meta.OriginStaffID != uuid.Nil && meta.OriginConversationID != uuid.Nil {
			return meta.OriginStaffID, meta.OriginConversationID, nil
		}
	}
	return uuid.Nil, uuid.Nil, nil
}

// notifyEscalationForRequest 在交办终结（答复/取消）的同一事务里，若该交办源自员工升级，向原对话发送回执（P2-14）。
func notifyEscalationForRequest(ctx context.Context, q *dbgen.Queries, now time.Time, req dbgen.AiRequest, outcome string) error {
	originStaffID, originConvID, err := findEscalationOrigin(ctx, q, req.StoreID, req.ID)
	if err != nil || originStaffID == uuid.Nil || originConvID == uuid.Nil {
		return err
	}
	return NotifyEscalationResolved(ctx, q, now, req.TenantID, req.StoreID, originStaffID, originConvID,
		Subject{Kind: req.SubjectKind, ID: req.SubjectID}, outcome)
}

// appendRuleToolCall 是规则路径往会话历史追加一次工具调用及结果的共用写法，保留来源前缀以区分路径。
func appendRuleToolCall(history []ai.Message, prefix string, name, args string, raw json.RawMessage) []ai.Message {
	id := fmt.Sprintf("%s-%d", prefix, len(history))
	call := ai.ToolCall{ID: id, Name: name, Arguments: args}
	return append(history,
		ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{call}},
		ai.Message{Role: ai.RoleTool, ToolCallID: id, Content: string(raw)},
	)
}
