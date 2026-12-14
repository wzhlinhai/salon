package storeai_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func TestAlertWebhookHMACSignatureAndZeroPII(t *testing.T) {
	const secret = "webhook-hmac-secret-test-123"
	var mu sync.Mutex
	var gotSig string
	var gotBody []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotSig = r.Header.Get(storeai.AlertWebhookSignatureHeader)
		gotBody = body
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	wh, err := storeai.NewAlertWebhook(srv.URL+"?token=secret-query", secret, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wh.RedactedURL(), "secret-query") {
		t.Fatalf("RedactedURL leaked query string: %q", wh.RedactedURL())
	}

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	tenantID, storeID := uuid.New(), uuid.New()
	// 故意传入带手机号的畸形指标名，验证零隐私清洗防线。
	if err := wh.Send(context.Background(), now, storeai.AlertWebhookPayload{
		Event:     "alert.opened",
		TenantID:  tenantID,
		StoreID:   storeID,
		Metric:    "tool_errors:13812345678",
		Episode:   1,
		Active:    true,
		Timestamp: now,
	}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	sig, body := gotSig, gotBody
	mu.Unlock()

	wantSig := storeai.SignAlertWebhook(secret, body)
	if sig == "" || sig != wantSig {
		t.Fatalf("X-Salon-Signature = %q, want %q", sig, wantSig)
	}
	if strings.Contains(string(body), "13812345678") {
		t.Fatalf("webhook payload leaked phone digits: %s", body)
	}
	var decoded storeai.AlertWebhookPayload
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Metric != "unknown" || decoded.Event != "alert.opened" || decoded.TenantID != tenantID || decoded.StoreID != storeID {
		t.Fatalf("decoded payload = %+v", decoded)
	}
}

func TestAlertWebhookCircuitBreakerTripsAfterThreeFailures(t *testing.T) {
	var hits atomic.Int32
	var shouldFail atomic.Bool
	shouldFail.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		if shouldFail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	wh, err := storeai.NewAlertWebhook(srv.URL, "", discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	payload := storeai.AlertWebhookPayload{
		Event: "alert.opened", TenantID: uuid.New(), StoreID: uuid.New(), Metric: "failed_events", Episode: 1, Active: true, Timestamp: now,
	}

	// 连续 3 次失败触发熔断。
	for i := range 3 {
		if err := wh.Send(context.Background(), now, payload); err == nil {
			t.Fatalf("attempt %d: expected error", i+1)
		}
	}
	if hits.Load() != 3 {
		t.Fatalf("hits = %d, want 3", hits.Load())
	}

	// 冷却期内第 4 次直接短路，不发 HTTP 请求。
	if err := wh.Send(context.Background(), now.Add(time.Minute), payload); !errors.Is(err, storeai.ErrAlertWebhookCircuitOpen) {
		t.Fatalf("during cooldown err = %v, want ErrAlertWebhookCircuitOpen", err)
	}
	if hits.Load() != 3 {
		t.Fatalf("hits during open circuit = %d, want 3", hits.Load())
	}

	// 冷却期过后（+6 分钟）允许恢复探测并重置熔断器。
	shouldFail.Store(false)
	if err := wh.Send(context.Background(), now.Add(6*time.Minute), payload); err != nil {
		t.Fatalf("after cooldown recovery failed: %v", err)
	}
	if hits.Load() != 4 {
		t.Fatalf("hits after recovery = %d, want 4", hits.Load())
	}
}

func TestAlertSlotfillHitRateAndDirectUndoTriggerAndDeliverWebhook(t *testing.T) {
	const secret = "alert-integration-secret"
	var mu sync.Mutex
	var received []storeai.AlertWebhookPayload
	var badSig bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get(storeai.AlertWebhookSignatureHeader) != storeai.SignAlertWebhook(secret, body) {
			mu.Lock()
			badSig = true
			mu.Unlock()
		}
		var p storeai.AlertWebhookPayload
		if json.Unmarshal(body, &p) == nil {
			mu.Lock()
			received = append(received, p)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	wh, err := storeai.NewAlertWebhook(srv.URL, secret, discardLogger())
	if err != nil {
		t.Fatal(err)
	}

	env := newAlertEnv(t)
	env.runner.AlertWebhook = wh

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
	got := append([]storeai.AlertWebhookPayload(nil), received...)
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
