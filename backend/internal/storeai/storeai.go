// Package storeai 实现门店 AI 的 always-on 骨架：收件箱、事件、会话、定时器、
// 记忆、发件箱、交办、转交和运行（ADR-0015）。投递与存储只传结构化字段；
// 运行由可注入的 RunFunc 提供，生产实现是 Runner。
package storeai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 收件箱事件的种类。
const (
	// EventFollowUpDue 是跟进或周期定时器到点时写入的事件。
	EventFollowUpDue = inboxevent.EventFollowUpDue
	// EventPeriodicDue 是周期定时器到点时写入的事件。
	EventPeriodicDue = inboxevent.EventPeriodicDue
	// EventRequest 是门店交给员工的一件事。
	EventRequest = inboxevent.EventRequest
	// EventRequestAnswered 是员工对交办的回答。
	EventRequestAnswered = inboxevent.EventRequestAnswered
	// EventLateAnswer 是改交以后原来那位员工晚到的回答。
	EventLateAnswer = inboxevent.EventLateAnswer
	// EventCouponRedeemed 是团购券核销成功。
	EventCouponRedeemed = inboxevent.EventCouponRedeemed
	// EventCouponLinked 是团购券关联到单据。
	EventCouponLinked = inboxevent.EventCouponLinked
	// EventCouponUnlinked 是团购券取消关联。
	EventCouponUnlinked = inboxevent.EventCouponUnlinked
	// EventCouponRevoked 是团购核销被撤销。
	EventCouponRevoked = inboxevent.EventCouponRevoked
	// EventAftersaleCreated 是售后单创建，待审批。
	EventAftersaleCreated = inboxevent.EventAftersaleCreated
	// EventAftersaleResolved 是售后单审批通过或被拒绝。
	EventAftersaleResolved = inboxevent.EventAftersaleResolved
	// EventAppointmentSelfBooked 是顾客自助提交了待确认预约。
	EventAppointmentSelfBooked = inboxevent.EventAppointmentSelfBooked
	// EventBookingClashDetected 是开单或加项目导致与已有预约或私约占位冲突。
	EventBookingClashDetected = inboxevent.EventBookingClashDetected
	// EventStaffEscalation 是员工个人 AI 向门店 AI 发起的结构化升级请求（不含自由文字）。
	EventStaffEscalation = inboxevent.EventStaffEscalation
	// EventEscalationResolved 是门店处理完升级请求后发回原员工对话的结构化回调。
	EventEscalationResolved = inboxevent.EventEscalationResolved
)

// SubjectCouponRedemption 是团购核销记录的对象类别。
const SubjectCouponRedemption = inboxevent.SubjectCouponRedemption

// SubjectAftersale 是售后单的对象类别。
const SubjectAftersale = inboxevent.SubjectAftersale

// SubjectAppointment 是预约或私约占位的对象类别。
const SubjectAppointment = inboxevent.SubjectAppointment

// SubjectOrder 是单据的对象类别。
const SubjectOrder = inboxevent.SubjectOrder

// SubjectClosingDay 是日结营业日的对象类别。
const SubjectClosingDay = "closing_day"

// SubjectCard 是会员卡的对象类别。
const SubjectCard = "card"

var closingDayNamespace = uuid.MustParse("c2b7b1f0-8a5c-4b84-9f31-1e6c3f4c82d1")

// ClosingDaySubjectID 按门店与营业日生成稳定的日结对象编号，同一营业日的提醒和交办共用这一个编号。
func ClosingDaySubjectID(storeID uuid.UUID, businessDate time.Time) uuid.UUID {
	return uuid.NewSHA1(closingDayNamespace, []byte(storeID.String()+":"+businessDate.Format("2006-01-02")))
}

// DouyinRevokeWindow 是抖音核销后允许撤销的时间；核销事件和分类器共用这一份。
const DouyinRevokeWindow = inboxevent.DouyinRevokeWindow

