package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

const maxRequestOptions = 8

var requestOption = regexp.MustCompile(`^[a-z_]{1,32}$`)

// CreateRequestInput 是门店给员工建一条交办所需的字段。
type CreateRequestInput struct {
	StoreID   uuid.UUID
	ToStaffID uuid.UUID
	Kind      string
	Subject   Subject
	Options   []string
	DueAt     *time.Time
}

// CreateRequest 校验收件人后建一条交办，并往该员工的收件箱写 request 事件。
// 交办和事件里只有编号和结构化字段，没有自由文字。
func CreateRequest(ctx context.Context, q *dbgen.Queries, now time.Time, in CreateRequestInput) (dbgen.AiRequest, error) {
	if !validRequestKind(in.Kind) || in.Subject.Empty() || !in.Subject.Valid() || !validOptions(in.Kind, in.Options) {
		return dbgen.AiRequest{}, ErrInvalidRequest
	}
	tenantID, err := q.StoreTenant(ctx, in.StoreID)
	if err != nil {
		return dbgen.AiRequest{}, err
	}
	if err := lockActiveStaff(ctx, q, tenantID, in.StoreID, in.ToStaffID); err != nil {
		return dbgen.AiRequest{}, err
	}
	options := in.Options
	if options == nil {
		options = []string{}
	}
	rawOptions, err := json.Marshal(options)
	if err != nil {
		return dbgen.AiRequest{}, err
	}
	request, err := q.InsertRequest(ctx, dbgen.InsertRequestParams{
		TenantID: tenantID, StoreID: in.StoreID, ToStaffID: in.ToStaffID, Kind: in.Kind,
		SubjectKind: in.Subject.Kind, SubjectID: in.Subject.ID, Options: rawOptions,
		DueAt: optionalTimestamp(in.DueAt), CreatedAt: timestamp(now),
	})
	if err != nil {
		return dbgen.AiRequest{}, err
	}
	if err := emitRequestEvent(ctx, q, now, request, "request:"+request.ID.String(), requestPayload(request)); err != nil {
		return dbgen.AiRequest{}, err
	}
	return request, nil
}

// maxRequestNoteRunes 是交办说明的字数上限，和 ai_requests.note 的 CHECK 一致。
const maxRequestNoteRunes = 200

// AnswerRequest 是收件人对一条交办的本人回答。open 的回答置 answered 并通知门店；
// reassigned 的晚到回答不改状态，作为 late_answer 交门店核对。
// ask 和 review 必须选 options 里的一项；inform 没有可选答案，不能带 choice，answer 留空。
// note 是选填的一句「最后怎么处理的」：去首尾空白后为空就不写，只存进交办行，绝不进事件 payload（收件箱之间不传自由文字）。
func AnswerRequest(ctx context.Context, q *dbgen.Queries, now time.Time, requestID, staffID uuid.UUID, choice, note string) (dbgen.AiRequest, error) {
	request, _, err := answerRequest(ctx, q, now, requestID, staffID, choice, note)
	return request, err
}

