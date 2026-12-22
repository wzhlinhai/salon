package ai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestClassifyToolError(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		blocked bool
		want    string
	}{
		{"ok", nil, false, ai.ToolErrorNone},
		{"rule", ops.Rule("库存不足"), false, ai.ToolErrorRule},
		{"draft_required", ops.ErrDraftRequired, false, ai.ToolErrorRule},
		{"not_found", ops.ErrNotFound, false, ai.ToolErrorRule},
		{"unknown_op", ops.ErrUnknownOperation, false, ai.ToolErrorRule},
		{"validation", &ops.ToolError{Messages: []string{"缺少字段"}}, false, ai.ToolErrorValidation},
		{"forbidden", ops.ErrForbidden, false, ai.ToolErrorPermission},
		{"unauthenticated", ops.ErrUnauthenticated, false, ai.ToolErrorPermission},
		{"deadline", context.DeadlineExceeded, false, ai.ToolErrorTimeout},
		{"ai_timeout", ai.ErrTimeout, false, ai.ToolErrorTimeout},
		{"blocked", nil, true, ai.ToolErrorRule},
		{"internal", errors.New("boom"), false, ai.ToolErrorInternal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ai.ClassifyToolError(tc.err, tc.blocked); got != tc.want {
				t.Fatalf("ClassifyToolError(%v, %v) = %q, want %q", tc.err, tc.blocked, got, tc.want)
			}
		})
	}
}

func TestClassifyToolOutcome(t *testing.T) {
	cases := []struct {
		name    string
		tool    string
		raw     string
		err     error
		blocked bool
		hint    string
		want    string
	}{
		{"fill_drafted", "fill_order", `{"status":"drafted"}`, nil, false, "", ai.ToolOutcomeDraft},
		{"fill_direct", "fill_appointment", `{"status":"direct"}`, nil, false, "", ai.ToolOutcomeDirect},
		{"fill_choose", "fill_order", `{"status":"choose","fields":["customer"]}`, nil, false, "", ai.ToolOutcomeChoice},
		{"fill_missing", "fill_order", `{"status":"missing","ask":"缺项"}`, nil, false, "", ai.ToolOutcomeMissing},
		{"fill_conflict", "fill_appointment", `{"status":"conflict"}`, nil, false, "", ai.ToolOutcomeConflict},
		{"fill_error", "fill_order", `{"status":"drafted"}`, ops.Rule("失败"), false, "", ai.ToolOutcomeError},
		{"submit_fill_drafted", "submit_fill", `{"status":"drafted"}`, nil, false, "", ai.ToolOutcomeDraft},
		{"read_default", "list_items", `{"items":[]}`, nil, false, "", ai.ToolOutcomeRead},
		{"hint_direct", "rest_staff", `{}`, nil, false, ai.ToolOutcomeDirect, ai.ToolOutcomeDirect},
		{"hint_draft", "open_order", `{}`, nil, false, ai.ToolOutcomeDraft, ai.ToolOutcomeDraft},
		{"blocked", "open_order", ``, nil, true, ai.ToolOutcomeDraft, ai.ToolOutcomeError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ai.ClassifyToolOutcome(tc.tool, json.RawMessage(tc.raw), tc.err, tc.blocked, tc.hint); got != tc.want {
				t.Fatalf("ClassifyToolOutcome = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoopRecordsToolCallsAndSkipsCachedReplays(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, settings.Location)
	tenantID, storeID, convID := uuid.New(), uuid.New(), uuid.New()
	var events []ai.ToolCallEvent
	model := &scriptedModel{
		replies: []ai.Message{
			{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
				{ID: "c1", Name: "list_items", Arguments: `{}`},
				{ID: "c2", Name: "list_items", Arguments: `{}`}, // 模拟缓存回放：跳过记录
				{ID: "c3", Name: "fill_order", Arguments: `{"customer":{"text":"张先生"}}`},
				{ID: "c4", Name: "bad_tool", Arguments: `{}`},
				{ID: "c5", Name: "blocked_tool", Arguments: `{}`},
			}},
			{Role: ai.RoleAssistant, Content: "已完成"},
		},
	}
	loop := ai.Loop{
		Model:          model,
		Tools:          []ops.Tool{{Name: "list_items"}, {Name: "fill_order"}, {Name: "bad_tool"}, {Name: "blocked_tool"}},
		System:         ai.Message{Role: ai.RoleSystem, Content: "sys"},
		Meta:           ai.ModelCall{TenantID: tenantID, StoreID: storeID, RunKind: ai.RunKindChat, CalledAt: now},
		ConversationID: &convID,
		ToolChannel:    ai.ToolChannelChat,
		ToolRecord: ai.ToolCallRecorderFunc(func(_ context.Context, e ai.ToolCallEvent) {
			events = append(events, e)
		}),
		ToolSkipRecord: func(call ai.ToolCall) bool { return call.ID == "c2" },
		Execute: func(_ context.Context, call ai.ToolCall) (json.RawMessage, error) {
			switch call.Name {
			case "list_items":
				return json.RawMessage(`{"items":[]}`), nil
			case "fill_order":
				return json.RawMessage(`{"status":"choose","fields":["customer"]}`), nil
			case "bad_tool":
				return nil, &ops.ToolError{Messages: []string{"参数不对"}}
			default:
				return nil, ops.ErrUnknownOperation
			}
		},
		Hooks: ai.Hooks{
			BeforeTool: func(_ context.Context, call ai.ToolCall) (string, bool) {
				if call.ID == "c2" {
					return `{"items":[]}`, false
				}
				if call.Name == "blocked_tool" {
					return "达到起草上限", false
				}
				return "", false
			},
		},
	}
	if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "开单"}}); err != nil {
		t.Fatalf("loop.Run error: %v", err)
	}
	if len(events) != 4 {
		t.Fatalf("recorded events = %d, want 4: %+v", len(events), events)
	}
	if events[0].ToolName != "list_items" || !events[0].OK || events[0].Outcome != ai.ToolOutcomeRead || events[0].ErrorKind != ai.ToolErrorNone {
		t.Fatalf("event[0] = %+v", events[0])
	}
	if events[0].ConversationID == nil || *events[0].ConversationID != convID || !events[0].CalledAt.Equal(now) {
		t.Fatalf("event[0] metadata = %+v", events[0])
	}
	if events[1].ToolName != "fill_order" || !events[1].OK || events[1].Outcome != ai.ToolOutcomeChoice || events[1].ErrorKind != ai.ToolErrorNone {
		t.Fatalf("event[1] = %+v", events[1])
	}
	if events[2].ToolName != "bad_tool" || events[2].OK || events[2].Outcome != ai.ToolOutcomeError || events[2].ErrorKind != ai.ToolErrorValidation {
		t.Fatalf("event[2] = %+v", events[2])
	}
	if events[3].ToolName != "blocked_tool" || events[3].OK || events[3].Outcome != ai.ToolOutcomeError || events[3].ErrorKind != ai.ToolErrorRule {
		t.Fatalf("event[3] = %+v", events[3])
	}
}

