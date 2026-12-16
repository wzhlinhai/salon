package storeai_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

type turnRow struct {
	conversation uuid.UUID
	startedAt    time.Time
	firstMs      *int32
	totalMs      int32
	calls        int32
	ok           bool
}

func readTurns(t *testing.T, shop *optest.Shop) []turnRow {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	rows, err := tx.Query(context.Background(), `SELECT conversation_id, started_at, first_reply_ms, total_ms, model_calls, ok FROM ai_chat_turns ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []turnRow
	for rows.Next() {
		var r turnRow
		if err := rows.Scan(&r.conversation, &r.startedAt, &r.firstMs, &r.totalMs, &r.calls, &r.ok); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// 一次员工对话运行写一行延迟：首个回复取第一段文字，调用次数是这次运行记下的模型调用数，开始时刻是业务时刻。
func TestConversationRunRecordsChatTurn(t *testing.T) {
	shop, now, _, token := chatShop(t, &scriptedModel{})
	name, _ := firstReadTool(shop, token)
	model := newStreamModel(
		streamStep{deltas: []string{"我先", "查一下"}, reply: toolTurn(name, map[string]any{}), pause: 40 * time.Millisecond},
		streamStep{deltas: []string{"查到了"}, reply: finalTurn("查到了")},
	)
	shop.SetAIModel(model)
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	turns := readTurns(t, shop)
	if len(turns) != 1 {
		t.Fatalf("turns = %+v, want one row", turns)
	}
	turn := turns[0]
	if turn.conversation != uuid.MustParse(conversationID) || !turn.ok || turn.calls != 2 || !turn.startedAt.Equal(now) {
		t.Fatalf("turn = %+v, want ok, 2 model calls, started at %s", turn, now)
	}
	if turn.firstMs == nil || *turn.firstMs+30 > turn.totalMs {
		t.Fatalf("turn = %+v, want a first reply time at least 30ms before the end", turn)
	}
}

// 失败的运行也写一行：ok 为 false，没有首个回复时间。
func TestConversationFailedRunRecordsChatTurn(t *testing.T) {
	model := &scriptedModel{errAt: 1, err: fmt.Errorf("boom")}
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "你好", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	turns := readTurns(t, shop)
	if len(turns) != 1 {
		t.Fatalf("turns = %+v, want one row", turns)
	}
	turn := turns[0]
	if turn.ok || turn.firstMs != nil || turn.calls != 1 || turn.conversation != uuid.MustParse(conversationID) || !turn.startedAt.Equal(now) {
		t.Fatalf("turn = %+v, want a failed row for conversation %s started at %s, without a first reply time", turn, conversationID, now)
	}
}
