package aitrace_test

import (
	"context"
	"slices"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/wzhlinhai/salon/backend/internal/aitrace"
)

func attrMap(attrs []attribute.KeyValue) map[string]attribute.Value {
	out := make(map[string]attribute.Value, len(attrs))
	for _, kv := range attrs {
		out[string(kv.Key)] = kv.Value
	}
	return out
}

func TestStartRetrievalRecordsDeidentifiedAttributes(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	// 默认关闭正文采集：只记长度、类别、命中数、截断标志和文件路径列表，不放 query_redacted。
	restore := aitrace.Install(tp, false)
	defer restore()

	ctx, parent := aitrace.StartAgent(context.Background(), "chat")
	_, span := aitrace.StartRetrieval(ctx, "topic", 12)
	aitrace.RetrievalDone(span, aitrace.RetrievalResult{
		TotalHits:     7,
		Returned:      3,
		Truncated:     true,
		Sources:       []string{"topics/vip-rules.md", "notes/cash.md"},
		QueryRedacted: "储值卡折扣 [手机号]",
	}, "")
	aitrace.End(parent, "")

	ended := rec.Ended()
	if len(ended) != 2 {
		t.Fatalf("ended spans = %d, want 2", len(ended))
	}
	ret := ended[0]
	if ret.Name() != "retrieval topic" {
		t.Fatalf("span name = %q, want retrieval topic", ret.Name())
	}
	if ret.Parent().SpanID() != ended[1].SpanContext().SpanID() {
		t.Fatal("retrieval span is not parented under invoke_agent")
	}
	attrs := attrMap(ret.Attributes())
	if attrs[aitrace.KeyOperationName].AsString() != aitrace.OpRetrieval {
		t.Fatalf("operation = %v", attrs[aitrace.KeyOperationName])
	}
	if attrs[aitrace.KeyRetrievalCategory].AsString() != "topic" || attrs[aitrace.KeyRetrievalQueryLength].AsInt64() != 12 {
		t.Fatalf("category/len = %v / %v", attrs[aitrace.KeyRetrievalCategory], attrs[aitrace.KeyRetrievalQueryLength])
	}
	if attrs[aitrace.KeyRetrievalTotalHits].AsInt64() != 7 || attrs[aitrace.KeyRetrievalReturned].AsInt64() != 3 || !attrs[aitrace.KeyRetrievalTruncated].AsBool() {
		t.Fatalf("counts = %+v", attrs)
	}
	if got := attrs[aitrace.KeyRetrievalSources].AsStringSlice(); !slices.Equal(got, []string{"topics/vip-rules.md", "notes/cash.md"}) {
		t.Fatalf("sources = %v", got)
	}
	if _, leaked := attrs[aitrace.KeyRetrievalQueryRedacted]; leaked {
		t.Fatal("query_redacted was recorded when CaptureContent is false")
	}
}

func TestStartRetrievalRecordsRedactedQueryOnlyWhenCaptureEnabled(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	restore := aitrace.Install(tp, true)
	defer restore()

	_, span := aitrace.StartRetrieval(context.Background(), "all", 9)
	aitrace.RetrievalDone(span, aitrace.RetrievalResult{
		TotalHits:     1,
		Returned:      1,
		Truncated:     false,
		Sources:       []string{"instructions.md"},
		QueryRedacted: "储值卡折扣 [手机号]",
	}, "")

	ended := rec.Ended()
	if len(ended) != 1 {
		t.Fatalf("ended = %d, want 1", len(ended))
	}
	attrs := attrMap(ended[0].Attributes())
	if got := attrs[aitrace.KeyRetrievalQueryRedacted].AsString(); got != "储值卡折扣 [手机号]" {
		t.Fatalf("query_redacted = %q", got)
	}
}

func TestStartRetrievalMarksErrorWithoutContent(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	restore := aitrace.Install(tp, false)
	defer restore()

	_, span := aitrace.StartRetrieval(context.Background(), "all", 5)
	aitrace.RetrievalDone(span, aitrace.RetrievalResult{}, "db_error")

	ended := rec.Ended()
	if len(ended) != 1 || ended[0].Status().Code != codes.Error {
		t.Fatalf("status = %+v", ended)
	}
	attrs := attrMap(ended[0].Attributes())
	if attrs[aitrace.KeyErrorType].AsString() != "db_error" {
		t.Fatalf("error.type = %v", attrs[aitrace.KeyErrorType])
	}
}
