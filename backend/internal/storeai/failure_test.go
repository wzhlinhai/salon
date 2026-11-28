package storeai_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func failingRun(context.Context, storeai.RunInput) (storeai.RunResult, error) {
	return storeai.RunResult{}, errors.New("内部错误：顾客张三丰 13800001111")
}

// exhaustRetries 让事件连续失败三次（重试间隔 1、2 分钟），第三次置 failed；返回最后一次运行的时刻。
func exhaustRetries(t *testing.T, shop *optest.Shop, t0 time.Time) time.Time {
	t.Helper()
	runOnce(t, shop, t0, failingRun)
	runOnce(t, shop, t0.Add(2*time.Minute), failingRun)
	last := t0.Add(5 * time.Minute)
	runOnce(t, shop, last, failingRun)
	return last
}

func hireOwner(t *testing.T, shop *optest.Shop, name, number, account string) uuid.UUID {
	t.Helper()
	id, _ := shop.Hire(name, number, account, shop.Role(perm.OwnerRoleName))
	return id
}

func TestFailedEventNotifiesActiveOwners(t *testing.T) {
	shop := open(t)
	second := hireOwner(t, shop, "二老板", "010", "owner2")
	inactive := hireOwner(t, shop, "停用老板", "011", "owner3")
	shop.Call(t, shop.Owner, "deactivate_staff", map[string]any{"staff_id": inactive}, 200)
	stylist, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	inbox := storeInbox(t, shop)
	t0 := at("2026-11-27", 10, 0)
	id := uuid.New()
	emitEvent(t, shop, inbox, t0, storeai.EventCouponRedeemed, source("fail"),
		storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}, `{"customer_name":"张三丰","mobile":"13800001111"}`)
	runOnce(t, shop, t0, failingRun)
	if rows := failureRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("notified before the retry limit: %v", rows)
	}
	runOnce(t, shop, t0.Add(2*time.Minute), failingRun)
	runOnce(t, shop, t0.Add(5*time.Minute), failingRun)

	want := "AI 没办成：团购券核销，对象：团购核销记录（" + id.String()[:8] + "）。原因：多次重试仍失败"
	for _, owner := range []uuid.UUID{shop.Res.OwnerID, second} {
		rows := failureRows(t, shop, owner)
		if len(rows) != 1 || rows[0] != want {
			t.Fatalf("owner %s reminders = %v, want [%s]", owner, rows, want)
		}
	}
	for _, other := range []uuid.UUID{inactive, stylist} {
		if rows := failureRows(t, shop, other); len(rows) != 0 {
			t.Fatalf("non-owner or inactive owner notified: %v", rows)
		}
	}
	for _, leaked := range []string{"张三丰", "13800001111", "内部错误"} {
		if strings.Contains(want, leaked) {
			t.Fatalf("body leaks %q", leaked)
		}
	}
	var stored []string
	for _, row := range outboxRows(t, shop, shop.Res.OwnerID) {
		stored = append(stored, row.Body)
	}
	for _, body := range stored {
		if strings.Contains(body, "张三丰") || strings.Contains(body, "13800001111") {
			t.Fatalf("stored reminder leaks customer data: %s", body)
		}
	}
}

func TestFailedEventReminderOncePerSubject(t *testing.T) {
	shop := open(t)
	second := hireOwner(t, shop, "二老板", "010", "owner2")
	inbox := storeInbox(t, shop)
	subject := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: uuid.New()}
	t0 := at("2026-11-27", 10, 0)
	emitEvent(t, shop, inbox, t0, storeai.EventCouponRedeemed, source("first"), subject, "{}")
	last := exhaustRetries(t, shop, t0)
	// 第二个事件在同一对象上再次失败：老板已有这个对象的失败提醒，不再发；提醒已经送出（sent）也算有。
	later := last.Add(time.Hour)
	emitEvent(t, shop, inbox, later, storeai.EventCouponLinked, source("second"), subject, "{}")
	exhaustRetries(t, shop, later)
	for _, owner := range []uuid.UUID{shop.Res.OwnerID, second} {
		if rows := failureRows(t, shop, owner); len(rows) != 1 {
			t.Fatalf("owner %s reminders = %v, want exactly one", owner, rows)
		}
	}
	// 换一个对象仍然通知。
	other := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: uuid.New()}
	emitEvent(t, shop, inbox, later.Add(time.Hour), storeai.EventCouponRedeemed, source("third"), other, "{}")
	exhaustRetries(t, shop, later.Add(time.Hour))
	if rows := failureRows(t, shop, shop.Res.OwnerID); len(rows) != 2 {
		t.Fatalf("reminders = %v, want one per subject", rows)
	}
}

