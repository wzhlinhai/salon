package drafts_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// idempotentShop 是两名都能确认草稿的员工；hook 数出草稿被确认或拒绝后送回 AI 的次数。
type idempotentShop struct {
	*optest.Shop
	first, second string
	resolved      atomic.Int32
}

func newIdempotentShop(t *testing.T) *idempotentShop {
	t.Helper()
	s := &idempotentShop{Shop: optest.OpenShop(t)}
	_, s.first = s.Hire("赵店长", "002", "idem-first", s.Role("老板"))
	_, s.second = s.Hire("钱经理", "003", "idem-second", s.Role("老板"))
	s.Registry.SetDraftResolved(func(_ context.Context, _ ops.Env, _ uuid.UUID, _, _ string) error {
		s.resolved.Add(1)
		return nil
	})
	return s
}

func eventKinds(t *testing.T, s *optest.Shop, token string, d map[string]any) map[string]int {
	t.Helper()
	kinds := map[string]int{}
	for _, e := range call(t, s, token, "get_draft", id(d)).Body["events"].([]any) {
		kinds[e.(map[string]any)["kind"].(string)]++
	}
	return kinds
}

func auditCount(t *testing.T, s *optest.Shop, token string, d map[string]any) int {
	t.Helper()
	return len(call(t, s, token, "get_draft", id(d)).Body["audit_log_ids"].([]any))
}

func TestDraftConfirmReplayRunsOnce(t *testing.T) {
	s := newIdempotentShop(t)
	customers := dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "")
	d := create(t, s.Shop, s.first)
	first := call(t, s.Shop, s.first, "confirm_draft", confirmArgs(d)).Body
	again := call(t, s.Shop, s.first, "confirm_draft", confirmArgs(d)).Body
	if first["status"] != "confirmed" || again["status"] != "confirmed" || again["decided_by"] != first["decided_by"] || again["decided_at"] != first["decided_at"] || again["version"] != first["version"] {
		t.Fatal(first, again)
	}
	if got := dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", ""); got != customers+1 {
		t.Fatalf("customers = %d, want %d", got, customers+1)
	}
	if kinds := eventKinds(t, s.Shop, s.first, d); kinds["confirmed"] != 1 || kinds["created"] != 1 || len(kinds) != 2 {
		t.Fatal(kinds)
	}
	if n := auditCount(t, s.Shop, s.first, d); n != 1 {
		t.Fatalf("audit rows = %d, want 1", n)
	}
	if n := s.resolved.Load(); n != 1 {
		t.Fatalf("resolved notices = %d, want 1", n)
	}
}

func TestDraftConfirmReplayAfterModification(t *testing.T) {
	s := newIdempotentShop(t)
	customers := dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "")
	d := create(t, s.Shop, s.first)
	updated := call(t, s.Shop, s.first, "update_draft_params", map[string]any{"id": d["id"], "params": map[string]any{"name": "改后"}, "summary": "改后摘要"}).Body
	call(t, s.Shop, s.first, "confirm_draft", confirmArgs(updated))
	again := call(t, s.Shop, s.first, "confirm_draft", confirmArgs(updated)).Body
	if again["status"] != "confirmed_modified" || dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "") != customers+1 || s.resolved.Load() != 1 {
		t.Fatal(again, s.resolved.Load())
	}
	// 同一人拿着修改前的旧版本重来，不是同一个回复：照旧报错。
	rejected(t, s.HTTPWithToken(t, s.first, "confirm_draft", confirmArgs(d)), 409, "这张草稿已由赵店长确认")
}

func TestDraftConfirmConcurrentReplay(t *testing.T) {
	s := newIdempotentShop(t)
	customers := dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "")
	d := create(t, s.Shop, s.first)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if _, err := tx.Exec(context.Background(), "SELECT id FROM ai_drafts WHERE id=$1 FOR NO KEY UPDATE", d["id"]); err != nil {
		t.Fatal(err)
	}
	done := make(chan optest.Result, 2)
	for range 2 {
		go func() { done <- s.HTTPWithToken(t, s.first, "confirm_draft", confirmArgs(d)) }()
	}
	optest.AssertWaiting(t, s.Pool, done, 2)
	dbtest.Rollback(t, tx)
	for range 2 {
		select {
		case r := <-done:
			if r.Status != 200 || r.Body["status"] != "confirmed" {
				t.Fatal(r.Status, r.Body, r.Err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("确认请求未返回")
		}
	}
	if dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "") != customers+1 || s.resolved.Load() != 1 || eventKinds(t, s.Shop, s.first, d)["confirmed"] != 1 {
		t.Fatal("并发的重复确认执行了不止一次")
	}
}

