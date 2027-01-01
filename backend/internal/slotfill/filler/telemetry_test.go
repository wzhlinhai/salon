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

	for _, name := range []string{"张先生", "王姐", "不存在的顾客"} {
		s.Call(t, s.Owner, "submit_fill", s.orderArgs(s.Owner, name), 200)
	}
	// 重跑时的槽位校验失败也要记录。
	bad := s.saved(s.Owner, map[string]any{"op": "fill_order", "tool_call_id": "tc", "fields": []any{}, "payload": map[string]any{"customer": ref("张先生"), "new_customer": map[string]any{"name": "李先生"}}}, map[string]string{})
	if r := s.HTTPWithToken(t, s.Owner, "submit_fill", bad); r.Status != 422 || !strings.Contains(r.Detail(), "只填一个") {
		t.Fatal(r)
	}
	_, assistant := s.Hire("小周", "005", "telemetry-assistant", s.Role("助理"))
	if r := s.HTTPWithToken(t, assistant, "submit_fill", s.orderArgs(assistant, "张先生")); r.Status != http.StatusForbidden || r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	ctx := context.Background()
	since := pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true}
	until := pgtype.Timestamptz{Time: now.Add(time.Minute), Valid: true}
	err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		slots, err := q.AISlotfillOutcomeSummary(ctx, dbgen.AISlotfillOutcomeSummaryParams{StoreID: s.Res.StoreID, Since: since, Until: until})
		if err != nil {
			return err
		}
		// 员工点选后的 submit_fill 不进填槽命中率口径；结果分类直接看遥测表。
		if len(slots) != 0 {
			t.Fatalf("slots = %+v, want submit_fill excluded", slots)
		}
		var calls, draft, choice, missing, failed int
		if err := s.Pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE outcome='draft'), count(*) FILTER (WHERE outcome='choice'),
			count(*) FILTER (WHERE outcome='missing'), count(*) FILTER (WHERE outcome='error')
			FROM ai_tool_calls WHERE store_id = $1 AND tool_name = 'submit_fill'`, s.Res.StoreID).Scan(&calls, &draft, &choice, &missing, &failed); err != nil {
			return err
		}
		if calls != 5 || draft != 1 || choice != 1 || missing != 1 || failed != 2 {
			t.Fatalf("submit_fill calls=%d draft=%d choice=%d missing=%d error=%d", calls, draft, choice, missing, failed)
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

	args := s.orderArgs(s.Owner, "张先生")
	var convID uuid.UUID
	if err := s.Pool.QueryRow(ctx, "SELECT conversation_id FROM ai_conversation_messages WHERE id=$1", args["message_id"]).Scan(&convID); err != nil {
		t.Fatal(err)
	}
	s.Call(t, s.Owner, "submit_fill", args, 200)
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
