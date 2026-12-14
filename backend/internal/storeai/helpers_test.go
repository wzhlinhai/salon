package storeai_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func open(t *testing.T) *optest.Shop {
	t.Helper()
	return optest.OpenShop(t)
}

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

func at(day string, hour, minute int) time.Time {
	d, err := time.ParseInLocation(settings.DateLayout, day, settings.Location)
	if err != nil {
		panic(err)
	}
	return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, settings.Location)
}

func storeInbox(t *testing.T, shop *optest.Shop) dbgen.AiInbox {
	t.Helper()
	return ensureInbox(t, shop, nil)
}

func staffInbox(t *testing.T, shop *optest.Shop, staffID uuid.UUID) dbgen.AiInbox {
	t.Helper()
	return ensureInbox(t, shop, &staffID)
}

func ensureInbox(t *testing.T, shop *optest.Shop, staffID *uuid.UUID) dbgen.AiInbox {
	t.Helper()
	var inbox dbgen.AiInbox
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		inbox, err = storeai.EnsureInbox(context.Background(), q, shop.Res.StoreID, staffID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return inbox
}

func emitEvent(t *testing.T, shop *optest.Shop, inbox dbgen.AiInbox, now time.Time, kind, sourceKey string, subject storeai.Subject, payload string) bool {
	t.Helper()
	if payload == "" {
		payload = "{}"
	}
	var inserted bool
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		inserted, err = storeai.Emit(context.Background(), q, now, storeai.EmitInput{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID,
			Kind: kind, SourceKey: sourceKey, Subject: subject, Payload: []byte(payload),
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return inserted
}

// allEvents 返回收件箱里的事件，不含每小时的 AI 告警检查事件（用 allEventsWithAlerts 取全部）。
func allEvents(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiInboxEvent {
	t.Helper()
	var events []dbgen.AiInboxEvent
	for _, event := range allEventsWithAlerts(t, shop, inboxID) {
		if !strings.Contains(string(event.Payload), storeai.AIAlertCheck) {
			events = append(events, event)
		}
	}
	return events
}

func allEventsWithAlerts(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiInboxEvent {
	t.Helper()
	var events []dbgen.AiInboxEvent
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		events, err = q.ListInboxEvents(context.Background(), inboxID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// allTimers 返回收件箱里的定时器，不含门店收件箱每轮自动建的回访清单和工资锁定前检查定时器、每个收件箱每天一个的夜间整理定时器、门店收件箱每小时一个的 AI 告警检查定时器；回访清单那个用 revisitTimer 取。
func allTimers(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiTimer {
	t.Helper()
	timers := []dbgen.AiTimer{}
	for _, timer := range rawTimers(t, shop, inboxID) {
		if timer.PeriodicKey == nil || (*timer.PeriodicKey != storeai.RevisitList && *timer.PeriodicKey != storeai.PayrollPrecheck && *timer.PeriodicKey != storeai.MemoryNightly && *timer.PeriodicKey != storeai.AIAlertCheck && *timer.PeriodicKey != storeai.TrendBrief && *timer.PeriodicKey != storeai.LateArrivalScan && *timer.PeriodicKey != storeai.EndOfDaySweep) {
			timers = append(timers, timer)
		}
	}
	return timers
}

func rawTimers(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiTimer {
	t.Helper()
	var timers []dbgen.AiTimer
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		timers, err = q.ListTimers(context.Background(), inboxID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return timers
}

// allSessions 返回收件箱里的会话，不含 AI 告警检查留下的运行记录（用 allSessionsWithAlerts 取全部）。
func allSessions(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiSession {
	t.Helper()
	var sessions []dbgen.AiSession
	alertSessions := map[uuid.UUID]bool{}
	for _, event := range allEventsWithAlerts(t, shop, inboxID) {
		if event.SessionID != nil && strings.Contains(string(event.Payload), storeai.AIAlertCheck) {
			alertSessions[*event.SessionID] = true
		}
	}
	for _, session := range allSessionsWithAlerts(t, shop, inboxID) {
		if !alertSessions[session.ID] {
			sessions = append(sessions, session)
		}
	}
	return sessions
}

func allSessionsWithAlerts(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiSession {
	t.Helper()
	var sessions []dbgen.AiSession
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		sessions, err = q.ListSessions(context.Background(), inboxID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return sessions
}

func outboxRows(t *testing.T, shop *optest.Shop, recipientID uuid.UUID) []dbgen.AiOutbox {
	t.Helper()
	var rows []dbgen.AiOutbox
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		rows, err = q.ListOutboxForRecipient(context.Background(), dbgen.ListOutboxForRecipientParams{
			StoreID: shop.Res.StoreID, RecipientID: recipientID,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func requestByID(t *testing.T, shop *optest.Shop, id uuid.UUID) dbgen.AiRequest {
	t.Helper()
	var request dbgen.AiRequest
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		request, err = q.GetRequest(context.Background(), id)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func runOnce(t *testing.T, shop *optest.Shop, now time.Time, run storeai.RunFunc) {
	t.Helper()
	runOnceClock(t, shop, func() time.Time { return now }, run)
}

func runOnceClock(t *testing.T, shop *optest.Shop, clock func() time.Time, run storeai.RunFunc) {
	t.Helper()
	storeai.RunOnce(t.Context(), shop.Pool, clock, skipAlertChecks(run), discardLogger())
}

func noRun(context.Context, storeai.RunInput) (storeai.RunResult, error) {
	return storeai.RunResult{}, nil
}

func insertOutbox(t *testing.T, shop *optest.Shop, recipientID uuid.UUID, tier string, subject storeai.Subject, body, status string, parentID *uuid.UUID, sentAt, readAt, withdrawnAt *time.Time) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	err := tx.QueryRow(context.Background(), `
		INSERT INTO ai_outbox (tenant_id,store_id,recipient_id,tier,subject_kind,subject_id,parent_id,body,status,queued_at,sent_at,read_at,withdrawn_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING id`,
		shop.Res.TenantID, shop.Res.StoreID, recipientID, tier, subject.Kind, subject.ID, parentID, body, status,
		at("2026-11-27", 8, 0), sentAt, readAt, withdrawnAt).Scan(&id)
	if err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	return id
}

func waitLockWaiters(t *testing.T, shop *optest.Shop, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		waiting, err := dbtest.LockWaits(ctx, shop.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if waiting >= want {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("expected at least %d lock waiters, observed %d", want, waiting)
		case <-ticker.C:
		}
	}
}

func uniqueSubject(kind string) storeai.Subject {
	return storeai.Subject{Kind: kind, ID: uuid.New()}
}

func source(prefix string) string { return fmt.Sprintf("%s:%s", prefix, uuid.NewString()) }

// skipAlertChecks 让测试自己的运行函数不接每小时的 AI 告警检查事件：时钟往后拨时它们会到点，
// 但不是这些测试要看的事；这些事件交给一个什么都不做的运行，告警检查自己的测试直接用 tickAlerts。
func skipAlertChecks(run storeai.RunFunc) storeai.RunFunc {
	if run == nil {
		return nil
	}
	return func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		if len(in.Events) > 0 && !slices.ContainsFunc(in.Events, func(e dbgen.AiInboxEvent) bool { return !strings.Contains(string(e.Payload), storeai.AIAlertCheck) }) {
			return storeai.RunResult{Status: "closed"}, nil
		}
		return run(ctx, in)
	}
}