// answerRequest 是 AnswerRequest 的实现，额外返回是否新写入了要唤醒门店 AI 收件箱的事件（#721：提交后由调用方 env.AfterCommit(inboxevent.Wake) 唤醒，不再在事务里 Wake）。
func answerRequest(ctx context.Context, q *dbgen.Queries, now time.Time, requestID, staffID uuid.UUID, choice, note string) (dbgen.AiRequest, bool, error) {
	request, err := q.LockRequest(ctx, requestID)
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.AiRequest{}, false, ErrRequestNotFound
	}
	if err != nil {
		return dbgen.AiRequest{}, false, err
	}
	if request.ToStaffID != staffID {
		return dbgen.AiRequest{}, false, ErrRequestNotFound
	}
	if _, err := q.GetStaffInStoreForShare(ctx, dbgen.GetStaffInStoreForShareParams{
		TenantID: request.TenantID, StoreID: request.StoreID, StaffID: staffID,
	}); errors.Is(err, pgx.ErrNoRows) {
		return dbgen.AiRequest{}, false, ErrRequestNotFound
	} else if err != nil {
		return dbgen.AiRequest{}, false, err
	}
	if request.Status == "answered" || request.Status == "cancelled" {
		return dbgen.AiRequest{}, false, ErrRequestClosed
	}
	var answer *string
	if request.Kind == "inform" {
		if choice != "" {
			return dbgen.AiRequest{}, false, ErrInformChoice
		}
	} else {
		if !containsOption(requestOptions(request.Options), choice) {
			return dbgen.AiRequest{}, false, ErrInvalidAnswer
		}
		answer = &choice
	}
	var noteText *string
	if trimmed := strings.TrimSpace(note); trimmed != "" {
		if strings.ContainsFunc(trimmed, unicode.IsControl) {
			return dbgen.AiRequest{}, false, ErrNoteControlChar
		}
		if utf8.RuneCountInString(trimmed) > maxRequestNoteRunes {
			return dbgen.AiRequest{}, false, ErrInvalidNote
		}
		noteText = &trimmed
	}
	switch request.Status {
	case "open":
		answered, err := q.SetRequestAnswered(ctx, dbgen.SetRequestAnsweredParams{
			Answer: answer, AnsweredAt: timestamp(now), Note: noteText, ID: request.ID, StoreID: request.StoreID,
		})
		if err != nil {
			return dbgen.AiRequest{}, false, err
		}
		inbox, err := EnsureInbox(ctx, q, request.StoreID, nil)
		if err != nil {
			return dbgen.AiRequest{}, false, err
		}
		payload, err := json.Marshal(answerPayload(request.ID, answer, now, nil))
		if err != nil {
			return dbgen.AiRequest{}, false, err
		}
		emitted, err := Emit(ctx, q, now, EmitInput{
			TenantID: request.TenantID, StoreID: request.StoreID, InboxID: inbox.ID,
			Kind: EventRequestAnswered, SourceKey: "request_answer:" + request.ID.String(),
			Subject: Subject{Kind: request.SubjectKind, ID: request.SubjectID}, Payload: payload,
		})
		if err != nil {
			return dbgen.AiRequest{}, false, err
		}
		outcome := "resolved"
		if answer != nil && *answer == "rejected" {
			outcome = "rejected"
		}
		if err := notifyEscalationForRequest(ctx, q, now, answered, outcome); err != nil {
			return dbgen.AiRequest{}, false, err
		}
		return answered, emitted, nil
	case "reassigned":
		inbox, err := EnsureInbox(ctx, q, request.StoreID, nil)
		if err != nil {
			return dbgen.AiRequest{}, false, err
		}
		var successorID *uuid.UUID
		successor, err := q.GetSuccessor(ctx, &request.ID)
		if err == nil {
			successorID = &successor.ID
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return dbgen.AiRequest{}, false, err
		}
		payload, err := json.Marshal(answerPayload(request.ID, answer, now, successorID))
		if err != nil {
			return dbgen.AiRequest{}, false, err
		}
		emitted, err := Emit(ctx, q, now, EmitInput{
			TenantID: request.TenantID, StoreID: request.StoreID, InboxID: inbox.ID,
			Kind: EventLateAnswer, SourceKey: "late_answer:" + request.ID.String(),
			Subject: Subject{Kind: request.SubjectKind, ID: request.SubjectID}, Payload: payload,
		})
		if err != nil {
			return dbgen.AiRequest{}, false, err
		}
		if noteText == nil {
			return request, emitted, nil
		}
		updated, err := q.SetRequestNote(ctx, dbgen.SetRequestNoteParams{Note: noteText, ID: request.ID, StoreID: request.StoreID})
		if err != nil {
			return dbgen.AiRequest{}, false, err
		}
		return updated, emitted, nil
	default:
		return dbgen.AiRequest{}, false, ErrRequestClosed
	}
}

// answerPayload 是 request_answered 和 late_answer 事件的内容：只有编号、选项和时间，没有说明。
// inform 没有选项，choice 省略。
func answerPayload(requestID uuid.UUID, choice *string, now time.Time, reassignedRequestID *uuid.UUID) map[string]any {
	body := map[string]any{"request_id": requestID, "answered_at": now}
	if choice != nil {
		body["choice"] = *choice
	}
	if reassignedRequestID != nil {
		body["reassigned_request_id"] = *reassignedRequestID
	}
	return body
}