// 包内哨兵错误。运行和操作把这些错误映射成自己的响应，不把内部文字直接暴露给模型。
var (
	// ErrInvalidEvent：事件缺少 kind/source_key，或对象标识、payload 不合法。
	ErrInvalidEvent = inboxevent.ErrInvalidEvent
	// ErrInvalidPayload：payload 不是 JSON 对象。
	ErrInvalidPayload = inboxevent.ErrInvalidPayload
	// ErrInvalidMemoryPath：AI 记忆的路径不在允许的几种里。
	ErrInvalidMemoryPath = errors.New("invalid memory path")
	// ErrMemoryTooLarge：AI 记忆文件超过 16384 字节。
	ErrMemoryTooLarge = errors.New("memory content exceeds 16384 bytes")
	// ErrMemoryLimit：一个收件箱的 AI 记忆文件已有 200 个。
	ErrMemoryLimit = errors.New("memory file limit reached")
	// ErrFollowUpDue：跟进时间不晚于现在。
	ErrFollowUpDue = errors.New("follow-up time must be after now")
	// ErrInvalidPeriodic：周期定时器的 key 或 repeat 不合法。
	ErrInvalidPeriodic = errors.New("invalid periodic timer")
	// ErrRecipientNotFound：收件人不是本店在职员工。
	ErrRecipientNotFound = errors.New("recipient is not an active staff member of this store")
	// ErrInvalidReminder：AI 提醒的档位、对象或正文不合法。
	ErrInvalidReminder = inboxevent.ErrInvalidReminder
	// ErrInvalidRequest：交办的种类或可选答案不合法。
	ErrInvalidRequest = errors.New("invalid request")
	// ErrRequestNotFound：交办不存在，或不是交给这位员工的。
	ErrRequestNotFound = errors.New("request not found")
	// ErrInvalidAnswer：回答不在交办给出的可选答案里。
	ErrInvalidAnswer = errors.New("invalid answer")
	// ErrInformChoice：通知类交办没有可选答案，不能带 choice。
	ErrInformChoice = errors.New("inform request takes no choice")
	// ErrInvalidNote：交办说明超过 200 字。
	ErrInvalidNote = errors.New("request note too long")
	// ErrNoteControlChar：交办说明含控制字符（含 NUL，数据库存不下）。
	ErrNoteControlChar = errors.New("request note has control characters")
	// ErrRequestClosed：交办已经回答、改交或取消。
	ErrRequestClosed = errors.New("request is closed")
	// ErrNoHandoverTarget：原收件人不在职，且没有可改交的在职店长或老板。
	ErrNoHandoverTarget = errors.New("no active handover target")
	// ErrLeaseLost：运行保存时收件箱租约已经不在自己手上。
	ErrLeaseLost = errors.New("inbox lease lost")
	// ErrInvalidRunResult：RunFunc 返回了不认识的会话状态。
	ErrInvalidRunResult = errors.New("invalid run result")
)

// Subject 是收件箱事件接缝的结构化对象标识。
type Subject = inboxevent.Subject

// EmitInput 是写一条收件箱事件所需的字段。
type EmitInput = inboxevent.EmitInput

// Emit 转发到收件箱事件接缝；保留给 storeai 内部调用者和测试。
func Emit(ctx context.Context, q *dbgen.Queries, now time.Time, in EmitInput) (bool, error) {
	return inboxevent.Emit(ctx, q, now, in)
}

var wake = inboxevent.WakeChannel()

// Wake 转发到收件箱事件接缝，叫醒正在 RunLoop 的 worker。
func Wake() { inboxevent.Wake() }

func subjectColumns(s Subject) (*string, *uuid.UUID) {
	if s.Empty() {
		return nil, nil
	}
	kind, id := s.Kind, s.ID
	return &kind, &id
}

func objectPayload(raw json.RawMessage) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, ErrInvalidPayload
	}
	return trimmed, nil
}

func timestamp(t time.Time) pgtype.Timestamptz { return db.Timestamptz(t) }

func optionalTimestamp(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return timestamp(*t)
}

func timePointer(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

func truncateRunes(text string, limit int) string {
	return aiconversations.TruncateRunes(text, limit)
}

func byteLen(text string) int { return len([]byte(text)) }

func pgDate(day time.Time) pgtype.Date { return pgtype.Date{Time: day, Valid: true} }

func dayBounds(day time.Time) (time.Time, time.Time) {
	start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, settings.Location)
	return start, start.AddDate(0, 0, 1)
}

func periodicKeyOf(event dbgen.AiInboxEvent) string {
	if event.Kind != EventPeriodicDue {
		return ""
	}
	payload, err := inboxevent.DecodePayload[inboxevent.PeriodicDuePayload](event.Payload)
	if err != nil {
		slog.Error("invalid periodic_due event payload", "event_id", event.ID, "err", err)
		return ""
	}
	return payload.PeriodicKey
}

func allEventsMatch(events []dbgen.AiInboxEvent, pred func(dbgen.AiInboxEvent) bool) bool {
	if len(events) == 0 {
		return false
	}
	for _, e := range events {
		if !pred(e) {
			return false
		}
	}
	return true
}
