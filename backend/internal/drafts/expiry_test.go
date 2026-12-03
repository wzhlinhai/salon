package drafts_test

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func scan(s *optest.Shop) {
	drafts.ExpireOnce(context.Background(), s.Pool, s.Registry, s.Now(), slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// countResolved 把结果出口换成计数器，返回按「草稿编号:结果」累计的次数。
func countResolved(s *optest.Shop) func() map[string]int {
	var mu sync.Mutex
	counts := map[string]int{}
	s.Registry.SetDraftResolved(func(_ context.Context, _ ops.Env, id uuid.UUID, outcome, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		counts[id.String()+":"+outcome]++
		return nil
	})
	return func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]int{}
		for key, n := range counts {
			out[key] = n
		}
		return out
	}
}

func dueShop(t *testing.T) (*optest.Shop, map[string]any) {
	t.Helper()
	s := optest.OpenShop(t)
	s.SetNow(time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC))
	d := create(t, s, s.Owner)
	deadline, err := time.Parse(time.RFC3339, d["expires_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	s.Advance(deadline.Sub(s.Now()))
	return s, d
}

func draftState(t *testing.T, s *optest.Shop, draftID string) (status string, decided bool, expiredEvents int, actor uuid.UUID) {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(context.Background(), `SELECT status, decided_at IS NOT NULL FROM ai_drafts WHERE id = $1`, draftID).Scan(&status, &decided); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(context.Background(), `SELECT count(*) FROM ai_draft_events WHERE draft_id = $1 AND kind = 'expired'`, draftID).Scan(&expiredEvents); err != nil {
		t.Fatal(err)
	}
	if expiredEvents > 0 {
		if err := tx.QueryRow(context.Background(), `SELECT actor_id FROM ai_draft_events WHERE draft_id = $1 AND kind = 'expired'`, draftID).Scan(&actor); err != nil {
			t.Fatal(err)
		}
	}
	return status, decided, expiredEvents, actor
}

func TestDraftExpiryScanMarksDueDraftOnce(t *testing.T) {
	s, d := dueShop(t)
	draftID := d["id"].(string)
	// 到期但没人碰过：读不会落库，所以还是 pending。
	if status, _, events, _ := draftState(t, s, draftID); status != "pending" || events != 0 {
		t.Fatalf("before the scan: %s, %d expired events", status, events)
	}
	scan(s)
	status, decided, events, actor := draftState(t, s, draftID)
	if status != "expired" || !decided || events != 1 || actor != s.Res.OwnerID {
		t.Fatalf("after the scan: %s decided=%v events=%d actor=%s, want expired, decided, one event by the drafter", status, decided, events, actor)
	}
	before := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "ai_drafts", "ai_draft_events")
	scan(s)
	if after := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "ai_drafts", "ai_draft_events"); after != before {
		t.Fatal("a second scan wrote again")
	}
}

func TestDraftExpiryScanLeavesDraftsNotYetDue(t *testing.T) {
	s, due := dueShop(t)
	fresh := create(t, s, s.Owner)
	deadline, err := time.Parse(time.RFC3339, fresh["expires_at"].(string))
	if err != nil || !deadline.After(s.Now()) {
		t.Fatalf("fresh draft is already due: %v %v", fresh["expires_at"], err)
	}
	scan(s)
	if status, _, _, _ := draftState(t, s, fresh["id"].(string)); status != "pending" {
		t.Fatalf("fresh draft status = %s", status)
	}
	if status, _, _, _ := draftState(t, s, due["id"].(string)); status != "expired" {
		t.Fatalf("due draft status = %s", status)
	}
}

func TestDraftExpiryNotifiesOncePerPath(t *testing.T) {
	for _, first := range []string{"scan first", "lazy first"} {
		t.Run(first, func(t *testing.T) {
			s, d := dueShop(t)
			counts := countResolved(s)
			key := d["id"].(string) + ":expired"
			lazy := func() { rejected(t, s.HTTPWithToken(t, s.Owner, "confirm_draft", confirmArgs(d)), 409, "已过期") }
			if first == "scan first" {
				scan(s)
				lazy()
			} else {
				lazy()
				scan(s)
			}
			scan(s)
			if got := counts(); got[key] != 1 || len(got) != 1 {
				t.Fatalf("notifications = %v, want %s exactly once", got, key)
			}
		})
	}
}

func TestDraftExpiryScanFailureRollsBackAndRetries(t *testing.T) {
	s, d := dueShop(t)
	counts := countResolved(s)
	if _, err := s.Pool.Exec(t.Context(), "ALTER TABLE ai_draft_events ADD CONSTRAINT expiry_scan_stop CHECK (kind <> 'expired')"); err != nil {
		t.Fatal(err)
	}
	scan(s)
	if status, _, events, _ := draftState(t, s, d["id"].(string)); status != "pending" || events != 0 || len(counts()) != 0 {
		t.Fatalf("a failed scan left %s with %d events, notified %v", status, events, counts())
	}
	if _, err := s.Pool.Exec(t.Context(), "ALTER TABLE ai_draft_events DROP CONSTRAINT expiry_scan_stop"); err != nil {
		t.Fatal(err)
	}
	scan(s)
	if status, _, events, _ := draftState(t, s, d["id"].(string)); status != "expired" || events != 1 || counts()[d["id"].(string)+":expired"] != 1 {
		t.Fatalf("retry left %s with %d events, notified %v", status, events, counts())
	}
}

func TestDraftExpiryRunStopsOnContext(t *testing.T) {
	s := optest.OpenShop(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan struct{})
	go func() {
		drafts.RunExpiry(ctx, s.Pool, s.Registry, time.Now, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunExpiry did not return after context cancellation")
	}
}
