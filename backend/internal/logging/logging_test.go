package logging_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/wzhlinhai/salon/backend/internal/logging"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseConfigDefaultsAndValidValues(t *testing.T) {
	cfg, err := logging.ParseConfig(envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Format != logging.FormatText || cfg.Level != slog.LevelInfo {
		t.Fatalf("default config = %+v, want text/INFO", cfg)
	}

	for _, tc := range []struct {
		format string
		level  string
		wantF  string
		wantL  slog.Level
	}{
		{"JSON", "DEBUG", logging.FormatJSON, slog.LevelDebug},
		{" json ", " warn ", logging.FormatJSON, slog.LevelWarn},
		{"text", "warning", logging.FormatText, slog.LevelWarn},
		{"TEXT", "ERROR", logging.FormatText, slog.LevelError},
	} {
		got, err := logging.ParseConfig(envMap(map[string]string{
			logging.FormatEnv: tc.format,
			logging.LevelEnv:  tc.level,
		}))
		if err != nil {
			t.Fatalf("%+v: unexpected err: %v", tc, err)
		}
		if got.Format != tc.wantF || got.Level != tc.wantL {
			t.Fatalf("%+v: got %+v, want %s/%s", tc, got, tc.wantF, tc.wantL)
		}
	}
}

func TestParseConfigRejectsInvalidValues(t *testing.T) {
	if _, err := logging.ParseConfig(envMap(map[string]string{logging.FormatEnv: "xml"})); err == nil || !strings.Contains(err.Error(), logging.FormatEnv) {
		t.Fatalf("bad format err = %v, want error naming %s", err, logging.FormatEnv)
	}
	if _, err := logging.ParseConfig(envMap(map[string]string{logging.LevelEnv: "verbose"})); err == nil || !strings.Contains(err.Error(), logging.LevelEnv) {
		t.Fatalf("bad level err = %v, want error naming %s", err, logging.LevelEnv)
	}
}

func TestJSONLoggerInjectsTraceAndSpanIDs(t *testing.T) {
	var buf bytes.Buffer
	logger := logging.New(&buf, logging.Config{Format: logging.FormatJSON, Level: slog.LevelDebug})

	traceID := trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})
	ctx := trace.ContextWithSpanContext(context.Background(), sc)

	logger.With("component", "api").InfoContext(ctx, "hello", "status", 200)

	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("invalid json %q: %v", buf.String(), err)
	}
	if entry["trace_id"] != traceID.String() {
		t.Fatalf("trace_id = %v, want %s", entry["trace_id"], traceID.String())
	}
	if entry["span_id"] != spanID.String() {
		t.Fatalf("span_id = %v, want %s", entry["span_id"], spanID.String())
	}
	if entry["component"] != "api" || entry["msg"] != "hello" {
		t.Fatalf("unexpected entry: %v", entry)
	}
}

func TestLoggerOmitsTraceIDsWithoutSpanAndRespectsLevel(t *testing.T) {
	var buf bytes.Buffer
	logger := logging.New(&buf, logging.Config{Format: logging.FormatJSON, Level: slog.LevelWarn})

	logger.InfoContext(context.Background(), "filtered")
	if buf.Len() != 0 {
		t.Fatalf("info log should be filtered at warn level: %q", buf.String())
	}

	logger.WarnContext(context.Background(), "visible")
	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("invalid json %q: %v", buf.String(), err)
	}
	if _, ok := entry["trace_id"]; ok {
		t.Fatalf("unexpected trace_id without span: %v", entry)
	}
	if _, ok := entry["span_id"]; ok {
		t.Fatalf("unexpected span_id without span: %v", entry)
	}
}
