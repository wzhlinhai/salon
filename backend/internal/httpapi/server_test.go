package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/httpapi"
	"github.com/wzhlinhai/salon/backend/internal/logging"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

func getJSON(t *testing.T, h http.Handler, path string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s body %q: %v", path, rec.Body.String(), err)
	}
	return rec.Code, body
}

func TestLivezReturnsOKWithoutDatabase(t *testing.T) {
	pool := dbtest.NewPool(t)
	pool.Close()
	var ready atomic.Bool
	ready.Store(false)
	e, _ := httpapi.New(pool, httpapi.Config{
		Authenticate: func(*http.Request) (ops.Caller, bool) { return ops.Caller{}, false },
		Login:        func(context.Context, string, string) (string, error) { return "", errors.New("no login") },
		Ready:        ready.Load,
	})
	code, body := getJSON(t, e, "/livez")
	if code != http.StatusOK || body["status"] != "ok" {
		t.Fatalf("livez = %d %v, want 200 status=ok", code, body)
	}
	if ver, _ := body["version"].(string); ver == "" {
		t.Fatalf("livez missing non-empty version: %v", body)
	}
	if commit, _ := body["commit"].(string); commit == "" {
		t.Fatalf("livez missing non-empty commit: %v", body)
	}
}

func TestHealthzOK(t *testing.T) {
	pool := dbtest.NewPool(t)
	for _, path := range []string{"/healthz", "/readyz"} {
		code, body := getJSON(t, newServer(pool), path)
		if code != http.StatusOK || body["status"] != "ok" || body["database"] != "ok" {
			t.Fatalf("%s got %d %v, want 200 status=ok database=ok", path, code, body)
		}
	}
}

func TestHealthzReportsUnreachableDatabase(t *testing.T) {
	pool := dbtest.NewPool(t)
	pool.Close()
	for _, path := range []string{"/healthz", "/readyz"} {
		code, body := getJSON(t, newServer(pool), path)
		if code != http.StatusServiceUnavailable || body["database"] != "unreachable" {
			t.Fatalf("%s got %d %v, want 503 database=unreachable", path, code, body)
		}
	}
}

func TestReadyzReturns503WhenDraining(t *testing.T) {
	pool := dbtest.NewPool(t)
	var ready atomic.Bool
	ready.Store(true)
	e, _ := httpapi.New(pool, httpapi.Config{
		Authenticate: func(*http.Request) (ops.Caller, bool) { return ops.Caller{}, false },
		Login:        func(context.Context, string, string) (string, error) { return "", errors.New("no login") },
		Ready:        ready.Load,
	})

	if code, body := getJSON(t, e, "/readyz"); code != http.StatusOK || body["status"] != "ok" {
		t.Fatalf("ready=true: got %d %v, want 200 ok", code, body)
	}

	ready.Store(false)
	for _, path := range []string{"/readyz", "/healthz"} {
		code, body := getJSON(t, e, path)
		if code != http.StatusServiceUnavailable || body["status"] != "draining" {
			t.Fatalf("%s while draining: got %d %v, want 503 status=draining", path, code, body)
		}
	}
}

func TestReadyzChecksSchemaAndSidecarSockets(t *testing.T) {
	pool := dbtest.NewPool(t)
	sockPath := filepath.Join(t.TempDir(), "sidecar.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	var healthy atomic.Bool
	healthy.Store(true)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" && healthy.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	var schemaErr atomic.Value
	e, _ := httpapi.New(pool, httpapi.Config{
		Authenticate: func(*http.Request) (ops.Caller, bool) { return ops.Caller{}, false },
		Login:        func(context.Context, string, string) (string, error) { return "", errors.New("no login") },
		CheckSchema: func(context.Context) error {
			if v := schemaErr.Load(); v != nil {
				return v.(error)
			}
			return nil
		},
		SidecarSockets: map[string]string{"analysis": sockPath},
	})

	code, body := getJSON(t, e, "/readyz")
	if code != http.StatusOK || body["schema"] != "ok" {
		t.Fatalf("healthy readyz = %d %v", code, body)
	}
	sidecars, _ := body["sidecars"].(map[string]any)
	if sidecars["analysis"] != "ok" {
		t.Fatalf("sidecars = %v, want analysis=ok", sidecars)
	}

	// 边车不健康时 /readyz 返回 503。
	healthy.Store(false)
	code, body = getJSON(t, e, "/readyz")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("unhealthy sidecar status = %d, want 503", code)
	}
	sidecars, _ = body["sidecars"].(map[string]any)
	if sidecars["analysis"] != "unreachable" {
		t.Fatalf("sidecars = %v, want analysis=unreachable", sidecars)
	}

	// 边车恢复但迁移版本落后时 /readyz 返回 503 schema=out_of_date。
	healthy.Store(true)
	schemaErr.Store(errors.New("pending migrations"))
	code, body = getJSON(t, e, "/readyz")
	if code != http.StatusServiceUnavailable || body["schema"] != "out_of_date" {
		t.Fatalf("schema drift = %d %v, want 503 schema=out_of_date", code, body)
	}
}

