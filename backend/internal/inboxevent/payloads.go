package inboxevent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// PeriodicDuePayload 是 EventPeriodicDue 事件的载荷。
type PeriodicDuePayload struct {
	PeriodicKey string          `json:"periodic_key"`
	Payload     json.RawMessage `json:"payload,omitempty"`
}

// RequestPayload 是 EventRequest 事件的载荷。
type RequestPayload struct {
	RequestID uuid.UUID  `json:"request_id"`
	Kind      string     `json:"kind,omitempty"`
	DueAt     *time.Time `json:"due_at,omitempty"`
}

// RequestAnsweredPayload 是 EventRequestAnswered 和 EventLateAnswer 事件的载荷。
type RequestAnsweredPayload struct {
	RequestID   uuid.UUID  `json:"request_id"`
	Answer      string     `json:"answer"`
	AnsweredAt  time.Time  `json:"answered_at"`
	SuccessorID *uuid.UUID `json:"successor_id,omitempty"`
}

// CouponRedeemedPayload 是 EventCouponRedeemed 事件的载荷。
type CouponRedeemedPayload struct {
	RedemptionID   uuid.UUID  `json:"redemption_id"`
	Platform       string     `json:"platform"`
	RedeemedBy     uuid.UUID  `json:"redeemed_by"`
	RedeemedAt     time.Time  `json:"redeemed_at"`
	RevocableUntil *time.Time `json:"revocable_until"`
}

// CouponLinkedPayload 是 EventCouponLinked 事件的载荷。
type CouponLinkedPayload struct {
	RedemptionID uuid.UUID  `json:"redemption_id"`
	OrderID      *uuid.UUID `json:"order_id"`
	LinkedAt     time.Time  `json:"linked_at"`
}

// CouponUnlinkedPayload 是 EventCouponUnlinked 事件的载荷。
type CouponUnlinkedPayload struct {
	RedemptionID uuid.UUID `json:"redemption_id"`
	OrderID      uuid.UUID `json:"order_id"`
	UnlinkedAt   time.Time `json:"unlinked_at"`
}

// CouponRevokedPayload 是 EventCouponRevoked 事件的载荷。
type CouponRevokedPayload struct {
	RedemptionID uuid.UUID `json:"redemption_id"`
	RevokedAt    time.Time `json:"revoked_at"`
}

// AftersalePayload 是 EventAftersaleCreated 和 EventAftersaleResolved 事件的载荷。
type AftersalePayload struct {
	AftersaleID       uuid.UUID   `json:"aftersale_id"`
	OrderID           uuid.UUID   `json:"order_id"`
	Type              string      `json:"type"`
	Status            string      `json:"status"`
	OrderBusinessDate string      `json:"order_business_date"`
	ServiceStaffIDs   []uuid.UUID `json:"service_staff_ids"`
	CreatedBy         uuid.UUID   `json:"created_by"`
}

// AppointmentSelfBookedPayload 是 EventAppointmentSelfBooked 事件的载荷。
type AppointmentSelfBookedPayload struct {
	AppointmentID uuid.UUID  `json:"appointment_id"`
	StaffID       uuid.UUID  `json:"staff_id"`
	StartsAt      time.Time  `json:"starts_at"`
	EndsAt        time.Time  `json:"ends_at"`
	CreatedAt     time.Time  `json:"created_at"`
	CustomerID    *uuid.UUID `json:"customer_id,omitempty"`
}

// BookingClashPayload 是 EventBookingClashDetected 事件的载荷。
type BookingClashPayload struct {
	OrderID       uuid.UUID `json:"order_id"`
	AppointmentID uuid.UUID `json:"appointment_id"`
	Kind          string    `json:"kind"`
	StaffID       uuid.UUID `json:"staff_id"`
	StartsAt      time.Time `json:"starts_at"`
	EndsAt        time.Time `json:"ends_at"`
	OccupiedUntil time.Time `json:"occupied_until"`
}

// StaffEscalationPayload 是 EventStaffEscalation 事件的载荷（不含自由文字）。
type StaffEscalationPayload struct {
	Intent               string         `json:"intent"`
	SubjectKind          string         `json:"subject_kind"`
	SubjectID            uuid.UUID      `json:"subject_id"`
	Facts                map[string]any `json:"facts,omitempty"`
	OriginStaffID        uuid.UUID      `json:"origin_staff_id"`
	OriginConversationID uuid.UUID      `json:"origin_conversation_id"`
}

// EscalationResolvedPayload 是 EventEscalationResolved 事件的载荷。
type EscalationResolvedPayload struct {
	SubjectKind string `json:"subject_kind"`
	SubjectID   string `json:"subject_id"`
	Outcome     string `json:"outcome"`
}

// ChatMessagePayload 是员工对话消息事件的载荷。
type ChatMessagePayload struct {
	MessageID uuid.UUID  `json:"message_id"`
	DraftID   *uuid.UUID `json:"draft_id,omitempty"`
	// TaskTitle 不为空表示这句话是员工的定时任务到点发的，值是任务标题。
	TaskTitle string `json:"task_title,omitempty"`
}

// DraftResolvedPayload 是草稿已解决事件的载荷。
type DraftResolvedPayload struct {
	DraftID *uuid.UUID `json:"draft_id,omitempty"`
	Outcome string     `json:"outcome"`
	Reason  string     `json:"reason,omitempty"`
}

// MarshalPayload 把有类型的事件载荷序列化成合法 JSON 对象字节。
func MarshalPayload[P any](payload P) (json.RawMessage, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return objectPayload(raw)
}

// DecodePayload 把收件箱事件的 JSON 对象载荷反解为有类型的结构体；不是对象或字段类型不对时返回 ErrInvalidPayload。
func DecodePayload[P any](raw json.RawMessage) (P, error) {
	var zero P
	clean, err := objectPayload(raw)
	if err != nil {
		return zero, err
	}
	var out P
	if err := json.Unmarshal(clean, &out); err != nil {
		return zero, fmt.Errorf("%w: %v", ErrInvalidPayload, err)
	}
	return out, nil
}

// EmitTyped 序列化有类型载荷并调用 Emit 写入收件箱事件。
func EmitTyped[P any](ctx context.Context, q *dbgen.Queries, now time.Time, in EmitInput, payload P) (bool, error) {
	raw, err := MarshalPayload(payload)
	if err != nil {
		return false, err
	}
	in.Payload = raw
	return Emit(ctx, q, now, in)
}
