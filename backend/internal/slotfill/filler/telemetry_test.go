package filler_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestSubmitFillRecordsTelemetryOutcomesAndErrors(t *testing.T) {
	s := newFillShop(t)
	now := time.Date(2026, 12, 10, 15, 30, 0, 0, settings.Location)
	s.SetNow(now)

	// 1. 一次起草成功（张先生唯一）：outcome=draft, ok=true, error_kind=none
	s.Call(t, s.Owner, "submit_fill", map[string]any{
		"op": "fill_order",
		"slots": map[string]any{
			"customer": map[string]any{"text": "张先生"},
			"items":    []any{cutBy("剪发", "阿峰")},
		},
	}, 200)

	// 2. 重名点选（两位王姐）：outcome=choice, ok=true
	s.Call(t, s.Owner, "submit_fill", map[string]any{
		"op": "fill_order",
		"slots": map[string]any{
			"customer": map[string]any{"text": "王姐"},
			"items":    []any{cutBy("剪发", "阿峰")},
		},
	}, 200)

	// 3. 缺项（查无此人）：outcome=missing, ok=true
	s.Call(t, s.Owner, "submit_fill", map[string]any{
		"op": "fill_order",
		"slots": map[string]any{
			"customer": map[string]any{"text": "不存在的顾客"},
			"items":    []any{cutBy("剪发", "阿峰")},
		},
	}, 200)

	// 4. 参数校验失败（fill_order 传了 booking）：outcome=error, ok=false, error_kind=validation
	if r := s.HTTPWithToken(t, s.Owner, "submit_fill", map[string]any{
		"op":      "fill_order",
		"booking": map[string]any{"customer": map[string]any{"text": "张先生"}},
	}); r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Detail(), "只填一个") {
		t.Fatalf("got %v, want 422 with 只填一个", r)
	}

	// 5. 无权限（助理没有开单权）：outcome=error, ok=false, error_kind=permission
	_, assistant := s.Hire("小周", "005", "telemetry-assistant", s.Role("助理"))
	r := s.HTTPWithToken(t, assistant, "submit_fill", map[string]any{
		"op": "fill_order",
		"slots": map[string]any{
			"customer": map[string]any{"text": "张先生"},
			"items":    []any{cutBy("剪发", "阿峰")},
		},
	})
	// rejection-detail: 权限拒绝统一由 Authorize 返回，没有专门的规则文字。
	if r.Status != http.StatusForbidden {
		t.Fatalf("got %v, want 403", r)
	}

	ctx := context.Background()
	since := pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true}
	until := pgtype.Timestamptz{Time: now.Add(time.Minute), Valid: true}
	err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		slots, err := q.AISlotfillOutcomeSummary(ctx, dbgen.AISlotfillOutcomeSummaryParams{StoreID: s.Res.StoreID, Since: since, Until: until})
		if err != nil {
			return err
		}
		if len(slots) != 1 || slots[0].ToolName != "submit_fill" || slots[0].Calls != 5 || slots[0].DraftCount != 1 || slots[0].ChoiceCount != 1 || slots[0].MissingCount != 1 || slots[0].ErrorCount != 2 {
			t.Fatalf("slots = %+v", slots)
		}
		byTool, err := q.AIToolCallSummaryByTool(ctx, dbgen.AIToolCallSummaryByToolParams{StoreID: s.Res.StoreID, Since: since, Until: until})
		if err != nil {
			return err
		}
		if len(byTool) != 1 || byTool[0].ValidationErrors != 1 || byTool[0].PermissionErrors != 1 {
			t.Fatalf("byTool = %+v", byTool)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 6. 验证带 message_id 时记录下 conversation_id，且 called_at 等于业务时钟 env.Now。
	convID := uuid.New()
	msgID := uuid.New()
	if _, err := s.Pool.Exec(ctx, `INSERT INTO ai_conversations (id, tenant_id, store_id, staff_id, title, created_at, updated_at) VALUES ($1,$2,$3,$4,'开单对话',$5,$5)`,
		convID, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, `INSERT INTO ai_conversation_messages (id, tenant_id, store_id, conversation_id, role, content, choices, created_at) VALUES ($1,$2,$3,$4,'assistant','请选','[{"tool_call_id":"tc-1","op":"fill_order","slots":{},"fields":[]}]',$5)`,
		msgID, s.Res.TenantID, s.Res.StoreID, convID, now); err != nil {
		t.Fatal(err)
	}
	s.Call(t, s.Owner, "submit_fill", map[string]any{
		"op":           "fill_order",
		"message_id":   msgID,
		"tool_call_id": "tc-1",
		"slots": map[string]any{
			"customer": map[string]any{"text": "张先生"},
			"items":    []any{cutBy("剪发", "阿峰")},
		},
	}, 200)

	var recordedConv uuid.UUID
	var calledAt time.Time
	var channel, outcome string
	if err := s.Pool.QueryRow(ctx, `SELECT conversation_id, called_at, channel, outcome FROM ai_tool_calls WHERE store_id = $1 AND conversation_id = $2`, s.Res.StoreID, convID).
		Scan(&recordedConv, &calledAt, &channel, &outcome); err != nil {
		t.Fatalf("query recorded submit_fill row: %v", err)
	}
	if recordedConv != convID || !calledAt.Equal(now) || channel != ai.ToolChannelChat || outcome != ai.ToolOutcomeDraft {
		t.Fatalf("got conv=%s calledAt=%v channel=%s outcome=%s", recordedConv, calledAt, channel, outcome)
	}
}
