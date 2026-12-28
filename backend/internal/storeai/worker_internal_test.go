package storeai

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

type internalShop struct {
	pool *pgxpool.Pool
	res  staff.BootstrapResult
}

func openInternalShop(t *testing.T) *internalShop {
	t.Helper()
	pool := dbtest.NewPool(t)
	res, err := staff.Bootstrap(context.Background(), pool, staff.BootstrapInput{
		TenantName: "本店", StoreName: "本店", OwnerName: "王老板", OwnerNumber: "001",
		OwnerAccount: "boss", OwnerPassword: "owner-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	return &internalShop{pool: pool, res: res}
}

func internalTime(day string, hour, minute int) time.Time {
	d, err := time.ParseInLocation(settings.DateLayout, day, settings.Location)
	if err != nil {
		panic(err)
	}
	return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, settings.Location)
}

func TestSortEventsOrder(t *testing.T) {
	t0 := internalTime("2026-11-27", 10, 0)
	events := []dbgen.AiInboxEvent{
		{ID: uuid.New(), CreatedAt: pgtype.Timestamptz{Time: t0.Add(2 * time.Second), Valid: true}},
		{ID: uuid.New(), CreatedAt: pgtype.Timestamptz{Time: t0, Valid: true}},
		{ID: uuid.New(), CreatedAt: pgtype.Timestamptz{Time: t0.Add(time.Second), Valid: true}},
	}
	sortEvents(events)
	for i := 1; i < len(events); i++ {
		if events[i].CreatedAt.Time.Before(events[i-1].CreatedAt.Time) {
			t.Fatalf("events not sorted: %+v", events)
		}
	}
}

func TestCrashedAttemptsReachFailed(t *testing.T) {
	shop := openInternalShop(t)
	ctx := context.Background()
	now := internalTime("2026-11-27", 10, 0)
	var inbox dbgen.AiInbox
	err := db.InTenant(ctx, shop.pool, shop.res.TenantID, func(q *dbgen.Queries) error {
		var err error
		inbox, err = EnsureInbox(ctx, q, shop.res.StoreID, nil)
		if err != nil {
			return err
		}
		_, err = Emit(ctx, q, now, EmitInput{
			TenantID: shop.res.TenantID, StoreID: shop.res.StoreID, InboxID: inbox.ID,
			Kind: EventRequest, SourceKey: "crash", Payload: []byte(`{}`),
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		token := uuid.New()
		_, events, ok, err := claimInbox(ctx, shop.pool, shop.res.TenantID, shop.res.StoreID, inbox.ID, token, now)
		if err != nil || !ok || len(events) != 1 {
			t.Fatalf("claim = ok %v events %d err %v", ok, len(events), err)
		}
		// #727：认领本身不扣次数；组真正开始运行（StartEventsAttempt）才 attempts+1、接着崩溃，下一轮认领时才按次数判 failed。
		if err := startGroupAttempt(ctx, shop.pool, shop.res.TenantID, shop.res.StoreID, inbox.ID, token, events); err != nil {
			t.Fatalf("start attempt: %v", err)
		}
		dbtest.ExecTenant(t, shop.pool, shop.res.TenantID, "UPDATE ai_inboxes SET lease_until=$1 WHERE id=$2", now.Add(-time.Minute), inbox.ID)
	}
	_, events, ok, err := claimInbox(ctx, shop.pool, shop.res.TenantID, shop.res.StoreID, inbox.ID, uuid.New(), now)
	if err != nil || !ok || len(events) != 0 {
		t.Fatalf("fourth claim = ok %v events %d err %v", ok, len(events), err)
	}
	var listed []dbgen.AiInboxEvent
	err = db.InTenant(ctx, shop.pool, shop.res.TenantID, func(q *dbgen.Queries) error {
		var err error
		listed, err = q.ListInboxEvents(ctx, inbox.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Status != "failed" || listed[0].Attempts != 3 || listed[0].LastError == nil || *listed[0].LastError != "多次运行中断" {
		t.Fatalf("event = %+v", listed)
	}
	calls := 0
	RunOnce(ctx, shop.pool, func() time.Time { return now }, func(context.Context, RunInput) (RunResult, error) {
		calls++
		return RunResult{}, nil
	}, slog.New(slog.DiscardHandler))
	if calls != 0 {
		t.Fatalf("RunFunc called %d times after attempts exhausted", calls)
	}
}

func TestMarkReadWithdrawRace(t *testing.T) {
	shop := openInternalShop(t)
	ctx := context.Background()
	now := internalTime("2026-11-27", 10, 0)
	parent := uuid.New()
	dbtest.ExecTenant(t, shop.pool, shop.res.TenantID, `
		INSERT INTO ai_outbox (id,tenant_id,store_id,recipient_id,tier,subject_kind,subject_id,body,status,queued_at,sent_at)
		VALUES ($1,$2,$3,$4,'now','coupon_redemption',$5,'提醒','sent',$6,$6)`,
		parent, shop.res.TenantID, shop.res.StoreID, shop.res.OwnerID, uuid.New(), now)
	tx := dbtest.AppTx(t, shop.pool, shop.res.TenantID)
	dbtest.Exec(t, tx, "UPDATE ai_outbox SET status='withdrawn', withdrawn_at=$1 WHERE id=$2", now, parent)
	done := make(chan error, 1)
	go func() {
		done <- db.InTenant(ctx, shop.pool, shop.res.TenantID, func(q *dbgen.Queries) error {
			_, err := markMyReminderRead(ctx, ops.Env{
				Now: now, Caller: ops.Caller{TenantID: shop.res.TenantID, StoreID: shop.res.StoreID, StaffID: shop.res.OwnerID}, Q: q,
			}, &MarkMyReminderReadInput{ID: parent})
			return err
		})
	}()
	dbtest.WaitForLockWait(t, shop.pool)
	dbtest.Commit(t, tx)
	if err := <-done; !errors.Is(err, ops.ErrNotFound) {
		t.Fatalf("mark read during withdraw = %v", err)
	}
}

func TestAlignDigestTimersWritesOnlyOnChange(t *testing.T) {
	shop := openInternalShop(t)
	ctx := context.Background()
	now := internalTime("2026-11-27", 8, 0)
	var first, second int64
	err := db.InTenant(ctx, shop.pool, shop.res.TenantID, func(q *dbgen.Queries) error {
		var err error
		first, err = alignDigestTimers(ctx, q, shop.res.StoreID, now)
		if err != nil {
			return err
		}
		second, err = alignDigestTimers(ctx, q, shop.res.StoreID, now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if first != 2 || second != 0 {
		t.Fatalf("align writes = %d then %d, want 2 then 0", first, second)
	}
}

// emitRequest 往收件箱写一条没有对象的 request 事件。
func (s *internalShop) emitRequest(t *testing.T, inbox dbgen.AiInbox, now time.Time, key string) {
	t.Helper()
	err := db.InTenant(context.Background(), s.pool, s.res.TenantID, func(q *dbgen.Queries) error {
		_, err := Emit(context.Background(), q, now, EmitInput{
			TenantID: s.res.TenantID, StoreID: s.res.StoreID, InboxID: inbox.ID, Kind: EventRequest, SourceKey: key, Payload: []byte(`{}`),
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (s *internalShop) inboxes(t *testing.T) []dbgen.AiInbox {
	t.Helper()
	var out []dbgen.AiInbox
	err := db.InTenant(context.Background(), s.pool, s.res.TenantID, func(q *dbgen.Queries) error {
		for _, staffID := range []*uuid.UUID{nil, &s.res.OwnerID} {
			inbox, err := EnsureInbox(context.Background(), q, s.res.StoreID, staffID)
			if err != nil {
				return err
			}
			out = append(out, inbox)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// 收件箱出错或没取到事件时不叫醒 worker，只有真的处理完事件才叫醒；持续出错时不会空转。
func TestInboxWakesOnlyAfterProcessingEvents(t *testing.T) {
	for _, processed := range []bool{false, true} {
		select {
		case <-wake:
		default:
		}
		tracker := newInboxTracker(true)
		id := uuid.New()
		if !tracker.begin(id) {
			t.Fatal("begin refused a free inbox")
		}
		tracker.end(id, processed)
		if woke := len(wake) == 1; woke != processed {
			t.Fatalf("processed=%v: woke=%v", processed, woke)
		}
	}
}

func TestProcessInboxSafelyReportsWhetherEventsWereProcessed(t *testing.T) {
	shop := openInternalShop(t)
	ctx := context.Background()
	now := internalTime("2026-11-27", 10, 0)
	clock := func() time.Time { return now }
	logger := slog.New(slog.DiscardHandler)
	inbox := shop.inboxes(t)[0]
	ran := func(context.Context, RunInput) (RunResult, error) { return RunResult{}, nil }

	if processInboxSafely(ctx, shop.pool, shop.res.TenantID, shop.res.StoreID, inbox, clock, ran, logger) {
		t.Fatal("an empty inbox must not count as processed")
	}
	shop.emitRequest(t, inbox, now, "wake-1")
	if !processInboxSafely(ctx, shop.pool, shop.res.TenantID, shop.res.StoreID, inbox, clock, ran, logger) {
		t.Fatal("a processed event must count")
	}
	shop.emitRequest(t, inbox, now, "wake-2")
	failing := func(context.Context, RunInput) (RunResult, error) { return RunResult{}, errors.New("boom") }
	if !processInboxSafely(ctx, shop.pool, shop.res.TenantID, shop.res.StoreID, inbox, clock, failing, logger) {
		t.Fatal("a failed run that was recorded still handled the event")
	}
	// 数据库不可用时 processInbox 出错：不算处理过，不会触发立即重跑。
	shop.emitRequest(t, inbox, now, "wake-3")
	shop.pool.Close()
	if processInboxSafely(ctx, shop.pool, shop.res.TenantID, shop.res.StoreID, inbox, clock, ran, logger) {
		t.Fatal("an erroring inbox must not count as processed")
	}
}

// 后台模式的收件箱数受 inboxParallelism 限制：名额满了的收件箱本轮跳过，下一轮再取。
func TestBackgroundRoundSkipsInboxesWhenSlotsAreFull(t *testing.T) {
	shop := openInternalShop(t)
	ctx := context.Background()
	now := internalTime("2026-11-27", 10, 0)
	clock := func() time.Time { return now }
	logger := slog.New(slog.DiscardHandler)
	inboxes := shop.inboxes(t)
	for i, inbox := range inboxes {
		shop.emitRequest(t, inbox, now, "cap-"+string(rune('a'+i)))
	}
	var mu sync.Mutex
	var ran []uuid.UUID
	run := func(_ context.Context, in RunInput) (RunResult, error) {
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, in.Inbox.ID)
		return RunResult{}, nil
	}
	tracker := newInboxTracker(true)
	pending := make([]pendingInbox, len(inboxes))
	for i, inbox := range inboxes {
		pending[i] = pendingInbox{inbox: inbox, lane: laneBackground}
	}
	for range inboxParallelism - 1 {
		if !tracker.acquire(laneBackground) {
			t.Fatal("slots exhausted early")
		}
	}
	processInboxes(ctx, shop.pool, shop.res.TenantID, shop.res.StoreID, pending, clock, run, logger, tracker)
	tracker.wg.Wait()
	if len(ran) != 1 || ran[0] != inboxes[0].ID {
		t.Fatalf("first round ran %v, want only the first inbox", ran)
	}
	// 占着名额的运行结束了，下一轮才轮到被跳过的收件箱。
	for range inboxParallelism - 1 {
		tracker.release(laneBackground)
	}
	processInboxes(ctx, shop.pool, shop.res.TenantID, shop.res.StoreID, pending, clock, run, logger, tracker)
	tracker.wg.Wait()
	if len(ran) != 2 || ran[1] != inboxes[1].ID {
		t.Fatalf("second round ran %v, want the skipped inbox next", ran)
	}
}
