package aitrace_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/wzhlinhai/salon/backend/internal/aitrace"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestSetupWithoutEndpointKeepsNoopTracer(t *testing.T) {
	shutdown, err := aitrace.Setup(context.Background(), envOf(map[string]string{aitrace.CaptureEnv: "on"}))
	if err != nil {
		t.Fatal(err)
	}
	if aitrace.CaptureContent() {
		t.Error("content capture must stay off without an exporter")
	}
	_, span := aitrace.StartChat(context.Background(), "m")
	if span.IsRecording() {
		t.Error("no OTLP endpoint: spans must not record")
	}
	span.End()
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSetupWithEndpointBuildsExporterAndRestores(t *testing.T) {
	for _, key := range []string{aitrace.EndpointEnv, aitrace.TracesEndpointEnv} {
		t.Run(key, func(t *testing.T) {
			env := map[string]string{key: "http://127.0.0.1:1", aitrace.CaptureEnv: "on"}
			if !aitrace.Configured(envOf(env)) {
				t.Fatal("endpoint not recognized")
			}
			shutdown, err := aitrace.Setup(context.Background(), envOf(env))
			if err != nil {
				t.Fatal(err)
			}
			if !aitrace.CaptureContent() {
				t.Error("capture switch not applied")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if aitrace.CaptureContent() {
				t.Error("shutdown must restore the noop state")
			}
		})
	}
}

// OTLP 配置格式错（资源属性缺值）时 Setup 报错，SetupOrNoop 退回 noop 而不报错、也不装 tracer。
func TestSetupOrNoopFallsBackOnBadConfig(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "bad")
	env := envOf(map[string]string{aitrace.EndpointEnv: "http://127.0.0.1:1", aitrace.CaptureEnv: "on"})
	if _, err := aitrace.Setup(context.Background(), env); err == nil {
		t.Fatal("bad resource attributes should make Setup fail")
	}
	shutdown := aitrace.SetupOrNoop(context.Background(), env)
	if aitrace.CaptureContent() {
		t.Error("failed setup must leave capture off")
	}
	_, span := aitrace.StartChat(context.Background(), "m")
	if span.IsRecording() {
		t.Error("failed setup must leave the noop tracer")
	}
	span.End()
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSetupDeliversLangfuseBasicAuthHeaderWithoutLoggingSecrets(t *testing.T) {
	var mu sync.Mutex
	var gotAuth, gotVer string
	var reqCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotVer = r.Header.Get("x-langfuse-ingestion-version")
		reqCount++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	const pk = "pk-lf-test-public-key-12345"
	const sk = "sk-lf-test-secret-key-67890"
	t.Setenv(aitrace.TracesEndpointEnv, srv.URL+"/api/public/otel/v1/traces")
	t.Setenv(aitrace.LangfusePublicKeyEnv, pk)
	t.Setenv(aitrace.LangfuseSecretKeyEnv, sk)
	t.Setenv(aitrace.OTLPHeadersEnv, "")
	t.Setenv(aitrace.OTLPTracesHeadersEnv, "")

	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(prevLogger)

	shutdown, err := aitrace.Setup(context.Background(), os.Getenv)
	if err != nil {
		t.Fatalf("Setup failed: %v", err)
	}
	_, span := aitrace.StartAgent(context.Background(), "store_run")
	aitrace.End(span, "")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		t.Fatalf("shutdown failed: %v", err)
	}

	mu.Lock()
	auth, ver, count := gotAuth, gotVer, reqCount
	mu.Unlock()
	if count == 0 {
		t.Fatal("expected OTLP export request to httptest.Server, got 0")
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(pk+":"+sk))
	if auth != wantAuth {
		t.Fatalf("Authorization = %q, want %q", auth, wantAuth)
	}
	if ver != "4" {
		t.Fatalf("x-langfuse-ingestion-version = %q, want 4", ver)
	}
	if strings.Contains(logBuf.String(), pk) || strings.Contains(logBuf.String(), sk) {
		t.Fatalf("secret leaked in logs: %s", logBuf.String())
	}
}

func TestSetupRejectsUnpairedLangfuseKeysWithoutLoggingSecret(t *testing.T) {
	const leaked = "sk-lf-never-log-this-value"
	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(prevLogger)

	env := envOf(map[string]string{
		aitrace.EndpointEnv:          "http://127.0.0.1:1",
		aitrace.LangfuseSecretKeyEnv: leaked,
	})
	if _, err := aitrace.Setup(context.Background(), env); err == nil {
		t.Fatal("expected unpaired Langfuse keys to fail Setup")
	} else if strings.Contains(err.Error(), leaked) {
		t.Fatalf("error leaked secret: %v", err)
	}

	shutdown := aitrace.SetupOrNoop(context.Background(), env)
	_ = shutdown(context.Background())
	if strings.Contains(logBuf.String(), leaked) {
		t.Fatalf("SetupOrNoop warning leaked secret: %s", logBuf.String())
	}
}

func TestExclusiveInputTokenModeAvoidsDoubleCounting(t *testing.T) {
	inTok, cacheTok, outTok := int64(1000), int64(750), int64(120)

	t.Run("exclusive_on", func(t *testing.T) {
		rec := tracetest.NewSpanRecorder()
		restore := aitrace.InstallWithOptions(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)), false, true)
		defer restore()

		_, span := aitrace.StartChat(context.Background(), "deepseek-flash")
		aitrace.ChatDone(span, "deepseek-flash", &aitrace.Usage{Input: &inTok, CacheRead: &cacheTok, Output: &outTok}, "stop", "")

		spans := rec.Ended()
		if len(spans) != 1 {
			t.Fatalf("spans = %d, want 1", len(spans))
		}
		attrs := map[string]int64{}
		for _, kv := range spans[0].Attributes() {
			if kv.Value.Type().String() == "INT64" {
				attrs[string(kv.Key)] = kv.Value.AsInt64()
			}
		}
		if attrs[aitrace.KeyInputTokens] != 250 {
			t.Fatalf("input_tokens = %d, want 250 (1000 - 750)", attrs[aitrace.KeyInputTokens])
		}
		if attrs[aitrace.KeyCacheReadTokens] != 750 {
			t.Fatalf("cache_read_tokens = %d, want 750", attrs[aitrace.KeyCacheReadTokens])
		}
		if attrs[aitrace.KeyOutputTokens] != 120 {
			t.Fatalf("output_tokens = %d, want 120", attrs[aitrace.KeyOutputTokens])
		}
	})

	t.Run("exclusive_off", func(t *testing.T) {
		rec := tracetest.NewSpanRecorder()
		restore := aitrace.InstallWithOptions(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)), false, false)
		defer restore()

		_, span := aitrace.StartChat(context.Background(), "deepseek-flash")
		aitrace.ChatDone(span, "deepseek-flash", &aitrace.Usage{Input: &inTok, CacheRead: &cacheTok, Output: &outTok}, "stop", "")

		spans := rec.Ended()
		attrs := map[string]int64{}
		for _, kv := range spans[0].Attributes() {
			if kv.Value.Type().String() == "INT64" {
				attrs[string(kv.Key)] = kv.Value.AsInt64()
			}
		}
		if attrs[aitrace.KeyInputTokens] != 1000 {
			t.Fatalf("input_tokens = %d, want 1000", attrs[aitrace.KeyInputTokens])
		}
	})
}
