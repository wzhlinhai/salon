// Package inboxevent 是门店 AI 收件箱事件及对象标识的共用接缝：业务模块只依赖这里投递事件、
// 结束时撤回提醒和取消跟进，不依赖 AI 运行时（ADR-0015）。所有调用都在调用者已有的事务里执行。
package inboxevent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// 收件箱事件的种类。
const (
	// EventFollowUpDue 是跟进或周期定时器到点时写入的事件。
	EventFollowUpDue = "follow_up_due"
	// EventPeriodicDue 是周期定时器到点时写入的事件。
	EventPeriodicDue = "periodic_due"
	// EventRequest 是门店交给员工的一件事。
	EventRequest = "request"
	// EventRequestAnswered 是员工对交办的回答。
	EventRequestAnswered = "request_answered"
	// EventLateAnswer 是改交以后原来那位员工晚到的回答。
	EventLateAnswer = "late_answer"
	// EventCouponRedeemed 是团购券核销成功。
	EventCouponRedeemed = "coupon_redeemed"
	// EventCouponLinked 是团购券关联到单据。
	EventCouponLinked = "coupon_linked"
	// EventCouponUnlinked 是团购券取消关联。
	EventCouponUnlinked = "coupon_unlinked"
	// EventCouponRevoked 是团购核销被撤销。
	EventCouponRevoked = "coupon_revoked"
	// EventAftersaleCreated 是售后单创建，待审批。
	EventAftersaleCreated = "aftersale_created"
	// EventAftersaleResolved 是售后单审批通过或被拒绝。
	EventAftersaleResolved = "aftersale_resolved"
	// EventAppointmentSelfBooked 是顾客自助提交了待确认预约。
	EventAppointmentSelfBooked = "appointment_self_booked"
	// EventBookingClashDetected 是开单或加项目导致与已有预约或私约占位冲突。
	EventBookingClashDetected = "booking_clash_detected"
	// EventStaffEscalation 是员工个人 AI 向门店 AI 发起的结构化升级请求（不含自由文字）。
	EventStaffEscalation = "staff_escalation"
	// EventEscalationResolved 是门店处理完升级请求后发回原员工对话的结构化回调。
	EventEscalationResolved = "escalation_resolved"
	// EventDraftFeedback 是放进员工收件箱运行模型输入的草稿处理结果 kind（存在 ai_draft_feedback，不是收件箱事件表行）。
	EventDraftFeedback = "draft_feedback"
)

// SubjectCouponRedemption 是团购核销记录的对象类别。
const SubjectCouponRedemption = "coupon_redemption"

// SubjectAftersale 是售后单的对象类别。
const SubjectAftersale = "aftersale"

// SubjectAppointment 是预约或私约占位的对象类别。
const SubjectAppointment = "appointment"

// SubjectOrder 是单据的对象类别。
const SubjectOrder = "order"

// DouyinRevokeWindow 是抖音核销后允许撤销的时间；核销事件和分类器共用这一份。
const DouyinRevokeWindow = time.Hour

// 招呼处事件接缝的哨兵错误。
var (
	// ErrInvalidEvent：事件缺少 kind/source_key，或对象标识不合法。
	ErrInvalidEvent = errors.New("invalid event")
	// ErrInvalidPayload：payload 不是 JSON 对象。
	ErrInvalidPayload = errors.New("payload must be a JSON object")
	// ErrInvalidReminder：AI 提醒的对象标识不合法。
	ErrInvalidReminder = errors.New("invalid reminder")
)

// Subject 是「事」的结构化对象标识：类别加编号，两者同时为空或同时有值。
type Subject struct {
	Kind string
	ID   uuid.UUID
}

// Empty 报告对象标识是否为空。
func (s Subject) Empty() bool { return s.Kind == "" && s.ID == uuid.Nil }

// Valid 报告对象标识是否同时有类别和编号，或同时为空。
func (s Subject) Valid() bool { return (s.Kind == "") == (s.ID == uuid.Nil) }

// EmitInput 是写一条收件箱事件所需的字段。StoreID 和 TenantID 与 InboxID 一起定位收件箱。
type EmitInput struct {
	TenantID  uuid.UUID
	StoreID   uuid.UUID
	InboxID   uuid.UUID
	Kind      string
	SourceKey string
	Subject   Subject
	Payload   json.RawMessage
	// NotBefore 为空时用 now。
	NotBefore *time.Time
}

