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

	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

// eventForModel 是规则路径都不办的门店事件：只关心模型那一段的测试用它叫起门店运行。
const eventForModel = storeai.EventRequestAnswered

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

func inTenant[T any](t *testing.T, shop *optest.Shop, fn func(q *dbgen.Queries) (T, error)) T {
	t.Helper()
	var out T
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		out, err = fn(q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func ensureInbox(t *testing.T, shop *optest.Shop, staffID *uuid.UUID) dbgen.AiInbox {
	t.Helper()
	return inTenant(t, shop, func(q *dbgen.Queries) (dbgen.AiInbox, error) {
		return storeai.EnsureInbox(context.Background(), q, shop.Res.StoreID, staffID)
	})
}

func emitEvent(t *testing.T, shop *optest.Shop, inbox dbgen.AiInbox, now time.Time, kind, sourceKey string, subject storeai.Subject, payload string) bool {
	t.Helper()
	if payload == "" {
		payload = "{}"
	}
	return inTenant(t, shop, func(q *dbgen.Queries) (bool, error) {
		return storeai.Emit(context.Background(), q, now, storeai.EmitInput{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID,
			Kind: kind, SourceKey: sourceKey, Subject: subject, Payload: []byte(payload),
		})
	})
}

// allEvents 返回收件箱里的事件，不含每小时的 AI 告警检查事件（用 allEventsWithAlerts 取全部）。
func allEvents(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiInboxEvent {
	t.Helper()
	var events []dbgen.AiInboxEvent
	for _, event := range allEventsWithAlerts(t, shop, inboxID) {
		if !strings.Contains(string(event.Payload), storeobs.AIAlertCheck) {
			events = append(events, event)
		}
	}
	return events
}

func allEventsWithAlerts(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiInboxEvent {
	t.Helper()
	return inTenant(t, shop, func(q *dbgen.Queries) ([]dbgen.AiInboxEvent, error) {
		return q.ListInboxEvents(context.Background(), inboxID)
	})
}

// allTimers 返回收件箱里的定时器，不含门店收件箱每轮自动建的回访清单和工资锁定前检查定时器、每个收件箱每天一个的夜间整理定时器、门店收件箱每小时一个的 AI 告警检查定时器；回访清单那个用 revisitTimer 取。
func allTimers(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiTimer {
	t.Helper()
	timers := []dbgen.AiTimer{}
	for _, timer := range rawTimers(t, shop, inboxID) {
		if timer.PeriodicKey == nil || (*timer.PeriodicKey != storeai.RevisitList && *timer.PeriodicKey != aibriefs.PayrollPrecheck && *timer.PeriodicKey != aimemory.MemoryNightly && *timer.PeriodicKey != storeobs.AIAlertCheck && *timer.PeriodicKey != storeai.TrendBrief && *timer.PeriodicKey != storeai.LateArrivalScan && *timer.PeriodicKey != storeai.EndOfDaySweep) {
			timers = append(timers, timer)
		}
	}
	return timers
}

func rawTimers(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiTimer {
	t.Helper()
	return inTenant(t, shop, func(q *dbgen.Queries) ([]dbgen.AiTimer, error) {
		return q.ListTimers(context.Background(), inboxID)
	})
}

// allSessions 返回收件箱里的会话，不含 AI 告警检查留下的运行记录（用 allSessionsWithAlerts 取全部）。
func allSessions(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiSession {
	t.Helper()
	var sessions []dbgen.AiSession
	alertSessions := map[uuid.UUID]bool{}
	for _, event := range allEventsWithAlerts(t, shop, inboxID) {
		if event.SessionID != nil && strings.Contains(string(event.Payload), storeobs.AIAlertCheck) {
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
	return inTenant(t, shop, func(q *dbgen.Queries) ([]dbgen.AiSession, error) {
		return q.ListSessions(context.Background(), inboxID)
	})
}

func outboxRows(t *testing.T, shop *optest.Shop, recipientID uuid.UUID) []dbgen.AiOutbox {
	t.Helper()
	return inTenant(t, shop, func(q *dbgen.Queries) ([]dbgen.AiOutbox, error) {
		return q.ListOutboxForRecipient(context.Background(), dbgen.ListOutboxForRecipientParams{
			StoreID: shop.Res.StoreID, RecipientID: recipientID,
		})
	})
}

func requestByID(t *testing.T, shop *optest.Shop, id uuid.UUID) dbgen.AiRequest {
	t.Helper()
	return inTenant(t, shop, func(q *dbgen.Queries) (dbgen.AiRequest, error) {
		return q.GetRequest(context.Background(), id)
	})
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
	id := uuid.New()
	dbtest.ExecTenant(t, shop.Pool, shop.Res.TenantID, `
		INSERT INTO ai_outbox (id,tenant_id,store_id,recipient_id,tier,subject_kind,subject_id,parent_id,body,status,queued_at,sent_at,read_at,withdrawn_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		id, shop.Res.TenantID, shop.Res.StoreID, recipientID, tier, subject.Kind, subject.ID, parentID, body, status,
		at("2026-11-27", 8, 0), sentAt, readAt, withdrawnAt)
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
		if len(in.Events) > 0 && !slices.ContainsFunc(in.Events, func(e dbgen.AiInboxEvent) bool { return !strings.Contains(string(e.Payload), storeobs.AIAlertCheck) }) {
			return storeai.RunResult{Status: "closed"}, nil
		}
		return run(ctx, in)
	}
}

func testMeta(path string) aimemory.MemoryMeta {
	switch {
	case strings.HasPrefix(path, "notes/"):
		return aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceChat, Durable: true}
	case strings.HasPrefix(path, "progress/"):
		return aimemory.MemoryMeta{Kind: aimemory.KindProgress, Source: aimemory.SourceChat}
	}
	return aimemory.MemoryMeta{Source: aimemory.SourceChat, Durable: true}
}

var testChange = aimemory.MemoryChange{Origin: aimemory.OriginTool}

func writeMemory(t *testing.T, shop *optest.Shop, inboxID uuid.UUID, path, content string) {
	t.Helper()
	if err := writeMemoryErr(shop, inboxID, path, content, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func writeMemoryErr(shop *optest.Shop, inboxID uuid.UUID, path, content string, now time.Time) error {
	return db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		return aimemory.WriteMemory(context.Background(), q, now, inboxID, path, content, testMeta(path), testChange)
	})
}

func writeMemoryMeta(shop *optest.Shop, inboxID uuid.UUID, path, content string, meta aimemory.MemoryMeta, now time.Time) error {
	return db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		return aimemory.WriteMemory(context.Background(), q, now, inboxID, path, content, meta, testChange)
	})
}

func readMemory(t *testing.T, shop *optest.Shop, inboxID uuid.UUID, path string) string {
	t.Helper()
	return inTenant(t, shop, func(q *dbgen.Queries) (string, error) {
		return aimemory.ReadMemory(context.Background(), q, inboxID, path)
	})
}

func listMemory(shop *optest.Shop, inboxID uuid.UUID) ([]aimemory.MemoryFile, error) {
	var files []aimemory.MemoryFile
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		files, err = aimemory.ListMemory(context.Background(), q, inboxID)
		return err
	})
	return files, err
}
