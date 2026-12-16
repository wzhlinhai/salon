package aiusage_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func saveTurn(t *testing.T, shop *optest.Shop, meter *aiusage.TurnMeter, ok bool) {
	t.Helper()
	tx := func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
		return db.InTenant(ctx, shop.Pool, shop.Res.TenantID, fn)
	}
	meter.Save(context.Background(), tx, nil, aiusage.Turn{TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, ConversationID: uuid.New(), StartedAt: optest.At("2026-11-02", 10, 0), OK: ok})
}

// lastTurn 读最新一行延迟记录。
func lastTurn(t *testing.T, shop *optest.Shop) (first *int32, total, calls int32, ok bool) {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	err := tx.QueryRow(context.Background(), `SELECT first_reply_ms, total_ms, model_calls, ok FROM ai_chat_turns ORDER BY id DESC LIMIT 1`).Scan(&first, &total, &calls, &ok)
	if err != nil {
		t.Fatal(err)
	}
	return first, total, calls, ok
}

// 数模型调用并转交给原记录器；第一段文字的时刻记为首个回复时间，非文字事件不算；写出的行只有数字。
func TestTurnMeterCountsCallsAndFirstDelta(t *testing.T) {
	shop := optest.OpenShop(t)
	var clock time.Duration
	meter := aiusage.NewTurnMeterWithClock(func() time.Duration { return clock })
	forwardedCalls, forwardedEvents := 0, 0
	record := meter.Recorder(func(context.Context, ai.ModelCall) { forwardedCalls++ })
	stream := meter.Stream(func(ai.StreamEvent) { forwardedEvents++ })
	record(context.Background(), ai.ModelCall{})
	clock = 5 * time.Millisecond
	stream(ai.StreamEvent{Kind: ai.StreamTool, Text: "查询"})
	record(context.Background(), ai.ModelCall{})
	clock = 30 * time.Millisecond
	stream(ai.StreamEvent{Kind: ai.StreamDelta, Text: "好"})
	clock = 50 * time.Millisecond
	stream(ai.StreamEvent{Kind: ai.StreamDelta, Text: "的"})
	clock = 90 * time.Millisecond
	if forwardedCalls != 2 || forwardedEvents != 3 {
		t.Fatalf("forwarded calls=%d events=%d, want 2 and 3", forwardedCalls, forwardedEvents)
	}
	saveTurn(t, shop, meter, true)
	first, total, calls, ok := lastTurn(t, shop)
	if first == nil || *first != 30 || total != 90 || calls != 2 || !ok {
		t.Fatalf("first=%v total=%d calls=%d ok=%v", first, total, calls, ok)
	}
}

// 成功但没有流式文字（模型不流式）：首个回复时间取整次时长；失败：首个回复时间为空；没有记录器和接收函数也能数。
func TestTurnMeterWithoutDeltas(t *testing.T) {
	shop := optest.OpenShop(t)
	meter := aiusage.NewTurnMeter()
	meter.Recorder(nil)(context.Background(), ai.ModelCall{})
	meter.Stream(nil)(ai.StreamEvent{Kind: ai.StreamReset})
	saveTurn(t, shop, meter, true)
	first, total, calls, ok := lastTurn(t, shop)
	if first == nil || *first != total || calls != 1 || !ok {
		t.Fatalf("first=%v total=%d calls=%d ok=%v", first, total, calls, ok)
	}

	failed := aiusage.NewTurnMeter()
	saveTurn(t, shop, failed, false)
	first, _, calls, ok = lastTurn(t, shop)
	if first != nil || calls != 0 || ok {
		t.Fatalf("first=%v calls=%d ok=%v, want a failed turn without a first reply", first, calls, ok)
	}
}

// 模型调用重发（重置事件）后，前面交出的文字作废：首个回复取重发后的第一段文字。
func TestTurnMeterResetDiscardsEarlierDelta(t *testing.T) {
	shop := optest.OpenShop(t)
	var clock time.Duration
	meter := aiusage.NewTurnMeterWithClock(func() time.Duration { return clock })
	stream := meter.Stream(nil)
	clock = 20 * time.Millisecond
	stream(ai.StreamEvent{Kind: ai.StreamDelta, Text: "半句"})
	clock = 60 * time.Millisecond
	stream(ai.StreamEvent{Kind: ai.StreamReset})
	clock = 100 * time.Millisecond
	stream(ai.StreamEvent{Kind: ai.StreamDelta, Text: "重来"})
	clock = 150 * time.Millisecond
	saveTurn(t, shop, meter, true)
	first, total, _, _ := lastTurn(t, shop)
	if first == nil || *first != 100 || total != 150 {
		t.Fatalf("first=%v total=%d, want first reply at 100 (after the reset) and total 150", first, total)
	}
}
