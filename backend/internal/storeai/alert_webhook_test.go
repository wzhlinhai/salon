package storeai_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

// #716：前两个纯输入测试（HMAC/零隐私/熔断）已搬到 internal/storeobs/alert_webhook_test.go；这里保留经 Runner 连库的告警集成测试。
func TestAlertSlotfillHitRateAndDirectUndoTriggerAndDeliverWebhook(t *testing.T) {
	const secret = "alert-integration-secret"
	var mu sync.Mutex
	var received []storeobs.AlertWebhookPayload
	var badSig bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get(storeobs.AlertWebhookSignatureHeader) != storeobs.SignAlertWebhook(secret, body) {
			mu.Lock()
			badSig = true
			mu.Unlock()
		}
		var p storeobs.AlertWebhookPayload
		if json.Unmarshal(body, &p) == nil {
			mu.Lock()
			received = append(received, p)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	wh, err := storeobs.NewAlertWebhook(srv.URL, secret, discardLogger())
	if err != nil {
		t.Fatal(err)
	}

	env := newAlertEnv(t)
	if env.runner.Observer == nil {
		env.runner.Observer = &storeobs.Observer{}
	}
	env.runner.Observer.AlertWebhook = wh

	// 1. 写入 10 次填槽调用：4 次一次命中（2 direct + 2 draft），6 次 choice -> 40% < 50% -> 触发 slotfill_hit_rate。
	for i := range 10 {
		outcome := ai.ToolOutcomeChoice
		if i < 2 {
			outcome = ai.ToolOutcomeDirect
		} else if i < 4 {
			outcome = ai.ToolOutcomeDraft
		}
		env.exec(t, `INSERT INTO ai_tool_calls (tenant_id, store_id, called_at, run_kind, tool_name, channel, ok, error_kind, latency_ms, outcome)
			VALUES ($1,$2,$3,'chat','fill_order','ai_chat',true,'none',25,$4)`,
			env.shop.Res.TenantID, env.shop.Res.StoreID, at(alertDay1, 10, 30), outcome)
	}

	// 2. 写入 5 次低风险直接执行：其中 2 次已撤回 -> 40% >= 30% -> 触发 direct_action_undo。
	for i := range 5 {
		var undoneAt any
		var undoneBy any
		if i < 2 {
			undoneAt = at(alertDay1, 10, 45)
			undoneBy = env.owner
		}
		env.exec(t, `INSERT INTO ai_direct_actions
			(tenant_id, store_id, staff_id, operation, input, output, inverse_operation, inverse_params, summary, verdict, business_day, executed_at, undone_at, undone_by)
			VALUES ($1,$2,$3,'create_appointment','{}','{}','cancel_appointment','{}','预约摘要','{}',$4,$5,$6,$7)`,
			env.shop.Res.TenantID, env.shop.Res.StoreID, env.owner, alertDay1, at(alertDay1, 10, 35), undoneAt, undoneBy)
	}

	// 11:00 触发检查：两项告警均打开并推送 alert.opened。
	env.tick(t, alertDay1, 11)
	states := env.states(t, env.shop.Res.StoreID)
	if !states["slotfill_hit_rate"] || !states["direct_action_undo"] {
		t.Fatalf("states after breach = %v, want slotfill_hit_rate and direct_action_undo active", states)
	}
	env.requireAlerts(t, 2)

	// 追加 10 次一次命中填槽（总 20 次中 14 次命中 = 70% >= 50%）和 5 次未撤回直接执行（总 10 次中 2 次撤回 = 20% < 30%），12:00 恢复并推送 alert.resolved。
	for range 10 {
		env.exec(t, `INSERT INTO ai_tool_calls (tenant_id, store_id, called_at, run_kind, tool_name, channel, ok, error_kind, latency_ms, outcome)
			VALUES ($1,$2,$3,'chat','fill_order','ai_chat',true,'none',25,'draft')`,
			env.shop.Res.TenantID, env.shop.Res.StoreID, at(alertDay1, 11, 30))
	}
	for range 5 {
		env.exec(t, `INSERT INTO ai_direct_actions
			(tenant_id, store_id, staff_id, operation, input, output, inverse_operation, inverse_params, summary, verdict, business_day, executed_at)
			VALUES ($1,$2,$3,'create_appointment','{}','{}','cancel_appointment','{}','预约摘要','{}',$4,$5)`,
			env.shop.Res.TenantID, env.shop.Res.StoreID, env.owner, alertDay1, at(alertDay1, 11, 35))
	}

	env.tick(t, alertDay1, 12)
	states = env.states(t, env.shop.Res.StoreID)
	if states["slotfill_hit_rate"] || states["direct_action_undo"] {
		t.Fatalf("states after recovery = %v, want both inactive", states)
	}

	mu.Lock()
	got := append([]storeobs.AlertWebhookPayload(nil), received...)
	sigErr := badSig
	mu.Unlock()
	if sigErr {
		t.Fatal("at least one webhook delivery had invalid HMAC signature")
	}

	seen := map[string]bool{}
	for _, p := range got {
		seen[p.Event+":"+p.Metric] = true
	}
	for _, want := range []string{
		"alert.opened:slotfill_hit_rate",
		"alert.opened:direct_action_undo",
		"alert.resolved:slotfill_hit_rate",
		"alert.resolved:direct_action_undo",
	} {
		if !seen[want] {
			t.Fatalf("missing webhook transition %q; got %+v", want, got)
		}
	}
}