func TestLoopFoldsUnknownModelChosenToolNamesIntoOther(t *testing.T) {
	var events []ai.ToolCallEvent
	model := &scriptedModel{replies: []ai.Message{
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "made_up_one", Arguments: `{}`}, {ID: "c2", Name: "made_up_two", Arguments: `{}`}}},
		{Role: ai.RoleAssistant, Content: "完成"},
	}}
	loop := ai.Loop{
		Model:      model,
		Tools:      []ops.Tool{{Name: "list_items"}},
		System:     ai.Message{Role: ai.RoleSystem, Content: "sys"},
		Meta:       ai.ModelCall{TenantID: uuid.New(), StoreID: uuid.New(), RunKind: ai.RunKindChat, CalledAt: time.Now()},
		ToolRecord: ai.ToolCallRecorderFunc(func(_ context.Context, e ai.ToolCallEvent) { events = append(events, e) }),
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) {
			return nil, ops.ErrUnknownOperation
		},
	}
	if _, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "试试"}}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].ToolName != "other" || events[1].ToolName != "other" {
		t.Fatalf("unknown model-chosen tool names must fold into other: %+v", events)
	}
}

func TestTxToolCallRecorderFailureDoesNotFailToolExecution(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	logger := slog.New(slog.NewTextHandler(&syncLogWriter{mu: &mu, buf: &buf}, nil))
	rec := ai.NewTxToolCallRecorder(func(context.Context, func(q *dbgen.Queries) error) error {
		return errors.New("db temporarily down")
	}, logger)
	model := &scriptedModel{
		replies: []ai.Message{
			{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "list_items", Arguments: `{}`}}},
			{Role: ai.RoleAssistant, Content: "正常回答"},
		},
	}
	loop := ai.Loop{
		Model:      model,
		System:     ai.Message{Role: ai.RoleSystem, Content: "sys"},
		Meta:       ai.ModelCall{TenantID: uuid.New(), StoreID: uuid.New(), RunKind: ai.RunKindChat, CalledAt: time.Date(2026, 12, 10, 14, 0, 0, 0, settings.Location)},
		ToolRecord: rec,
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) {
			return json.RawMessage(`{"items":[]}`), nil
		},
	}
	history, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "看看项目"}})
	if err != nil {
		t.Fatalf("loop.Run must succeed even when telemetry insert fails: %v", err)
	}
	if last := history[len(history)-1].Content; last != "正常回答" {
		t.Fatalf("last reply = %q, want 正常回答", last)
	}
	mu.Lock()
	logged := buf.String()
	mu.Unlock()
	if !strings.Contains(logged, "record tool call failed") {
		t.Fatalf("expected telemetry failure log, got %q", logged)
	}
}

type syncLogWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *syncLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func TestAIToolCallsDBIsolationAppendOnlyAndAggregations(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, settings.Location)
	rec := ai.NewDBToolCallRecorder(shop.Pool, slog.New(slog.DiscardHandler))

	// 创建第二个租户，验证行级安全隔离。
	otherTenant, otherStore := dbtest.NewTenant(t, shop.Pool, "别家租户")

	convID := uuid.New()
	events := []ai.ToolCallEvent{
		{TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, CalledAt: now, RunKind: ai.RunKindChat, ConversationID: &convID, ToolName: "fill_order", Channel: ai.ToolChannelChat, OK: true, ErrorKind: ai.ToolErrorNone, Latency: 25 * time.Millisecond, Outcome: ai.ToolOutcomeDraft},
		{TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, CalledAt: now.Add(time.Minute), RunKind: ai.RunKindChat, ConversationID: &convID, ToolName: "fill_order", Channel: ai.ToolChannelChat, OK: true, ErrorKind: ai.ToolErrorNone, Latency: 55 * time.Millisecond, Outcome: ai.ToolOutcomeChoice},
		{TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, CalledAt: now.Add(2 * time.Minute), RunKind: ai.RunKindChat, ConversationID: &convID, ToolName: "fill_order", Channel: ai.ToolChannelChat, OK: false, ErrorKind: ai.ToolErrorRule, Latency: 15 * time.Millisecond, Outcome: ai.ToolOutcomeError},
		{TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, CalledAt: now.Add(3 * time.Minute), RunKind: ai.RunKindChat, ConversationID: &convID, ToolName: "list_items", Channel: ai.ToolChannelChat, OK: true, ErrorKind: ai.ToolErrorNone, Latency: 10 * time.Millisecond, Outcome: ai.ToolOutcomeRead},
		{TenantID: otherTenant, StoreID: otherStore, CalledAt: now, RunKind: ai.RunKindChat, ToolName: "fill_order", Channel: ai.ToolChannelChat, OK: true, ErrorKind: ai.ToolErrorNone, Latency: 99 * time.Millisecond, Outcome: ai.ToolOutcomeDraft},
	}
	for _, ev := range events {
		rec.RecordToolCall(ctx, ev)
	}

	since := pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true}
	until := pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}

	// 验证聚合查询只看到本租户本店的数据。
	err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		byTool, err := q.AIToolCallSummaryByTool(ctx, dbgen.AIToolCallSummaryByToolParams{StoreID: shop.Res.StoreID, Since: since, Until: until})
		if err != nil {
			return err
		}
		if len(byTool) != 2 || byTool[0].ToolName != "fill_order" || byTool[0].Calls != 3 || byTool[0].OkCalls != 2 || byTool[0].ErrorCalls != 1 || byTool[0].RuleErrors != 1 {
			t.Fatalf("byTool = %+v", byTool)
		}
		slots, err := q.AISlotfillOutcomeSummary(ctx, dbgen.AISlotfillOutcomeSummaryParams{StoreID: shop.Res.StoreID, Since: since, Until: until})
		if err != nil {
			return err
		}
		if len(slots) != 1 || slots[0].ToolName != "fill_order" || slots[0].DraftCount != 1 || slots[0].ChoiceCount != 1 || slots[0].ErrorCount != 1 {
			t.Fatalf("slots = %+v", slots)
		}
		overview, err := q.AIToolCallOverview(ctx, dbgen.AIToolCallOverviewParams{StoreID: shop.Res.StoreID, Since: since, Until: until})
		if err != nil {
			return err
		}
		if overview.TotalCalls != 4 || overview.OkCalls != 3 || overview.ErrorCalls != 1 || overview.DraftCalls != 1 || overview.ChoiceCalls != 1 || overview.ReadCalls != 1 {
			t.Fatalf("overview = %+v", overview)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 验证 salon_app 不能改已写的调用记录；迁移 00122 起可以删（留存清理要用），但只删得到本租户的行。
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	if _, err := tx.Exec(ctx, `UPDATE ai_tool_calls SET ok = false WHERE store_id = $1`, shop.Res.StoreID); err == nil {
		t.Fatal("salon_app must not have UPDATE permission on ai_tool_calls")
	}
	tx2 := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	if tag, err := tx2.Exec(ctx, `DELETE FROM ai_tool_calls WHERE store_id <> $1`, shop.Res.StoreID); err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("delete other tenants' ai_tool_calls = %d rows, %v; want 0 rows, nil", tag.RowsAffected(), err)
	}
	if tag, err := tx2.Exec(ctx, `DELETE FROM ai_tool_calls WHERE store_id = $1`, shop.Res.StoreID); err != nil || tag.RowsAffected() != 4 {
		t.Fatalf("delete own ai_tool_calls = %d rows, %v; want 4 rows, nil", tag.RowsAffected(), err)
	}
	// 成功的删除占着表锁，先回滚，下面的迁移回滚才拿得到表。
	if err := tx2.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// 验证迁移 00112 可干净回滚。
	dbtest.MigrateDownTo(t, shop.Pool, 111)
	if _, err := shop.Pool.Exec(ctx, `SELECT 1 FROM ai_tool_calls`); err == nil {
		t.Fatal("ai_tool_calls must be dropped after migrating down to 111")
	}
}
