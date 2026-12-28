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
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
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
	t.Setenv("AI_MODEL_PRICES", "deepseek-flash=1,0.02,2")
	t.Setenv("AI_EXTRA_HEADERS", `{"X-Secret":"hdr-secret-value"}`)

	env := devEnv(map[string]string{
		"DATABASE_URL":                 dsn,
		"JWT_SECRET":                   jwtSecret,
		logging.FormatEnv:              "json",
		logging.LevelEnv:               "info",
		"AI_API_KEY":                   aiKey,
		"AI_MODEL":                     "deepseek-flash",
		"AI_MODEL_PRICES":              "deepseek-flash=1,0.02,2",
		"WECHAT_APPID":                 "wx-appid-123",
		"WECHAT_SECRET":                wxSecret,
		"PLATFORM_CONN_KEY":            platKey,
		aitrace.EndpointEnv:            "https://otel-user:otel-secret@otel.example.com:4318/v1/traces?token=otel-q",
		aitrace.LangfusePublicKeyEnv:   lfPublic,
		aitrace.LangfuseSecretKeyEnv:   lfSecret,
		storeobs.AlertWebhookURLEnv:    "https://ops-user:ops-pass@hooks.example.com/alert?key=wh-query-secret",
		storeobs.AlertWebhookSecretEnv: whSecret,
		analysisSocketEnv:              sockPath,
		ai.ConstraintsOffEnv:           "plan",
		shutdownTimeoutEnv:             "30s",
		shutdownDrainDelayEnv:          "1s",
		"DB_MAX_CONNS":                 "20",
		"DB_MIN_CONNS":                 "2",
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
		storeobs.AlertWebhookURLEnv:  "ftp://bad-webhook.example.com",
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

func TestValidateSecretStrength(t *testing.T) {
	rejectCases := []struct {
		name         string
		value        string
		checkEntropy bool
		wantSubstr   string
	}{
		{
			name:         "env example JWT placeholder",
			value:        "CHANGE_ME_AT_LEAST_32_BYTES_RANDOM_SECRET_VALUE",
			checkEntropy: true,
			wantSubstr:   "CHANGE_ME",
		},
		{
			name:         "lowercase hyphen placeholder",
			value:        "pk-lf-change-me-local-only",
			checkEntropy: false,
			wantSubstr:   "CHANGE_ME",
		},
		{
			name:         "all zero langfuse encryption key",
			value:        strings.Repeat("0", 64),
			checkEntropy: true,
			wantSubstr:   "all zeros",
		},
		{
			name:         "repeated character secret",
			value:        strings.Repeat("a", 40),
			checkEntropy: true,
			wantSubstr:   "insufficient entropy",
		},
		{
			name:         "low entropy pattern",
			value:        "12345678123456781234567812345678",
			checkEntropy: true,
			wantSubstr:   "insufficient entropy",
		},
		{
			name:         "all zero AI key",
			value:        "0000000000",
			checkEntropy: false,
			wantSubstr:   "all zeros",
		},
	}
	for _, tc := range rejectCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			reason := validateSecretStrength(tc.value, tc.checkEntropy)
			if reason == "" {
				t.Fatalf("expected rejection for %s, got empty reason", tc.name)
			}
			if !strings.Contains(reason, tc.wantSubstr) {
				t.Fatalf("expected reason containing %q, got %q", tc.wantSubstr, reason)
			}
			if strings.Contains(reason, tc.value) {
				t.Fatalf("rejection reason leaked secret value: %q", reason)
			}
		})
	}

	acceptCases := []struct {
		name         string
		value        string
		checkEntropy bool
	}{
		{
			name:         "random-like hex 64 chars",
			value:        "4f9c2e8a1b7d3065c8e2a94f71b6d30e5a9c1f82e4b7d603a8c5e1f29d4b7a63",
			checkEntropy: true,
		},
		{
			name:         "random-like base64 48 bytes",
			value:        "kX9pL2mQ7vR4wT8yB1nC5dF3gH6jK0sZ+aE/uI=oP2qW5rY8",
			checkEntropy: true,
		},
		{
			name:         "real-looking AI key",
			value:        "sk-super-secret-ai-key-987654321",
			checkEntropy: false,
		},
	}
	for _, tc := range acceptCases {
		t.Run("accept_"+tc.name, func(t *testing.T) {
			if reason := validateSecretStrength(tc.value, tc.checkEntropy); reason != "" {
				t.Fatalf("expected %s to pass, got %q", tc.name, reason)
			}
		})
	}
}

