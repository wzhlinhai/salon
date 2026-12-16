package storeai_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 一次门店 AI 运行（#619）：根 span invoke_agent store_run，模型调用和工具执行是它的子 span，属性只有编号。
func TestStoreRunTracesSpanTree(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	t.Cleanup(aitrace.Install(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)), false))
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_redeemed:"+id.String(), id, `{"redemption_id":"`+id.String()+`"}`)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("schedule_follow_up", map[string]any{"subject_kind": storeai.SubjectCouponRedemption, "subject_id": id, "minutes": 30}),
		finalTurn("独特回答XA9"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)

	var root sdktrace.ReadOnlySpan
	byName := map[string][]sdktrace.ReadOnlySpan{}
	for _, span := range recorder.Ended() {
		byName[span.Name()] = append(byName[span.Name()], span)
		if span.Name() == "invoke_agent store_run" {
			root = span
		}
	}
	if root == nil {
		t.Fatalf("no store run root span: %v", byName)
	}
	attrs := map[string]string{}
	for _, kv := range root.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
	}
	if attrs[aitrace.KeyStoreID] != shop.Res.StoreID.String() || attrs[aitrace.KeyTenantID] != shop.Res.TenantID.String() {
		t.Errorf("root ids = %v", attrs)
	}
	if _, err := uuid.Parse(attrs[aitrace.KeyTurnID]); err != nil {
		t.Errorf("turn id %q is not a uuid", attrs[aitrace.KeyTurnID])
	}
	if attrs[aitrace.KeyInboxID] == "" || attrs[aitrace.KeySessionID] == "" || attrs[aitrace.KeyRunID] == "" {
		t.Errorf("root missing inbox/session/run id: %v", attrs)
	}
	chats := byName["chat"]
	tools := byName["execute_tool schedule_follow_up"]
	if len(chats) < 2 || len(tools) != 1 {
		t.Fatalf("spans: chats=%d tools=%d (%v)", len(chats), len(tools), byName)
	}
	main := 0
	for _, child := range append(append([]sdktrace.ReadOnlySpan{}, chats...), tools...) {
		if child.Parent().SpanID() == root.SpanContext().SpanID() {
			main++
		}
	}
	if main < 3 {
		t.Errorf("only %d of the model and tool spans are children of the run span", main)
	}
	// 默认不带正文。
	var text strings.Builder
	for _, span := range recorder.Ended() {
		for _, kv := range span.Attributes() {
			text.WriteString(kv.Value.String() + "\n")
		}
	}
	if strings.Contains(text.String(), "独特回答XA9") {
		t.Error("answer text leaked into span attributes")
	}
}

// 开关打开的门店运行：span 里放的是去标识后的那一份，有代号，没有顾客真名和手机号。
func TestStoreRunCaptureCarriesCodesNotCustomerData(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	t.Cleanup(aitrace.Install(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)), true))
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	first := addFakeCustomer(t, shop, fakeName1, fakePhone1, "备注 "+fakeNotePhone)
	redemption := insertCouponRedemption(t, shop, now)
	subject := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: redemption}
	inbox := storeInbox(t, shop)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("get_customer", map[string]any{"id": first}), finalTurn("甲已看，顾客A"),
	}}
	emitEvent(t, shop, inbox, now, storeai.EventFollowUpDue, "coupon_redeemed:"+redemption.String(), subject, `{}`)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	var text strings.Builder
	for _, span := range recorder.Ended() {
		text.WriteString(span.Name() + "\n" + span.Status().Description + "\n")
		for _, kv := range span.Attributes() {
			text.WriteString(string(kv.Key) + "=" + kv.Value.String() + "\n")
		}
		for _, e := range span.Events() {
			for _, kv := range e.Attributes {
				text.WriteString(string(kv.Key) + "=" + kv.Value.String() + "\n")
			}
		}
	}
	got := text.String()
	requireNoPersonalData(t, got, fakeName1, fakePhone1, fakeNotePhone)
	if !strings.Contains(got, aitrace.KeyToolCallResult+"=") || !strings.Contains(got, "顾客A") {
		t.Fatalf("capture is on but spans carry no de-identified content:\n%s", got)
	}
}

// 运行中 panic 时根 span 也要结束并标 Error（panic 是否被外层接住不是这里要测的）。
func TestStoreRunPanicEndsRootSpan(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	t.Cleanup(aitrace.Install(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)), false))
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_redeemed:"+id.String(), id, `{"redemption_id":"`+id.String()+`"}`)
	panicking := aitest.Func(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) { panic("model boom") })
	func() {
		defer func() { _ = recover() }()
		runOnce(t, shop, now, newRunner(shop, panicking).Run)
	}()
	for _, span := range recorder.Ended() {
		if span.Name() == "invoke_agent store_run" {
			if span.Status().Code != codes.Error {
				t.Fatalf("root status = %v, want Error", span.Status().Code)
			}
			return
		}
	}
	t.Fatal("the root span was never ended")
}