// Emit 是写收件箱事件的唯一入口。同一收件箱里 source_key 重复时不写入、不报错，
// 返回是否新写入。它只做轻量检查，业务检查留给运行。Emit 本身不唤醒 worker：调用方在同一事务提交后用 Env.AfterCommit(inboxevent.Wake) 或在自己的事务后 Wake 唤醒（#721）。
func Emit(ctx context.Context, q *dbgen.Queries, now time.Time, in EmitInput) (bool, error) {
	if strings.TrimSpace(in.Kind) == "" || strings.TrimSpace(in.SourceKey) == "" {
		return false, ErrInvalidEvent
	}
	if !in.Subject.Valid() {
		return false, ErrInvalidEvent
	}
	payload, err := objectPayload(in.Payload)
	if err != nil {
		return false, err
	}
	kind, id := subjectColumns(in.Subject)
	notBefore := now
	if in.NotBefore != nil {
		notBefore = *in.NotBefore
	}
	rows, err := q.InsertInboxEvent(ctx, dbgen.InsertInboxEventParams{
		TenantID: in.TenantID, StoreID: in.StoreID, InboxID: in.InboxID,
		Kind: in.Kind, SourceKey: in.SourceKey, SubjectKind: kind, SubjectID: id,
		Payload: payload, NotBefore: timestamp(notBefore), CreatedAt: timestamp(now),
	})
	if err != nil {
		return false, err
	}
	// 不在事务里唤醒：事务还没提交时 worker 读不到这条事件，只会白扫一轮全部门店；业务调用方在 env.AfterCommit(inboxevent.Wake) 登记提交后唤醒。
	return rows > 0, nil
}

var wake = make(chan struct{}, 1)