func TestRunCheckRejectsPlaceholderSecrets(t *testing.T) {
	jwtPlaceholder := "CHANGE_ME_AT_LEAST_32_BYTES_RANDOM_SECRET_VALUE"
	aiPlaceholder := "CHANGE_ME_AI_KEY"
	lfPKPlaceholder := "pk-lf-change-me-local-only"
	lfSKPlaceholder := "sk-lf-change-me-local-only"
	lfEncZeros := strings.Repeat("0", 64)

	t.Setenv("AI_API_KEY", aiPlaceholder)
	var buf bytes.Buffer
	err := runCheck(context.Background(), devEnv(map[string]string{
		"JWT_SECRET":                 jwtPlaceholder,
		"AI_API_KEY":                 aiPlaceholder,
		aitrace.LangfusePublicKeyEnv: lfPKPlaceholder,
		aitrace.LangfuseSecretKeyEnv: lfSKPlaceholder,
		"LANGFUSE_ENCRYPTION_KEY":    lfEncZeros,
	}), &buf)
	if err == nil {
		t.Fatalf("expected runCheck to fail on placeholder secrets\noutput:\n%s", buf.String())
	}

	out := buf.String()
	for _, want := range []string{
		"[FAIL] jwt_secret",
		"[FAIL] ai_config",
		"[FAIL] langfuse",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in output:\n%s", want, out)
		}
	}
	for _, secret := range []string{jwtPlaceholder, aiPlaceholder, lfPKPlaceholder, lfSKPlaceholder, lfEncZeros} {
		if strings.Contains(out, secret) {
			t.Fatalf("runCheck leaked placeholder secret %q in output:\n%s", secret, out)
		}
	}
}

func TestCheckLangfuseKeysRejectsPlaceholders(t *testing.T) {
	validPK := "pk-lf-super-secret-public"
	validSK := "sk-lf-super-secret-private"
	validEnc := "4f9c2e8a1b7d3065c8e2a94f71b6d30e5a9c1f82e4b7d603a8c5e1f29d4b7a63"

	cases := []struct {
		name       string
		env        map[string]string
		wantStatus string
		wantSubstr string
	}{
		{
			name: "placeholder public key",
			env: map[string]string{
				aitrace.LangfusePublicKeyEnv: "pk-lf-change-me-local-only",
				aitrace.LangfuseSecretKeyEnv: validSK,
			},
			wantStatus: "FAIL",
			wantSubstr: "LANGFUSE_PUBLIC_KEY",
		},
		{
			name: "placeholder secret key",
			env: map[string]string{
				aitrace.LangfusePublicKeyEnv: validPK,
				aitrace.LangfuseSecretKeyEnv: "sk-lf-change-me-local-only",
			},
			wantStatus: "FAIL",
			wantSubstr: "LANGFUSE_SECRET_KEY",
		},
		{
			name: "all-zero encryption key",
			env: map[string]string{
				aitrace.LangfusePublicKeyEnv: validPK,
				aitrace.LangfuseSecretKeyEnv: validSK,
				"LANGFUSE_ENCRYPTION_KEY":    strings.Repeat("0", 64),
			},
			wantStatus: "FAIL",
			wantSubstr: "LANGFUSE_ENCRYPTION_KEY",
		},
		{
			name: "valid keys and encryption key",
			env: map[string]string{
				aitrace.LangfusePublicKeyEnv: validPK,
				aitrace.LangfuseSecretKeyEnv: validSK,
				"LANGFUSE_ENCRYPTION_KEY":    validEnc,
			},
			wantStatus: "PASS",
			wantSubstr: "redacted",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, detail := checkLangfuseKeys(func(k string) string { return tc.env[k] })
			if status != tc.wantStatus {
				t.Fatalf("got status %q (detail=%q), want %q", status, detail, tc.wantStatus)
			}
			if !strings.Contains(detail, tc.wantSubstr) {
				t.Fatalf("got detail %q, want substring %q", detail, tc.wantSubstr)
			}
		})
	}
}