// ReassignRequest 把一条 open 的交办改交给另一位本店在职员工，原条置 reassigned，
// 新建一条 previous_id 指向原条，并照 CreateRequest 写 request 事件。
func ReassignRequest(ctx context.Context, q *dbgen.Queries, now time.Time, requestID, toStaffID uuid.UUID) (dbgen.AiRequest, error) {
	request, err := lockOpenRequest(ctx, q, requestID)
	if err != nil {
		return dbgen.AiRequest{}, err
	}
	if err := lockActiveStaff(ctx, q, request.TenantID, request.StoreID, toStaffID); err != nil {
		return dbgen.AiRequest{}, err
	}
	if _, err := q.SetRequestReassigned(ctx, dbgen.SetRequestReassignedParams{ID: request.ID, StoreID: request.StoreID}); err != nil {
		return dbgen.AiRequest{}, err
	}
	previous := request.ID
	next, err := q.InsertRequest(ctx, dbgen.InsertRequestParams{
		TenantID: request.TenantID, StoreID: request.StoreID, ToStaffID: toStaffID, Kind: request.Kind,
		SubjectKind: request.SubjectKind, SubjectID: request.SubjectID, Options: request.Options,
		DueAt: request.DueAt, PreviousID: &previous, CreatedAt: timestamp(now),
	})
	if err != nil {
		return dbgen.AiRequest{}, err
	}
	if err := emitRequestEvent(ctx, q, now, next, "request:"+next.ID.String(), requestPayload(next)); err != nil {
		return dbgen.AiRequest{}, err
	}
	return next, nil
}

// CancelRequest 把一条 open 的交办置 cancelled。
func CancelRequest(ctx context.Context, q *dbgen.Queries, requestID uuid.UUID) (dbgen.AiRequest, error) {
	request, err := lockOpenRequest(ctx, q, requestID)
	if err != nil {
		return dbgen.AiRequest{}, err
	}
	return q.SetRequestCancelled(ctx, dbgen.SetRequestCancelledParams{ID: request.ID, StoreID: request.StoreID})
}

func lockOpenRequest(ctx context.Context, q *dbgen.Queries, requestID uuid.UUID) (dbgen.AiRequest, error) {
	request, err := q.LockRequest(ctx, requestID)
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.AiRequest{}, ErrRequestNotFound
	}
	if err != nil {
		return dbgen.AiRequest{}, err
	}
	if request.Status != "open" {
		return dbgen.AiRequest{}, ErrRequestClosed
	}
	return request, nil
}

func emitRequestEvent(ctx context.Context, q *dbgen.Queries, now time.Time, request dbgen.AiRequest, sourceKey string, payload json.RawMessage) error {
	inbox, err := EnsureInbox(ctx, q, request.StoreID, &request.ToStaffID)
	if err != nil {
		return err
	}
	_, err = Emit(ctx, q, now, EmitInput{
		TenantID: request.TenantID, StoreID: request.StoreID, InboxID: inbox.ID,
		Kind: EventRequest, SourceKey: sourceKey,
		Subject: Subject{Kind: request.SubjectKind, ID: request.SubjectID}, Payload: payload,
	})
	return err
}

func lockActiveStaff(ctx context.Context, q *dbgen.Queries, tenantID, storeID, staffID uuid.UUID) error {
	if _, err := q.GetActiveStaffForShare(ctx, dbgen.GetActiveStaffForShareParams{
		TenantID: tenantID, StoreID: storeID, StaffID: staffID,
	}); errors.Is(err, pgx.ErrNoRows) {
		return ErrRecipientNotFound
	} else {
		return err
	}
}

func validRequestKind(kind string) bool {
	return kind == "inform" || kind == "ask" || kind == "review"
}

func validOptions(kind string, options []string) bool {
	if len(options) > maxRequestOptions {
		return false
	}
	if kind != "inform" && len(options) == 0 {
		return false
	}
	for _, option := range options {
		if !requestOption.MatchString(option) {
			return false
		}
	}
	return true
}

func containsOption(options []string, choice string) bool {
	for _, option := range options {
		if option == choice {
			return true
		}
	}
	return false
}

func requestOptions(raw []byte) []string {
	var options []string
	if err := json.Unmarshal(raw, &options); err != nil {
		return nil
	}
	return options
}

func requestPayload(request dbgen.AiRequest) json.RawMessage {
	raw, err := requestPayloadWithAttempt(request, nil)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

func requestPayloadWithAttempt(request dbgen.AiRequest, attempt *int16) (json.RawMessage, error) {
	body := map[string]any{
		"request_id": request.ID,
		"kind":       request.Kind,
		"subject":    map[string]any{"kind": request.SubjectKind, "id": request.SubjectID},
		"options":    requestOptions(request.Options),
		"due_at":     nil,
	}
	if request.DueAt.Valid {
		body["due_at"] = request.DueAt.Time
	}
	if attempt != nil {
		body["attempt"] = *attempt
	}
	return json.Marshal(body)
}
