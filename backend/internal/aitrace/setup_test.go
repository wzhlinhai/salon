package aitrace_test

import (
	"context"
	"testing"
	"time"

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
