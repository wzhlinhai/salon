package metrics_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/metrics"
)

func TestPrometheusExpositionFormatAndAllMetrics(t *testing.T) {
	reg := metrics.New()
	reg.SetPoolStatsFunc(func() metrics.PoolStats {
		return metrics.PoolStats{AcquiredConns: 3, IdleConns: 5, TotalConns: 8, MaxConns: 20}
	})
	reg.ObserveHTTP("POST", "/api/ops/get_ai_health_metrics", 200, 125*time.Millisecond)
	reg.ObserveHTTP("GET", "/api/ai/conversations/550e8400-e29b-41d4-a716-446655440000/stream", 200, 50*time.Millisecond)
	reg.ObserveHTTP("GET", "/secret/13800138000", 404, 5*time.Millisecond)
	reg.IncSSEStream("inbox")
	reg.IncSSEStream("chat")
	reg.DecSSEStream("chat")
	reg.IncSSEEviction("chat")
	reg.IncSSEEviction("13800138000")
	reg.IncSSESlowDrop("inbox")
	reg.IncSSESlowDrop("inbox")
	reg.SetStoreAIInboxQueueDepth(4)
	reg.IncStoreAILeaseLoss()
	reg.IncStoreAILeaseLoss()
	reg.ObserveToolCall("fill_order", "ai_chat", true, "none")
	reg.ObserveToolCall("fill_order", "ai_chat", false, "rule")
	reg.ObserveToolCall("13800138000", "ai_chat", false, "validation")
	reg.SetAICircuitState("primary", 2)
	reg.SetAICircuitState("judge", 0)
	reg.SetAICircuitState("13800138000", 1)
	reg.IncAICircuitTrip("primary")
	reg.IncAICircuitRejected("primary")
	reg.IncAICircuitRejected("primary")

	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Fatalf("Content-Type = %q", ct)
	}
	body := rec.Body.String()

	for _, want := range []string{
		"# TYPE salon_http_requests_total counter",
		`salon_http_requests_total{method="POST",route="/api/ops/get_ai_health_metrics",status_class="2xx"} 1`,
		`salon_http_requests_total{method="GET",route="/api/ai/conversations/:id/stream",status_class="2xx"} 1`,
		`salon_http_requests_total{method="GET",route="other",status_class="4xx"} 1`,
		`salon_http_request_duration_seconds_sum{method="POST",route="/api/ops/get_ai_health_metrics"} 0.125000`,
		`salon_http_request_duration_seconds_count{method="POST",route="/api/ops/get_ai_health_metrics"} 1`,
		"salon_db_pool_acquired_conns 3",
		"salon_db_pool_idle_conns 5",
		"salon_db_pool_total_conns 8",
		"salon_db_pool_max_conns 20",
		`salon_sse_active_streams{stream="inbox"} 1`,
		`salon_sse_active_streams{stream="chat"} 0`,
		`salon_sse_evictions_total{stream="chat"} 1`,
		`salon_sse_evictions_total{stream="other"} 1`,
		`salon_sse_slow_drops_total{stream="inbox"} 2`,
		"salon_storeai_inbox_queue_depth 4",
		"salon_storeai_lease_losses_total 2",
		`salon_ai_tool_calls_total{channel="ai_chat",error_kind="none",ok="true",tool="fill_order"} 1`,
		`salon_ai_tool_calls_total{channel="ai_chat",error_kind="rule",ok="false",tool="fill_order"} 1`,
		`salon_ai_tool_calls_total{channel="ai_chat",error_kind="validation",ok="false",tool="other"} 1`,
		`salon_ai_circuit_state{name="primary"} 2`,
		`salon_ai_circuit_state{name="judge"} 0`,
		`salon_ai_circuit_state{name="other"} 1`,
		`salon_ai_circuit_trips_total{name="primary"} 1`,
		`salon_ai_circuit_rejected_total{name="primary"} 2`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in /metrics output:\n%s", want, body)
		}
	}
	// 零隐私 / 防高基数：UUID 与手机号绝不能出现在指标标签里。
	for _, forbidden := range []string{"13800138000", "550e8400-e29b-41d4-a716-446655440000"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("metrics output leaked %q:\n%s", forbidden, body)
		}
	}

	// 非 GET/HEAD 方法拒绝。
	postRec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, "/metrics", nil))
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /metrics status = %d, want 405", postRec.Code)
	}
}

func TestRegistryConcurrentAccess(t *testing.T) {
	reg := metrics.New()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				reg.ObserveHTTP("POST", "/api/ops/get_ai_health_metrics", 200, time.Millisecond)
				reg.IncSSEStream("inbox")
				reg.DecSSEStream("inbox")
				reg.IncSSEEviction("chat")
				reg.IncSSESlowDrop("inbox")
				reg.SetStoreAIInboxQueueDepth(2)
				reg.IncStoreAILeaseLoss()
				reg.ObserveToolCall("fill_order", "ai_chat", true, "none")
				reg.SetAICircuitState("primary", 1)
				reg.IncAICircuitTrip("primary")
				reg.IncAICircuitRejected("primary")
				var sb strings.Builder
				_ = reg.WritePrometheus(&sb)
			}
		})
	}
	wg.Wait()
}

func TestToolCallMetricSeriesAreBounded(t *testing.T) {
	reg := metrics.New()
	for i := range 400 {
		reg.ObserveToolCall(fmt.Sprintf("model_chosen_%d", i), "ai_chat", true, "none")
	}
	var out strings.Builder
	if err := reg.WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	lines := 0
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "salon_ai_tool_calls_total{") {
			lines++
		}
	}
	if lines > 256 {
		t.Fatalf("tool call metric series = %d, want at most 256", lines)
	}
}