// Wake 非阻塞地叫醒正在 RunLoop 的 worker；必须在写入事件的事务提交之后调用，事务未提交时 worker 读不到，下一轮轮询才会取到。
func Wake() {
	if wakeHook != nil {
		wakeHook()
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

// wakeHook 仅测试用：设置后 Wake 记一次通知而不真的写缓冲；返回恢复函数。
var wakeHook func()

// SetWakeHookForTest 设置测试用 Wake 观察器，返回恢复函数。
func SetWakeHookForTest(f func()) func() {
	old := wakeHook
	wakeHook = f
	return func() { wakeHook = old }
}

// WakeChannel 返回叫醒信号通道，供收件箱调度循环等待；只读，缓冲为一条待处理信号。
func WakeChannel() <-chan struct{} { return wake }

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

// EnsureInbox 按需建立门店收件箱（staffID 为空）或员工收件箱，并发调用也只有一行。
func EnsureInbox(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, staffID *uuid.UUID) (dbgen.AiInbox, error) {
	tenantID, err := q.StoreTenant(ctx, storeID)
	if err != nil {
		return dbgen.AiInbox{}, err
	}
	if staffID == nil {
		if err := q.InsertStoreInbox(ctx, dbgen.InsertStoreInboxParams{
			TenantID: tenantID, StoreID: storeID,
		}); err != nil {
			return dbgen.AiInbox{}, err
		}
		return q.GetStoreInbox(ctx, dbgen.GetStoreInboxParams{TenantID: tenantID, StoreID: storeID})
	}
	if err := q.InsertStaffInbox(ctx, dbgen.InsertStaffInboxParams{
		TenantID: tenantID, StoreID: storeID, StaffID: staffID,
	}); err != nil {
		return dbgen.AiInbox{}, err
	}
	return q.GetStaffInbox(ctx, dbgen.GetStaffInboxParams{TenantID: tenantID, StoreID: storeID, StaffID: staffID})
}

// WithdrawReminders 撤回一个对象的所有未撤回提醒，各收件人都在内。
func WithdrawReminders(ctx context.Context, q *dbgen.Queries, now time.Time, storeID uuid.UUID, subject Subject) error {
	if subject.Empty() || !subject.Valid() {
		return ErrInvalidReminder
	}
	if err := q.LockOutboxSubject(ctx, dbgen.LockOutboxSubjectParams{
		StoreID: storeID, SubjectKind: subject.Kind, SubjectID: subject.ID,
	}); err != nil {
		return err
	}
	return q.WithdrawOutbox(ctx, dbgen.WithdrawOutboxParams{
		Now: timestamp(now), StoreID: storeID, SubjectKind: subject.Kind, SubjectID: subject.ID,
	})
}

// CancelFollowUps 取消一个对象在这个收件箱里所有 scheduled 的跟进。
func CancelFollowUps(ctx context.Context, q *dbgen.Queries, inbox dbgen.AiInbox, subject Subject) error {
	if subject.Empty() || !subject.Valid() {
		return ErrInvalidEvent
	}
	kind, id := subjectColumns(subject)
	return q.CancelFollowUpTimers(ctx, dbgen.CancelFollowUpTimersParams{
		StoreID: inbox.StoreID, InboxID: inbox.ID, SubjectKind: kind, SubjectID: id,
	})
}

// ResolveSubject 结束一件事：撤回这个对象所有未撤回的 AI 提醒、取消门店收件箱的跟进，
// 并把所有 open 的交办置 cancelled。业务操作在同一个事务里调用它，任一步失败整体回滚。
func ResolveSubject(ctx context.Context, q *dbgen.Queries, now time.Time, storeID uuid.UUID, subject Subject) error {
	if subject.Empty() || !subject.Valid() {
		return ErrInvalidEvent
	}
	if err := q.CancelOpenRequestsForSubject(ctx, dbgen.CancelOpenRequestsForSubjectParams{
		StoreID: storeID, SubjectKind: subject.Kind, SubjectID: subject.ID,
	}); err != nil {
		return err
	}
	if err := WithdrawReminders(ctx, q, now, storeID, subject); err != nil {
		return err
	}
	// 对象状态变化（预约到店/取消、券撤销等）后挂在该对象提醒下仍待确认的草稿失效，不再出现在待确认列表（#725）。
	if _, err := q.ExpirePendingDraftsForSubject(ctx, dbgen.ExpirePendingDraftsForSubjectParams{StoreID: storeID, SubjectKind: subject.Kind, SubjectID: subject.ID}); err != nil {
		return err
	}
	inbox, err := EnsureInbox(ctx, q, storeID, nil)
	if err != nil {
		return err
	}
	return CancelFollowUps(ctx, q, inbox, subject)
}

// EmitCouponUnlinked 写一条团购券取消关联事件。关联撤单释放券和 unlink_coupon_order 共用它，
// 保证两处的 payload 和 source_key 一致。
func EmitCouponUnlinked(ctx context.Context, q *dbgen.Queries, tenantID, storeID uuid.UUID, now time.Time, redemptionID, orderID uuid.UUID) (bool, error) {
	inbox, err := EnsureInbox(ctx, q, storeID, nil)
	if err != nil {
		return false, err
	}
	return EmitTyped(ctx, q, now, EmitInput{
		TenantID: tenantID, StoreID: storeID, InboxID: inbox.ID,
		Kind:      EventCouponUnlinked,
		SourceKey: fmt.Sprintf("coupon_unlinked:%s:%d", redemptionID, now.UnixNano()),
		Subject:   Subject{Kind: SubjectCouponRedemption, ID: redemptionID},
	}, CouponUnlinkedPayload{
		RedemptionID: redemptionID,
		OrderID:      orderID,
		UnlinkedAt:   now,
	})
}

// NotifyOwner 给一位在职老板写一条 tier=now 的提醒；该老板在这个对象上已有待发或已发的提醒就跳过。
// 调用前由调用方按对象拿咨询锁（LockOutboxSubject）。
func NotifyOwner(ctx context.Context, q *dbgen.Queries, now time.Time, tenantID, storeID uuid.UUID, subject Subject, owner uuid.UUID, body string) error {
	// 锁住收件人行再写，写的时候老板刚被停用就不发。
	if _, err := q.GetActiveStaffForShare(ctx, dbgen.GetActiveStaffForShareParams{
		TenantID: tenantID, StoreID: storeID, StaffID: owner,
	}); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	exists, err := q.HasOutboxForSubject(ctx, dbgen.HasOutboxForSubjectParams{
		StoreID: storeID, RecipientID: owner, SubjectKind: subject.Kind, SubjectID: subject.ID,
	})
	if err != nil || exists {
		return err
	}
	_, err = q.InsertOutbox(ctx, dbgen.InsertOutboxParams{
		TenantID: tenantID, StoreID: storeID, RecipientID: owner, Tier: "now",
		SubjectKind: subject.Kind, SubjectID: subject.ID, Body: body, QueuedAt: timestamp(now),
	})
	return err
}

// EnsurePeriodicTimer 对齐指定收件箱里某个周期定时器的到期时间。
func EnsurePeriodicTimer(ctx context.Context, q *dbgen.Queries, tenantID, storeID, inboxID uuid.UUID, key, repeat string, due, now time.Time) (int64, error) {
	return q.EnsurePeriodicTimer(ctx, dbgen.EnsurePeriodicTimerParams{
		TenantID: tenantID, StoreID: storeID, InboxID: inboxID,
		PeriodicKey: &key, Repeat: &repeat, DueAt: timestamp(due), CreatedAt: timestamp(now), Now: timestamp(now),
	})
}

// EnsureStorePeriodicTimer 每轮把门店级周期定时器对齐到 dueFn 返回的时刻。
func EnsureStorePeriodicTimer(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, key, repeat string, dueFn func() (time.Time, error)) (int64, error) {
	tenantID, err := q.StoreTenant(ctx, storeID)
	if err != nil {
		return 0, err
	}
	inbox, err := EnsureInbox(ctx, q, storeID, nil)
	if err != nil {
		return 0, err
	}
	due, err := dueFn()
	if err != nil {
		return 0, err
	}
	return EnsurePeriodicTimer(ctx, q, tenantID, storeID, inbox.ID, key, repeat, due, now)
}

// PeriodicKeyOf 读周期事件载荷里的 periodic_key；不是周期事件或载荷非法时返回空串。
func PeriodicKeyOf(event dbgen.AiInboxEvent) string {
	if event.Kind != EventPeriodicDue {
		return ""
	}
	payload, err := DecodePayload[PeriodicDuePayload](event.Payload)
	if err != nil {
		slog.Error("invalid periodic_due event payload", "event_id", event.ID, "err", err)
		return ""
	}
	return payload.PeriodicKey
}

// AllEventsMatch 报告非空事件列表是否全部满足 pred。
func AllEventsMatch(events []dbgen.AiInboxEvent, pred func(dbgen.AiInboxEvent) bool) bool {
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