func TestFailedEventWithoutSubjectStillNotifies(t *testing.T) {
	shop := open(t)
	inbox := storeInbox(t, shop)
	t0 := at("2026-11-27", 10, 0)
	emitEvent(t, shop, inbox, t0, storeai.EventPeriodicDue, source("nosubject"), storeai.Subject{}, "{}")
	exhaustRetries(t, shop, t0)
	rows := outboxRows(t, shop, shop.Res.OwnerID)
	events := allEvents(t, shop, inbox.ID)
	if len(rows) != 1 || rows[0].SubjectKind != storeai.SubjectAIFailure || rows[0].SubjectID != events[0].ID {
		t.Fatalf("rows = %+v, event = %v", rows, events[0].ID)
	}
	if want := "AI 没办成：定时汇总，对象：无。原因：多次重试仍失败"; rows[0].Body != want {
		t.Fatalf("body = %q, want %q", rows[0].Body, want)
	}
}

func TestInterruptedEventsFailAndNotify(t *testing.T) {
	shop := open(t)
	inbox := storeInbox(t, shop)
	now := at("2026-11-27", 10, 0)
	id := uuid.New()
	emitEvent(t, shop, inbox, now, storeai.EventRequest, source("crash"), storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}, "{}")
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, "UPDATE ai_inbox_events SET status='running', attempts=$2 WHERE inbox_id=$1", inbox.ID, storeai.MaxAttempts)
	dbtest.Exec(t, tx, "UPDATE ai_inboxes SET lease_until=$1 WHERE id=$2", now.Add(-time.Minute), inbox.ID)
	dbtest.Commit(t, tx)
	runOnce(t, shop, now, noRun)
	events := allEvents(t, shop, inbox.ID)
	if len(events) != 1 || events[0].Status != "failed" {
		t.Fatalf("events = %+v", events)
	}
	want := "AI 没办成：交办，对象：团购核销记录（" + id.String()[:8] + "）。原因：多次运行中断"
	if rows := failureRows(t, shop, shop.Res.OwnerID); len(rows) != 1 || rows[0] != want {
		t.Fatalf("reminders = %v, want [%s]", rows, want)
	}
}

func TestInterruptedEventsBelowLimitDoNotNotify(t *testing.T) {
	shop := open(t)
	inbox := storeInbox(t, shop)
	now := at("2026-11-27", 10, 0)
	emitEvent(t, shop, inbox, now, storeai.EventRequest, source("crash"), storeai.Subject{}, "{}")
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, "UPDATE ai_inbox_events SET status='running', attempts=1 WHERE inbox_id=$1", inbox.ID)
	dbtest.Exec(t, tx, "UPDATE ai_inboxes SET lease_until=$1 WHERE id=$2", now.Add(-time.Minute), inbox.ID)
	dbtest.Commit(t, tx)
	runOnce(t, shop, now, noRun)
	if rows := failureRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("notified for an event that will be retried: %v", rows)
	}
}

func TestRunLimitWithLostLeaseWritesNothing(t *testing.T) {
	shop := open(t)
	inbox := storeInbox(t, shop)
	now := at("2026-11-27", 10, 0)
	emitEvent(t, shop, inbox, now, storeai.EventRequest, source("limit-lease"), storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: uuid.New()}, "{}")
	runOnce(t, shop, now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		if _, err := shop.Pool.Exec(ctx, "UPDATE ai_inboxes SET lease_token=$1 WHERE id=$2", uuid.New(), inbox.ID); err != nil {
			return storeai.RunResult{}, err
		}
		return storeai.RunResult{Messages: []byte(`[{"saved":1}]`), Status: "active"}, &storeai.RunLimitError{Detail: "重复调用 x"}
	})
	events := allEvents(t, shop, inbox.ID)
	if len(events) != 1 || events[0].Status != "running" || events[0].LastError != nil {
		t.Fatalf("events = %+v", events)
	}
	if sessions := allSessions(t, shop, inbox.ID); len(sessions) != 1 || string(sessions[0].Messages) != `[]` {
		t.Fatalf("sessions = %+v", sessions)
	}
	if rows := failureRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("notified without the lease: %v", rows)
	}
}
