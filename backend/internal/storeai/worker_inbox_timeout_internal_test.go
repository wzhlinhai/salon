package storeai

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// #727 复现：一个收件箱认领两个不同对象的组；第一组运行到总期限（InboxTimeout）后，第二组还没开始就被丢了租约。
// 修复后：没开始的组回到 pending 且不消耗尝试次数；修复前该组 attempts 已被认领时 +1，甚至反复超时会被标 failed。
func TestInboxTimeoutDoesNotChargeUnstartedGroups(t *testing.T) {
	shop := openInternalShop(t)
	ctx := context.Background()
	now := internalTime("2026-11-27", 10, 0)
	var inbox dbgen.AiInbox
	emit := func(key string, id uuid.UUID) {
		if err := db.InTenant(ctx, shop.pool, shop.res.TenantID, func(q *dbgen.Queries) error {
			var err error
			inbox, err = EnsureInbox(ctx, q, shop.res.StoreID, nil)
			if err != nil {
				return err
			}
			_, err = Emit(ctx, q, now, EmitInput{TenantID: shop.res.TenantID, StoreID: shop.res.StoreID, InboxID: inbox.ID, Kind: EventCouponRedeemed, SourceKey: key, Subject: Subject{Kind: SubjectCouponRedemption, ID: id}, Payload: []byte(`{}`)})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	emit("727-a", uuid.New())
	emit("727-b", uuid.New())
	old := InboxTimeout
	InboxTimeout = 300 * time.Millisecond
	defer func() { InboxTimeout = old }()
	calls := 0
	handled := processInboxSafely(ctx, shop.pool, shop.res.TenantID, shop.res.StoreID, inbox, func() time.Time { return now }, func(runCtx context.Context, in RunInput) (RunResult, error) {
		calls++
		if calls == 1 {
			<-runCtx.Done()
			return RunResult{}, runCtx.Err()
		}
		return RunResult{Messages: []byte(`[]`)}, nil
	}, slog.New(slog.DiscardHandler))
	_ = handled
	var events []dbgen.AiInboxEvent
	if err := db.InTenant(ctx, shop.pool, shop.res.TenantID, func(q *dbgen.Queries) error {
		var err error
		events, err = q.ListInboxEvents(ctx, inbox.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d", len(events))
	}
	// 第一组开始过（attempts=1，regardless 状态；异常退出时可能仍是 running，下一轮认领会重置）；
	// 第二组按 created_at/id 排在后面、从未开始：修复前认领时 attempts 已 +1，反复超时会被标 failed；修复后必须是 pending、attempts=0。
	var never dbgen.AiInboxEvent
	if events[0].SourceKey == "727-a" {
		never = events[1]
	} else {
		never = events[0]
	}
	if never.Attempts != 0 || never.Status != "pending" {
		t.Fatalf("unstarted event charged/failed: source=%s status=%s attempts=%d (want pending attempts=0)", never.SourceKey, never.Status, never.Attempts)
	}
	// 再连续超时两轮（同一收件箱）：第一组最终用完 3 次、第二组仍 pending attempts=0；第四轮第二组才首次真正开始。
	for round := 2; round <= 4; round++ {
		handled = processInboxSafely(ctx, shop.pool, shop.res.TenantID, shop.res.StoreID, inbox, func() time.Time { return now }, func(runCtx context.Context, in RunInput) (RunResult, error) {
			calls++
			if calls <= 3 {
				<-runCtx.Done()
				return RunResult{}, runCtx.Err()
			}
			return RunResult{Messages: []byte(`[]`)}, nil
		}, slog.New(slog.DiscardHandler))
		_ = handled
		if err := db.InTenant(ctx, shop.pool, shop.res.TenantID, func(q *dbgen.Queries) error {
			var err error
			events, err = q.ListInboxEvents(ctx, inbox.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if round < 4 && (never.Attempts != 0 || never.Status != "pending") {
			// 说明：上一轮超时后 a 可能仍 running（超时轮里失败写回没成功），本轮认领时 ResetRunningEvents 会把它置 pending；
			// 排序靠前的是 a，靠后的是从未开始的 b（SourceKey 727-b）。
			for _, e := range events {
				if e.SourceKey == "727-a" {
					continue
				}
				if e.Attempts != 0 || e.Status != "pending" {
					t.Fatalf("round %d: unstarted event charged/failed: source=%s status=%s attempts=%d", round, e.SourceKey, e.Status, e.Attempts)
				}
			}
		}
	}
	// 第四轮以后第二组才开始过：它的 attempts 才变为 1（a 已 failed）。
	for _, e := range events {
		if e.SourceKey == "727-b" && e.Attempts != 1 {
			t.Fatalf("after a exhausted, b first started attempts=%d want 1 (event=%+v)", e.Attempts, e)
		}
	}
}