func TestAccessLogEmitsStructuredFieldsWithTraceAndZeroPII(t *testing.T) {
	pool := dbtest.NewPool(t)
	var logBuf bytes.Buffer
	logger := logging.New(&logBuf, logging.Config{Format: logging.FormatJSON, Level: slog.LevelDebug})

	tenantID := uuid.New()
	storeID := uuid.New()
	caller := ops.Caller{
		TenantID: tenantID,
		StoreID:  storeID,
		StaffID:  uuid.New(),
		Name:     "王秘密姓名",
	}

	e, _ := httpapi.New(pool, httpapi.Config{
		Authenticate: func(*http.Request) (ops.Caller, bool) { return caller, true },
		Login:        func(context.Context, string, string) (string, error) { return "", errors.New("no login") },
		Logger:       logger,
	})

	traceID := trace.TraceID{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 1, 2, 3, 4, 5, 6}
	spanID := trace.SpanID{8, 7, 6, 5, 4, 3, 2, 1}
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})

	req := httptest.NewRequest(http.MethodPost, "/api/ops/nonexistent_op?phone=13800138000&token=secret-query", strings.NewReader(`{"phone":"13912345678","name":"张敏感"}`))
	req = req.WithContext(trace.ContextWithSpanContext(req.Context(), sc))
	req.Header.Set("Authorization", "Bearer super-secret-jwt-token")
	req.Header.Set("X-Request-ID", "req-abc-123")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	if got := rec.Header().Get("X-Request-ID"); got != "req-abc-123" {
		t.Fatalf("X-Request-ID header = %q, want req-abc-123", got)
	}

	raw := logBuf.String()
	for _, forbidden := range []string{"13800138000", "13912345678", "secret-query", "super-secret-jwt-token", "王秘密姓名", "张敏感"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("access log leaked PII/secret %q: %s", forbidden, raw)
		}
	}

	var entry map[string]any
	if err := json.Unmarshal(logBuf.Bytes(), &entry); err != nil {
		t.Fatalf("invalid json log %q: %v", raw, err)
	}
	if entry["request_id"] != "req-abc-123" ||
		entry["method"] != http.MethodPost ||
		entry["path"] != "/api/ops/nonexistent_op" ||
		entry["op"] != "nonexistent_op" ||
		entry["tenant_id"] != tenantID.String() ||
		entry["store_id"] != storeID.String() ||
		entry["trace_id"] != traceID.String() ||
		entry["span_id"] != spanID.String() {
		t.Fatalf("unexpected access log fields: %v", entry)
	}
	if _, ok := entry["latency_ms"].(float64); !ok {
		t.Fatalf("missing numeric latency_ms: %v", entry)
	}
	if status, ok := entry["status"].(float64); !ok || int(status) != rec.Code {
		t.Fatalf("status = %v, want %d", entry["status"], rec.Code)
	}
}

func newServer(pool *pgxpool.Pool) http.Handler {
	e, _ := httpapi.New(pool, httpapi.Config{
		Authenticate: func(*http.Request) (ops.Caller, bool) { return ops.Caller{}, false },
		Login:        func(context.Context, string, string) (string, error) { return "", errors.New("no login") },
	})
	return e
}

func TestEveryOperationPermissionIsInCatalogue(t *testing.T) {
	pool := dbtest.NewPool(t)
	_, reg := httpapi.New(pool, httpapi.Config{
		Authenticate: func(*http.Request) (ops.Caller, bool) { return ops.Caller{}, false },
		Login:        func(context.Context, string, string) (string, error) { return "", errors.New("no login") },
	})
	for _, p := range reg.Permissions() {
		if _, ok := perm.Lookup(p); !ok {
			t.Errorf("operation permission %q is not in perm.Catalogue", p)
		}
	}
}

func TestMetricsNotMountedOnPublicRouter(t *testing.T) {
	pool := dbtest.NewPool(t)
	rec := httptest.NewRecorder()
	newServer(pool).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("public GET /metrics status = %d, want 404 (metrics must never mount on public router)", rec.Code)
	}
}