func TestDraftConfirmByAnotherStaffAfterConfirmRejected(t *testing.T) {
	s := newIdempotentShop(t)
	d := create(t, s.Shop, s.first)
	call(t, s.Shop, s.first, "confirm_draft", confirmArgs(d))
	rejected(t, s.HTTPWithToken(t, s.second, "confirm_draft", confirmArgs(d)), 409, "这张草稿已由赵店长确认")
	rejected(t, s.HTTPWithToken(t, s.second, "reject_draft", map[string]any{"id": d["id"], "reason": "晚了"}), 409, "这张草稿已由赵店长确认")
	if s.resolved.Load() != 1 || eventKinds(t, s.Shop, s.first, d)["confirmed"] != 1 {
		t.Fatal(s.resolved.Load())
	}
}

func TestDraftConfirmStaleVersionRejected(t *testing.T) {
	s := newIdempotentShop(t)
	d := create(t, s.Shop, s.first)
	call(t, s.Shop, s.first, "update_draft_params", map[string]any{"id": d["id"], "params": map[string]any{"name": "改后"}, "summary": "改后摘要"})
	rejected(t, s.HTTPWithToken(t, s.first, "confirm_draft", confirmArgs(d)), 409, "草稿已被修改，请重新查看后确认")
}

func TestDraftConfirmExpiredRejected(t *testing.T) {
	s := newIdempotentShop(t)
	d := create(t, s.Shop, s.first)
	s.SetNow(s.Now().Add(48 * time.Hour))
	rejected(t, s.HTTPWithToken(t, s.first, "confirm_draft", confirmArgs(d)), 409, "草稿已过期，请重新起草")
	rejected(t, s.HTTPWithToken(t, s.first, "reject_draft", map[string]any{"id": d["id"], "reason": "晚了"}), 409, "草稿已过期，请重新起草")
}

func TestDraftRejectReplayKeepsFirstReason(t *testing.T) {
	s := newIdempotentShop(t)
	d := create(t, s.Shop, s.first)
	call(t, s.Shop, s.first, "reject_draft", map[string]any{"id": d["id"], "reason": "第一次的原因"})
	again := call(t, s.Shop, s.first, "reject_draft", map[string]any{"id": d["id"], "reason": "换个说法"}).Body
	if again["status"] != "rejected" || again["reject_reason"] != "第一次的原因" {
		t.Fatal(again)
	}
	if kinds := eventKinds(t, s.Shop, s.first, d); kinds["rejected"] != 1 || s.resolved.Load() != 1 {
		t.Fatal(kinds, s.resolved.Load())
	}
	rejected(t, s.HTTPWithToken(t, s.second, "reject_draft", map[string]any{"id": d["id"], "reason": "我也拒绝"}), 409, "这张草稿已由赵店长拒绝")
	rejected(t, s.HTTPWithToken(t, s.second, "confirm_draft", confirmArgs(d)), 409, "这张草稿已由赵店长拒绝")
}

func TestDraftSameStaffCannotFlipDecision(t *testing.T) {
	s := newIdempotentShop(t)
	confirmed := create(t, s.Shop, s.first)
	call(t, s.Shop, s.first, "confirm_draft", confirmArgs(confirmed))
	rejected(t, s.HTTPWithToken(t, s.first, "reject_draft", map[string]any{"id": confirmed["id"], "reason": "反悔"}), 409, "这张草稿已由赵店长确认")
	refused := create(t, s.Shop, s.first)
	call(t, s.Shop, s.first, "reject_draft", map[string]any{"id": refused["id"], "reason": "不要了"})
	rejected(t, s.HTTPWithToken(t, s.first, "confirm_draft", confirmArgs(refused)), 409, "这张草稿已由赵店长拒绝")
}

func TestComposeConfirmReplayRunsEachStepOnce(t *testing.T) {
	s := newComposeShop(t)
	var resolved atomic.Int32
	s.Registry.SetDraftResolved(func(_ context.Context, _ ops.Env, _ uuid.UUID, _, _ string) error {
		resolved.Add(1)
		return nil
	})
	orders, customers := dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", ""), dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "")
	d := s.draft(t, s.Owner, s.open(), customerStep("丙"))
	first := call(t, s.Shop, s.Owner, "confirm_draft", confirmArgs(d)).Body
	again := call(t, s.Shop, s.Owner, "confirm_draft", confirmArgs(d)).Body
	if again["status"] != "confirmed" || again["decided_at"] != first["decided_at"] || len(stepsOf(t, again)) != 2 || stepsOf(t, again)[0]["result"] == nil {
		t.Fatal(first, again)
	}
	if dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", "") != orders+1 || dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "") != customers+1 || resolved.Load() != 1 {
		t.Fatal("草稿组的步骤重复执行", resolved.Load())
	}
	if kinds := eventKinds(t, s.Shop, s.Owner, d); kinds["confirmed"] != 1 {
		t.Fatal(kinds)
	}
	if n := auditCount(t, s.Shop, s.Owner, d); n < 1 || n != len(call(t, s.Shop, s.Owner, "get_draft", id(d)).Body["audit_log_ids"].([]any)) {
		t.Fatal(n)
	}
	_, other := s.Hire("钱经理", "007", "compose-idem", s.Role("老板"))
	rejected(t, s.HTTPWithToken(t, other, "confirm_draft", confirmArgs(d)), 409, "这张草稿已由")
}
