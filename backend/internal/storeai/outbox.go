package storeai

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// PutReminderInput 是写一条 AI 提醒所需的字段。
type PutReminderInput struct {
	StoreID     uuid.UUID
	RecipientID uuid.UUID
	Tier        string
	Subject     Subject
	Body        string
	SessionID   *uuid.UUID
}

// PutReminder 写一条 AI 提醒：同一收件人同一对象还没发就替换，已经发过就接在话题父条下面，
// 都没有就新建话题父条。同一对象的并发写入用事务咨询锁串行。
func PutReminder(ctx context.Context, q *dbgen.Queries, now time.Time, in PutReminderInput) (dbgen.AiOutbox, error) {
	if in.Tier != "now" && in.Tier != "daily" && in.Tier != "weekly" {
		return dbgen.AiOutbox{}, ErrInvalidReminder
	}
	if in.Subject.Empty() || !in.Subject.Valid() {
		return dbgen.AiOutbox{}, ErrInvalidReminder
	}
	if length := utf8.RuneCountInString(in.Body); length < 1 || length > 200 {
		return dbgen.AiOutbox{}, ErrInvalidReminder
	}
	tenantID, err := q.StoreTenant(ctx, in.StoreID)
	if err != nil {
		return dbgen.AiOutbox{}, err
	}
	if err := q.LockOutboxSubject(ctx, dbgen.LockOutboxSubjectParams{
		StoreID:     in.StoreID,
		SubjectKind: in.Subject.Kind, SubjectID: in.Subject.ID,
	}); err != nil {
		return dbgen.AiOutbox{}, err
	}
	if _, err := q.GetActiveStaffForShare(ctx, dbgen.GetActiveStaffForShareParams{
		TenantID: tenantID, StoreID: in.StoreID, StaffID: in.RecipientID,
	}); errors.Is(err, pgx.ErrNoRows) {
		return dbgen.AiOutbox{}, ErrRecipientNotFound
	} else if err != nil {
		return dbgen.AiOutbox{}, err
	}
	queued, err := q.GetQueuedOutbox(ctx, dbgen.GetQueuedOutboxParams{
		StoreID: in.StoreID, RecipientID: in.RecipientID, SubjectKind: in.Subject.Kind, SubjectID: in.Subject.ID,
	})
	if err == nil {
		replaced, replaceErr := q.ReplaceQueuedOutbox(ctx, dbgen.ReplaceQueuedOutboxParams{
			Body: in.Body, Tier: in.Tier, QueuedAt: timestamp(now), ID: queued.ID, StoreID: in.StoreID,
		})
		if replaceErr == nil {
			return replaced, nil
		}
		if !errors.Is(replaceErr, pgx.ErrNoRows) {
			return dbgen.AiOutbox{}, replaceErr
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return dbgen.AiOutbox{}, err
	}
	var parentID *uuid.UUID
	parent, err := q.GetSentOutboxParent(ctx, dbgen.GetSentOutboxParentParams{
		StoreID: in.StoreID, RecipientID: in.RecipientID, SubjectKind: in.Subject.Kind, SubjectID: in.Subject.ID,
	})
	if err == nil {
		parentID = &parent.ID
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return dbgen.AiOutbox{}, err
	}
	return q.InsertOutbox(ctx, dbgen.InsertOutboxParams{
		TenantID: tenantID, StoreID: in.StoreID, RecipientID: in.RecipientID, Tier: in.Tier,
		SubjectKind: in.Subject.Kind, SubjectID: in.Subject.ID, ParentID: parentID, Body: in.Body,
		SessionID: in.SessionID, QueuedAt: timestamp(now),
	})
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

// WithdrawRemindersFor 撤回一个对象在某位收件人那里所有未撤回的提醒；转交时只撤回原收件人的。
func WithdrawRemindersFor(ctx context.Context, q *dbgen.Queries, now time.Time, storeID, recipientID uuid.UUID, subject Subject) error {
	if subject.Empty() || !subject.Valid() {
		return ErrInvalidReminder
	}
	if err := q.LockOutboxSubject(ctx, dbgen.LockOutboxSubjectParams{
		StoreID:     storeID,
		SubjectKind: subject.Kind, SubjectID: subject.ID,
	}); err != nil {
		return err
	}
	return q.WithdrawOutboxForRecipient(ctx, dbgen.WithdrawOutboxForRecipientParams{
		Now: timestamp(now), StoreID: storeID, RecipientID: recipientID,
		SubjectKind: subject.Kind, SubjectID: subject.ID,
	})
}

// InboxNotifyFunc 是提醒派发或草稿挂载后向实时推送（例如 SSE Hub）发送事件的可选回调，严格携带租户、门店和员工三元组。
type InboxNotifyFunc func(tenantID, storeID, staffID uuid.UUID, kind string, reminderID uuid.UUID, tier string)

var (
	inboxNotifyMu sync.RWMutex
	onInboxNotify InboxNotifyFunc
)

// SetOnInboxNotify 注册收件箱实时通知回调（线程安全）；传 nil 清除回调。
func SetOnInboxNotify(fn InboxNotifyFunc) {
	inboxNotifyMu.Lock()
	onInboxNotify = fn
	inboxNotifyMu.Unlock()
}

// NotifyDefaultInbox 是把收件箱回调接到 DefaultInboxHub 的标准适配器，按 (tenantID, storeID, staffID) 严格隔离推送。
func NotifyDefaultInbox(tenantID, storeID, staffID uuid.UUID, kind string, reminderID uuid.UUID, tier string) {
	var remID *uuid.UUID
	if reminderID != uuid.Nil {
		id := reminderID
		remID = &id
	}
	DefaultInboxHub.Notify(tenantID, storeID, staffID, InboxEvent{
		Kind:       kind,
		ReminderID: remID,
		Tier:       tier,
	})
}

type inboxNotification struct {
	tenantID   uuid.UUID
	storeID    uuid.UUID
	staffID    uuid.UUID
	kind       string
	reminderID uuid.UUID
	tier       string
}

func notifyInboxBatch(items []inboxNotification) {
	if len(items) == 0 {
		return
	}
	inboxNotifyMu.RLock()
	fn := onInboxNotify
	inboxNotifyMu.RUnlock()
	if fn == nil {
		return
	}
	for _, item := range items {
		fn(item.tenantID, item.storeID, item.staffID, item.kind, item.reminderID, item.tier)
	}
}

// runDispatcher 送 tier=now 的 queued 提醒；当日和每周档由员工的汇总运行合并成一条发出。
// 派发前按门店设置给不在班收件人的「立即」通知另抄送一条给当班同岗位或店长，原条保留。
// 没有待送的「立即」行时不读设置和打卡；返回本次派发的提醒列表，供调用方在事务提交后推送实时通知。
func runDispatcher(ctx context.Context, q *dbgen.Queries, tenantID, storeID uuid.UUID, now time.Time) ([]inboxNotification, error) {
	rows, err := q.ListQueuedNowOutbox(ctx, storeID)
	if err != nil {
		return nil, err
	}
	var dispatched []inboxNotification
	if len(rows) > 0 {
		day, rules, err := settings.CurrentRules(ctx, q, storeID, now)
		if err != nil {
			return nil, err
		}
		if mode := rules.AIOffDutyNowRedirect(); mode != "off" {
			if err := redirectOffDutyNow(ctx, q, now, storeID, day, mode, rows); err != nil {
				return nil, err
			}
		}
		// 重读待派发的 now 行（含刚插入的抄送行），事务提交后逐条推送实时通知。
		finalRows, err := q.ListQueuedNowOutbox(ctx, storeID)
		if err != nil {
			return nil, err
		}
		dispatched = make([]inboxNotification, 0, len(finalRows))
		for _, row := range finalRows {
			dispatched = append(dispatched, inboxNotification{
				tenantID: tenantID, storeID: storeID, staffID: row.RecipientID, kind: InboxEventUrgentReminder, reminderID: row.ID, tier: row.Tier,
			})
		}
	}
	if err := q.DispatchNowOutbox(ctx, dbgen.DispatchNowOutboxParams{Now: timestamp(now), StoreID: storeID}); err != nil {
		return nil, err
	}
	return dispatched, nil
}

type queuedNowTarget struct {
	recipientID uuid.UUID
	subjectKind string
	subjectID   uuid.UUID
}

// redirectOffDutyNow 给不在班收件人的 queued tier=now 行另插一条抄送：
// 原条不撤回、不改正文；目标按门店设置选当班同岗位或当班店长，不兜底老板。
// 目标在同一对象上已经有 queued tier=now 行时不插重复副本。
// rows 是调用方刚取到的 queued tier=now 行，这里不再查第二遍。
func redirectOffDutyNow(ctx context.Context, q *dbgen.Queries, now time.Time, storeID uuid.UUID, day time.Time, mode string, rows []dbgen.AiOutbox) error {
	store, err := loadHandoverStore(ctx, q, storeID, day)
	if err != nil {
		return err
	}
	queued := make(map[queuedNowTarget]bool, len(rows))
	for _, row := range rows {
		queued[queuedNowTarget{recipientID: row.RecipientID, subjectKind: row.SubjectKind, subjectID: row.SubjectID}] = true
	}
	for _, row := range rows {
		original, ok := store.staff[row.RecipientID]
		if !ok {
			continue
		}
		if duty, ok := store.duty[row.RecipientID]; ok && duty.onDuty {
			continue
		}
		target, ok := store.offDutyRedirectTarget(row.RecipientID, mode)
		if !ok {
			continue
		}
		key := queuedNowTarget{recipientID: target, subjectKind: row.SubjectKind, subjectID: row.SubjectID}
		// 先拿这个对象的咨询锁，再判断已有 queued、查话题父条和插副本：撤回和写入也先拿这把锁，
		// 不拿的话，撤回提交在列表读取之后、副本插入之前，副本就会漏撤。
		// 列表读取在锁之前，所以拿到锁后要重读原条：已撤回、已被替换成别的档就不抄送。
		if err := q.LockOutboxSubject(ctx, dbgen.LockOutboxSubjectParams{
			StoreID: storeID, SubjectKind: row.SubjectKind, SubjectID: row.SubjectID,
		}); err != nil {
			return err
		}
		fresh, err := q.GetQueuedOutbox(ctx, dbgen.GetQueuedOutboxParams{
			StoreID: storeID, RecipientID: row.RecipientID, SubjectKind: row.SubjectKind, SubjectID: row.SubjectID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		} else if err != nil {
			return err
		}
		if fresh.Tier != "now" {
			continue
		}
		row = fresh
		if queued[key] {
			continue
		}
		var parentID *uuid.UUID
		parent, err := q.GetSentOutboxParent(ctx, dbgen.GetSentOutboxParentParams{
			StoreID: storeID, RecipientID: target, SubjectKind: row.SubjectKind, SubjectID: row.SubjectID,
		})
		if err == nil {
			parentID = &parent.ID
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := q.InsertOutbox(ctx, dbgen.InsertOutboxParams{
			TenantID: row.TenantID, StoreID: storeID, RecipientID: target, Tier: "now",
			SubjectKind: row.SubjectKind, SubjectID: row.SubjectID, ParentID: parentID,
			Body: redirectBody(original.Name, row.Body), SessionID: row.SessionID, QueuedAt: timestamp(now),
		}); err != nil {
			return err
		}
		queued[key] = true
	}
	return nil
}

// redirectBody 拼抄送正文「替{原收件人姓名}收：{原正文}」，总长按 rune 截到 200 字。
func redirectBody(name, text string) string {
	prefix := fmt.Sprintf("替%s收：", name)
	// 员工姓名上限 50 字（staff_ops.go maxLength:"50"），前缀最长 53 字，所以 limit 不会为负。
	limit := 200 - utf8.RuneCountInString(prefix)
	runes := []rune(text)
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return prefix + string(runes)
}
