package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/logging"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func poolDSN(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	u, err := url.Parse(pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + pool.Config().ConnConfig.Database
	return u.String()
}

func TestRunCheckPassesAndRedactsSecrets(t *testing.T) {
	pool := dbtest.NewPool(t)
	dsn := poolDSN(t, pool)

	sockPath := filepath.Join(t.TempDir(), "analysis.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	jwtSecret := "jwt-super-secret-value-0123456789abcdef"
	aiKey := "sk-super-secret-ai-key-987654321"
	wxSecret := "wx-super-secret-value-abcdef"
	platKey := "ZGV2LW9ubHktcGxhdGZvcm0tY29ubi1rZXktMDEyMzQ="
	lfPublic := "pk-lf-super-secret-public"
	lfSecret := "sk-lf-super-secret-private"
	whSecret := "wh-hmac-super-secret-value"

	t.Setenv("AI_API_KEY", aiKey)
	t.Setenv("AI_BASE_URL", "https://api.example.com/v1")
	t.Setenv("AI_MODEL", "deepseek-flash")
	t.Setenv("AI_EXTRA_HEADERS", `{"X-Secret":"hdr-secret-value"}`)

	env := devEnv(map[string]string{
		"DATABASE_URL":                dsn,
		"JWT_SECRET":                  jwtSecret,
		logging.FormatEnv:             "json",
		logging.LevelEnv:              "info",
		"AI_API_KEY":                  aiKey,
		"AI_MODEL":                    "deepseek-flash",
		"WECHAT_APPID":                "wx-appid-123",
		"WECHAT_SECRET":               wxSecret,
		"PLATFORM_CONN_KEY":           platKey,
		aitrace.EndpointEnv:           "https://otel-user:otel-secret@otel.example.com:4318/v1/traces?token=otel-q",
		aitrace.LangfusePublicKeyEnv:  lfPublic,
		aitrace.LangfuseSecretKeyEnv:  lfSecret,
		storeai.AlertWebhookURLEnv:    "https://ops-user:ops-pass@hooks.example.com/alert?key=wh-query-secret",
		storeai.AlertWebhookSecretEnv: whSecret,
		analysisSocketEnv:             sockPath,
		ai.ConstraintsOffEnv:          "plan",
		shutdownTimeoutEnv:            "30s",
		shutdownDrainDelayEnv:         "1s",
		"DB_MAX_CONNS":                "20",
		"DB_MIN_CONNS":                "2",
	})

	var buf bytes.Buffer
	if err := runCheck(context.Background(), env, &buf); err != nil {
		t.Fatalf("runCheck failed: %v\noutput:\n%s", err, buf.String())
	}

	out := buf.String()
	for _, want := range []string{
		"[PASS] jwt_secret", "[PASS] database", "[PASS] migrations", "[PASS] sidecar_analysis",
		"[PASS] otel", "https://otel.example.com:4318",
		"[PASS] langfuse", "configured (keys redacted)",
		"[PASS] alert_webhook", "https://hooks.example.com",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in check output:\n%s", want, out)
		}
	}
	for _, secret := range []string{
		jwtSecret, aiKey, wxSecret, platKey, lfPublic, lfSecret, whSecret,
		"hdr-secret-value", "otel-secret", "otel-q", "ops-pass", "wh-query-secret", "salon:salon",
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("runCheck leaked secret %q in output:\n%s", secret, out)
		}
	}
}

func TestRunCheckReportsFailuresWithoutLeakingSecrets(t *testing.T) {
	emptyPool := dbtest.NewEmptyPool(t)
	dsn := poolDSN(t, emptyPool)
	shortJWT := "too-short-secret-value"
	lonelyLFKey := "pk-lf-only-one-side-set"

	var buf bytes.Buffer
	err := runCheck(context.Background(), devEnv(map[string]string{
		"DATABASE_URL":               dsn,
		"JWT_SECRET":                 shortJWT,
		wechatFakeEnv:                "1",
		ai.ConstraintsOffEnv:         "unknown_constraint",
		aitrace.EndpointEnv:          "ftp://bad-otel.example.com",
		aitrace.LangfusePublicKeyEnv: lonelyLFKey,
		storeai.AlertWebhookURLEnv:   "ftp://bad-webhook.example.com",
		analysisSocketEnv:            filepath.Join(t.TempDir(), "missing.sock"),
	}), &buf)
	if err == nil {
		t.Fatalf("expected runCheck failure, got nil\noutput:\n%s", buf.String())
	}

	out := buf.String()
	for _, want := range []string{
		"[FAIL] dev_flags",
		"[FAIL] jwt_secret",
		"[FAIL] migrations",
		"[FAIL] ai_constraints",
		"[FAIL] otel",
		"[FAIL] langfuse",
		"[FAIL] alert_webhook",
		"[FAIL] sidecar_analysis",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in failure output:\n%s", want, out)
		}
	}
	if strings.Contains(out, shortJWT) || strings.Contains(out, lonelyLFKey) {
		t.Fatalf("runCheck leaked secret in failure output:\n%s", out)
	}
}
