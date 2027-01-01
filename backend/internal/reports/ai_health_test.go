package reports_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

func i32p(v int32) *int32 { return &v }

func TestGetAIHealthMetricsAccessAndValidation(t *testing.T) {
	f := open(t)
	owner := f.MustCaller(f.Owner)

	// 缺少 report.view 权限时返回 403 且带明确 detail。
	denied := owner
	denied.Permissions = map[ops.Permission]ops.Grant{}
	for key, grant := range owner.Permissions {
		if string(key) != "report.view" {
			denied.Permissions[key] = grant
		}
	}
	got := f.HTTP(t, &denied, "get_ai_health_metrics", map[string]any{})
	if got.Status != 403 || got.Detail() != "permission denied" {
		t.Fatalf("denied status=%d detail=%q, want 403 permission denied", got.Status, got.Detail())
	}

	// days 超出 1..90 范围时返回 409 且断言精确提示文字。
	for _, badDays := range []int{0, -3, 91} {
		resp := f.HTTP(t, &owner, "get_ai_health_metrics", map[string]any{"days": badDays})
		if resp.Status != 409 || resp.Detail() != "统计天数必须在 1 到 90 天之间" {
			t.Fatalf("days=%d got %d %q, want 409 统计天数必须在 1 到 90 天之间", badDays, resp.Status, resp.Detail())
		}
	}

	// AI 通道（AINone）不可调用。
	for _, ch := range f.Channels() {
		if ch.Name == "http" {
			continue
		}
		res := ch.Call(t, owner, "get_ai_health_metrics", map[string]any{})
		if res.Status == 200 {
			t.Fatalf("channel %s should not expose AINone op get_ai_health_metrics", ch.Name)
		}
	}
}

func TestGetAIHealthMetricsAggregatesAndZeroPII(t *testing.T) {
	f := open(t)
	prices, err := aiusage.ParsePrices("deepseek-flash=1,0.1,2")
	if err != nil {
		t.Fatal(err)
	}
	f.SetAIPrices(prices)

	now := usageAt("2026-11-10", 15, 0)
	f.SetNow(now)
	f.setting("ai_daily_cost_limit_yuan", 10)

	// 造一条含真实姓名与手机号的顾客记录，确保健康指标接口绝不泄漏 PII。
	const secretName = "隐私测试顾客王小红"
	const secretPhone = "13912349876"
	_ = f.customer(secretName, secretPhone, nil)

	storeID := f.Res.StoreID
	tenantID := f.Res.TenantID
	ownerID := f.Res.OwnerID

	// 1. 草稿：1 confirmed, 1 confirmed_modified, 1 rejected, 1 expired, 1 pending -> total=5
	f.insertDraft(storeID, "open_order", "confirmed", "2026-11-10", now.Add(time.Hour))
	f.insertDraft(storeID, "open_order", "confirmed_modified", "2026-11-09", now.Add(time.Hour))
	f.insertDraft(storeID, "add_order_item", "rejected", "2026-11-08", now.Add(time.Hour))
	f.insertDraft(storeID, "add_order_item", "pending", "2026-11-08", now.Add(-time.Minute)) // 懒过期算 expired
	f.insertDraft(storeID, "checkout_order", "pending", "2026-11-10", now.Add(time.Hour))

	// 2. 直接执行（3 次，其中 1 次已撤回）
	tx := dbtest.AppTx(t, f.Pool, tenantID)
	for i := range 3 {
		var undoneAt any
		var undoneBy any
		if i == 0 {
			undoneAt = now.Add(-5 * time.Minute)
			undoneBy = ownerID
		}
		dbtest.Exec(t, tx, `INSERT INTO ai_direct_actions
			(tenant_id, store_id, staff_id, operation, input, output, inverse_operation, inverse_params, summary, verdict, business_day, executed_at, undone_at, undone_by)
			VALUES ($1,$2,$3,'create_appointment','{}','{}','cancel_appointment','{}','摘要','{}','2026-11-10',$4,$5,$6)`,
			tenantID, storeID, ownerID, now.Add(-time.Duration(10+i)*time.Minute), undoneAt, undoneBy)
	}

	// 3. ai_tool_calls：填槽 5 次（1 direct, 2 draft, 1 choice, 1 missing -> one_shot_rate = 3/5 = 0.6）+ 常规工具调用
	insertTool := func(name string, ok bool, errKind string, latencyMs int, outcome string) {
		dbtest.Exec(t, tx, `INSERT INTO ai_tool_calls
			(tenant_id, store_id, called_at, run_kind, tool_name, channel, ok, error_kind, latency_ms, outcome)
			VALUES ($1,$2,$3,'chat',$4,'ai_chat',$5,$6,$7,$8)`,
			tenantID, storeID, now.Add(-20*time.Minute), name, ok, errKind, latencyMs, outcome)
	}
	insertTool("fill_order", true, ai.ToolErrorNone, 40, ai.ToolOutcomeDirect)
	insertTool("fill_order", true, ai.ToolErrorNone, 60, ai.ToolOutcomeDraft)
	insertTool("fill_order", true, ai.ToolErrorNone, 80, ai.ToolOutcomeChoice)
	insertTool("fill_appointment", true, ai.ToolErrorNone, 50, ai.ToolOutcomeDraft)
	insertTool("fill_appointment", true, ai.ToolErrorNone, 100, ai.ToolOutcomeMissing)
	insertTool("get_customer", true, ai.ToolErrorNone, 20, ai.ToolOutcomeRead)
	insertTool("get_customer", false, ai.ToolErrorRule, 30, ai.ToolOutcomeError)
	insertTool("get_customer", false, ai.ToolErrorPermission, 40, ai.ToolOutcomeError)

	// 4. 主动引擎：inbox、session、events（1 done, 1 pending, 1 failed + 1 告警事件不计入 events_total）、run_ends（2 ok, 1 failed）、outbox（2 sent 其中 1 read）
	var inboxID, sessionID uuid.UUID
	if err := tx.QueryRow(context.Background(),
		`INSERT INTO ai_inboxes (tenant_id, store_id, staff_id, created_at) VALUES ($1,$2,NULL,$3) RETURNING id`,
		tenantID, storeID, now.Add(-2*time.Hour)).Scan(&inboxID); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(context.Background(),
		`INSERT INTO ai_sessions (tenant_id, store_id, inbox_id, status, messages, created_at, updated_at) VALUES ($1,$2,$3,'active','[]',$4,$4) RETURNING id`,
		tenantID, storeID, inboxID, now.Add(-2*time.Hour)).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	dbtest.Exec(t, tx, `INSERT INTO ai_inbox_events (tenant_id, store_id, inbox_id, kind, source_key, status, payload, not_before, created_at)
		VALUES ($1,$2,$3,'coupon_redeemed','ev-done','done','{}'::jsonb,$4,$4),
		       ($1,$2,$3,'coupon_redeemed','ev-pending','pending','{}'::jsonb,$4,$4),
		       ($1,$2,$3,'coupon_redeemed','ev-failed','failed','{}'::jsonb,$4,$4),
		       ($1,$2,$3,'periodic_due','ev-alert','done','{"periodic_key":"ai_alert_check"}'::jsonb,$4,$4)`,
		tenantID, storeID, inboxID, now.Add(-time.Hour))
	dbtest.Exec(t, tx, `INSERT INTO ai_run_ends (tenant_id, store_id, inbox_id, session_id, end_reason, ended_at)
		VALUES ($1,$2,$3,$4,'natural',$5),
		       ($1,$2,$3,$4,'wrap_up_time',$5),
		       ($1,$2,$3,$4,'failed',$5)`,
		tenantID, storeID, inboxID, sessionID, now.Add(-30*time.Minute))
	dbtest.Exec(t, tx, `INSERT INTO ai_outbox (tenant_id, store_id, recipient_id, tier, subject_kind, subject_id, body, status, queued_at, sent_at, read_at)
		VALUES ($1,$2,$3,'now','appointment',$4,'提醒一','sent',$5,$5,$5),
		       ($1,$2,$3,'now','appointment',$4,'提醒二','sent',$5,$5,NULL)`,
		tenantID, storeID, ownerID, uuid.New(), now.Add(-15*time.Minute))

	// 5. 活跃告警（1 active, 1 inactive）与在线抽样质量（2026-11-09 1 条 judged+loop，2026-11-10 1 条 judged + 1 条 skipped）
	dbtest.Exec(t, tx, `INSERT INTO ai_alert_states (tenant_id, store_id, metric, active, episode, changed_at)
		VALUES ($1,$2,'slotfill_hit_rate',true,2,$3),
		       ($1,$2,'spend_80',false,1,$3)`,
		tenantID, storeID, now.Add(-10*time.Minute))
	dbtest.Exec(t, tx, `INSERT INTO ai_online_evals
		(tenant_id, store_id, business_date, trace_id, source, sample_rate, step_count, tool_error_count, loop_detected, context_utilization_pct, faithfulness, answer_relevancy, judge_model, judge_status, created_at)
		VALUES ($1,$2,'2026-11-09','tr-1','chat',0.10,3,1,true,30.0,0.80,0.90,'deepseek-flash','ok',$3),
		       ($1,$2,'2026-11-10','tr-2','chat',0.10,2,0,false,15.0,1.00,0.80,'deepseek-flash','ok',$3),
		       ($1,$2,'2026-11-10','tr-3','store_run',0.10,1,0,false,15.0,NULL,NULL,'','skipped',$3)`,
		tenantID, storeID, now.Add(-10*time.Minute))
	dbtest.Commit(t, tx)

	// 6. 对话轮次延迟与模型调用费用
	f.insertTurn(storeID, now.Add(-40*time.Minute), i32p(200), 1000, 1, true)
	f.insertTurn(storeID, now.Add(-35*time.Minute), i32p(400), 2000, 2, true)
	f.insertTurn(storeID, now.Add(-30*time.Minute), i32p(600), 3000, 2, true)
	f.insertTurn(storeID, now.Add(-25*time.Minute), nil, 500, 1, false)

	// 模型调用：1_000_000 input（其中 500_000 cached）+ 500_000 output ->
	// 费用 = 0.5*1 + 0.5*0.1 + 0.5*2 = 1.55 元，占 10 元上限 15.5%
	txCall := dbtest.AppTx(t, f.Pool, tenantID)
	dbtest.Exec(t, txCall, `INSERT INTO ai_model_calls (tenant_id, store_id, called_at, model, run_kind, input_tokens, cached_input_tokens, output_tokens, latency_ms, ok)
		VALUES ($1,$2,$3,'deepseek-flash','chat',1000000,500000,500000,300,true)`,
		tenantID, storeID, now.Add(-10*time.Minute))
	dbtest.Commit(t, txCall)

	// 调用 get_ai_health_metrics（省略 days -> 默认 7 天）
	owner := f.MustCaller(f.Owner)
	resp := f.HTTP(t, &owner, "get_ai_health_metrics", map[string]any{})
	if resp.Status != 200 {
		t.Fatalf("status = %d body = %v", resp.Status, resp.Body)
	}
	rawBytes, err := json.Marshal(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	// 零隐私校验：响应体绝不能含顾客姓名和手机号。
	rawStr := string(rawBytes)
	if strings.Contains(rawStr, secretName) || strings.Contains(rawStr, secretPhone) {
		t.Fatalf("get_ai_health_metrics leaked PII:\n%s", rawStr)
	}

	var got struct {
		Days      int    `json:"days"`
		From      string `json:"from"`
		To        string `json:"to"`
		Execution struct {
			ChatTurns               int64 `json:"chat_turns"`
			DraftsTotal             int64 `json:"drafts_total"`
			DraftsConfirmed         int64 `json:"drafts_confirmed"`
			DraftsConfirmedModified int64 `json:"drafts_confirmed_modified"`
			DraftsRejected          int64 `json:"drafts_rejected"`
			DraftsExpired           int64 `json:"drafts_expired"`
			DirectActions           int64 `json:"direct_actions"`
			DirectUndone            int64 `json:"direct_undone"`
		} `json:"execution"`
		Slotfill struct {
			Total       int64   `json:"total"`
			Direct      int64   `json:"direct"`
			Draft       int64   `json:"draft"`
			Choice      int64   `json:"choice"`
			Missing     int64   `json:"missing"`
			Conflict    int64   `json:"conflict"`
			Error       int64   `json:"error"`
			OneShotRate float64 `json:"one_shot_rate"`
		} `json:"slotfill"`
		Tools []struct {
			ToolName   string           `json:"tool_name"`
			Calls      int64            `json:"calls"`
			OKCount    int64            `json:"ok_count"`
			ErrorCount int64            `json:"error_count"`
			P50Ms      int64            `json:"p50_ms"`
			P95Ms      int64            `json:"p95_ms"`
			ErrorKinds map[string]int64 `json:"error_kinds"`
		} `json:"tools"`
		Proactive struct {
			EventsTotal      int64 `json:"events_total"`
			RunsSucceeded    int64 `json:"runs_succeeded"`
			RunsFailed       int64 `json:"runs_failed"`
			RemindersSent    int64 `json:"reminders_sent"`
			RemindersActed   int64 `json:"reminders_acted"`
			BacklogPending   int64 `json:"backlog_pending"`
			DeadLetterFailed int64 `json:"dead_letter_failed"`
		} `json:"proactive"`
		LatencyAndCost struct {
			FirstReplyP50Ms    int64   `json:"first_reply_p50_ms"`
			FirstReplyP90Ms    int64   `json:"first_reply_p90_ms"`
			FirstReplyP95Ms    int64   `json:"first_reply_p95_ms"`
			TotalP50Ms         int64   `json:"total_p50_ms"`
			TotalP95Ms         int64   `json:"total_p95_ms"`
			InputTokens        int64   `json:"input_tokens"`
			CacheHitTokens     int64   `json:"cache_hit_tokens"`
			OutputTokens       int64   `json:"output_tokens"`
			CacheHitRate       float64 `json:"cache_hit_rate"`
			EstimatedCostYuan  float64 `json:"estimated_cost_yuan"`
			DailyBudgetUsedPct float64 `json:"daily_budget_used_pct"`
		} `json:"latency_and_cost"`
		OnlineQuality struct {
			SampledTurns             int64    `json:"sampled_turns"`
			JudgedTurns              int64    `json:"judged_turns"`
			AvgFaithfulness          *float64 `json:"avg_faithfulness"`
			AvgRelevancy             *float64 `json:"avg_relevancy"`
			LoopRate                 float64  `json:"loop_rate"`
			AvgContextUtilizationPct float64  `json:"avg_context_utilization_pct"`
			DailyTrend               []struct {
				Date                     string   `json:"date"`
				SampledTurns             int64    `json:"sampled_turns"`
				JudgedTurns              int64    `json:"judged_turns"`
				AvgFaithfulness          *float64 `json:"avg_faithfulness"`
				AvgRelevancy             *float64 `json:"avg_relevancy"`
				LoopRate                 float64  `json:"loop_rate"`
				AvgContextUtilizationPct float64  `json:"avg_context_utilization_pct"`
			} `json:"daily_trend"`
		} `json:"online_quality"`
		ActiveAlerts []struct {
			Kind        string    `json:"kind"`
			TriggeredAt time.Time `json:"triggered_at"`
			Detail      string    `json:"detail"`
		} `json:"active_alerts"`
	}
	if err := json.Unmarshal(rawBytes, &got); err != nil {
		t.Fatal(err)
	}

	if got.Days != 7 || got.From != "2026-11-04" || got.To != "2026-11-10" {
		t.Fatalf("range = %d %s..%s, want 7 2026-11-04..2026-11-10", got.Days, got.From, got.To)
	}
	if got.Execution.ChatTurns != 4 || got.Execution.DraftsTotal != 5 || got.Execution.DraftsConfirmed != 1 ||
		got.Execution.DraftsConfirmedModified != 1 || got.Execution.DraftsRejected != 1 || got.Execution.DraftsExpired != 1 ||
		got.Execution.DirectActions != 3 || got.Execution.DirectUndone != 1 {
		t.Fatalf("execution = %+v", got.Execution)
	}
	if got.Slotfill.Total != 5 || got.Slotfill.Direct != 1 || got.Slotfill.Draft != 2 || got.Slotfill.Choice != 1 ||
		got.Slotfill.Missing != 1 || math.Abs(got.Slotfill.OneShotRate-0.6) > 1e-6 {
		t.Fatalf("slotfill = %+v", got.Slotfill)
	}
	if len(got.Tools) != 3 {
		t.Fatalf("tools len = %d, want 3: %+v", len(got.Tools), got.Tools)
	}
	foundGetCust := false
	for _, tl := range got.Tools {
		if tl.ToolName == "get_customer" {
			foundGetCust = true
			if tl.Calls != 3 || tl.OKCount != 1 || tl.ErrorCount != 2 || tl.ErrorKinds["rule"] != 1 || tl.ErrorKinds["permission"] != 1 {
				t.Fatalf("get_customer tool = %+v", tl)
			}
		}
	}
	if !foundGetCust {
		t.Fatalf("get_customer not found in tools: %+v", got.Tools)
	}
	if got.Proactive.EventsTotal != 3 || got.Proactive.RunsSucceeded != 2 || got.Proactive.RunsFailed != 1 ||
		got.Proactive.RemindersSent != 2 || got.Proactive.RemindersActed != 1 || got.Proactive.BacklogPending != 1 || got.Proactive.DeadLetterFailed != 1 {
		t.Fatalf("proactive = %+v", got.Proactive)
	}
	if got.LatencyAndCost.FirstReplyP50Ms != 400 || got.LatencyAndCost.FirstReplyP95Ms <= 0 ||
		got.LatencyAndCost.TotalP50Ms != 2000 || got.LatencyAndCost.TotalP95Ms <= 0 ||
		got.LatencyAndCost.InputTokens != 1000000 || got.LatencyAndCost.CacheHitTokens != 500000 || got.LatencyAndCost.OutputTokens != 500000 ||
		math.Abs(got.LatencyAndCost.CacheHitRate-0.5) > 1e-6 ||
		math.Abs(got.LatencyAndCost.EstimatedCostYuan-1.55) > 1e-6 ||
		math.Abs(got.LatencyAndCost.DailyBudgetUsedPct-15.5) > 1e-6 {
		t.Fatalf("latency_and_cost = %+v", got.LatencyAndCost)
	}
	if len(got.ActiveAlerts) != 1 || got.ActiveAlerts[0].Kind != "slotfill_hit_rate" || got.ActiveAlerts[0].Detail == "" {
		t.Fatalf("active_alerts = %+v", got.ActiveAlerts)
	}
	if got.OnlineQuality.SampledTurns != 3 || got.OnlineQuality.JudgedTurns != 2 ||
		got.OnlineQuality.AvgFaithfulness == nil || math.Abs(*got.OnlineQuality.AvgFaithfulness-0.9) > 1e-4 ||
		got.OnlineQuality.AvgRelevancy == nil || math.Abs(*got.OnlineQuality.AvgRelevancy-0.85) > 1e-4 ||
		math.Abs(got.OnlineQuality.LoopRate-0.3333) > 1e-3 ||
		math.Abs(got.OnlineQuality.AvgContextUtilizationPct-20.0) > 1e-2 ||
		len(got.OnlineQuality.DailyTrend) != 2 ||
		got.OnlineQuality.DailyTrend[0].Date != "2026-11-09" || got.OnlineQuality.DailyTrend[1].Date != "2026-11-10" {
		t.Fatalf("online_quality = %+v", got.OnlineQuality)
	}
}

func TestGetAIHealthMetricsTenantAndStoreIsolation(t *testing.T) {
	f := open(t)
	now := usageAt("2026-11-10", 15, 0)
	f.SetNow(now)

	// 在另一个租户造一批数据，确保本店调用 get_ai_health_metrics 完全看不到。
	otherTenant, err := staff.Bootstrap(context.Background(), f.Pool, staff.BootstrapInput{
		TenantName: "他租户", StoreName: "他租户门店", OwnerName: "他老板", OwnerNumber: "001", OwnerAccount: "other-boss-health", OwnerPassword: "password123",
	})
	if err != nil {
		t.Fatal(err)
	}
	txOther := dbtest.AppTx(t, f.Pool, otherTenant.TenantID)
	dbtest.Exec(t, txOther, `INSERT INTO ai_tool_calls (tenant_id, store_id, called_at, run_kind, tool_name, channel, ok, error_kind, latency_ms, outcome)
		VALUES ($1,$2,$3,'chat','fill_order','ai_chat',true,'none',50,'draft')`,
		otherTenant.TenantID, otherTenant.StoreID, now.Add(-10*time.Minute))
	dbtest.Exec(t, txOther, `INSERT INTO ai_direct_actions (tenant_id, store_id, staff_id, operation, input, output, inverse_operation, inverse_params, summary, verdict, business_day, executed_at)
		VALUES ($1,$2,$3,'create_appointment','{}','{}','cancel_appointment','{}','他租户摘要','{}','2026-11-10',$4)`,
		otherTenant.TenantID, otherTenant.StoreID, otherTenant.OwnerID, now.Add(-10*time.Minute))
	dbtest.Exec(t, txOther, `INSERT INTO ai_alert_states (tenant_id, store_id, metric, active, episode, changed_at)
		VALUES ($1,$2,'failed_events',true,1,$3)`,
		otherTenant.TenantID, otherTenant.StoreID, now.Add(-10*time.Minute))
	dbtest.Exec(t, txOther, `INSERT INTO ai_online_evals
		(tenant_id, store_id, business_date, trace_id, source, sample_rate, step_count, tool_error_count, loop_detected, context_utilization_pct, faithfulness, answer_relevancy, judge_model, judge_status, created_at)
		VALUES ($1,$2,'2026-11-10','tr-other','chat',0.10,2,0,true,50.0,0.50,0.50,'deepseek-flash','ok',$3)`,
		otherTenant.TenantID, otherTenant.StoreID, now.Add(-10*time.Minute))
	dbtest.Commit(t, txOther)

	// 在同租户下再造另一家门店并插入数据，确保同租户跨店也严格隔离。
	txStoreB := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	var storeB uuid.UUID
	if err := txStoreB.QueryRow(context.Background(),
		`INSERT INTO stores (tenant_id, name, created_at) VALUES ($1, '二店', $2) RETURNING id`,
		f.Res.TenantID, now.AddDate(-1, 0, 0)).Scan(&storeB); err != nil {
		t.Fatal(err)
	}
	dbtest.Exec(t, txStoreB, `INSERT INTO ai_tool_calls (tenant_id, store_id, called_at, run_kind, tool_name, channel, ok, error_kind, latency_ms, outcome)
		VALUES ($1,$2,$3,'chat','fill_appointment','ai_chat',true,'none',50,'direct')`,
		f.Res.TenantID, storeB, now.Add(-10*time.Minute))
	dbtest.Exec(t, txStoreB, `INSERT INTO ai_direct_actions (tenant_id, store_id, staff_id, operation, input, output, inverse_operation, inverse_params, summary, verdict, business_day, executed_at)
		VALUES ($1,$2,$3,'create_appointment','{}','{}','cancel_appointment','{}','二店摘要','{}','2026-11-10',$4)`,
		f.Res.TenantID, storeB, f.Res.OwnerID, now.Add(-10*time.Minute))
	dbtest.Exec(t, txStoreB, `INSERT INTO ai_online_evals
		(tenant_id, store_id, business_date, trace_id, source, sample_rate, step_count, tool_error_count, loop_detected, context_utilization_pct, faithfulness, answer_relevancy, judge_model, judge_status, created_at)
		VALUES ($1,$2,'2026-11-10','tr-storeb','chat',0.10,2,0,true,40.0,0.60,0.60,'deepseek-flash','ok',$3)`,
		f.Res.TenantID, storeB, now.Add(-10*time.Minute))
	dbtest.Commit(t, txStoreB)

	owner := f.MustCaller(f.Owner)
	resp := f.HTTP(t, &owner, "get_ai_health_metrics", map[string]any{"days": 7})
	if resp.Status != 200 {
		t.Fatalf("status = %d body = %v", resp.Status, resp.Body)
	}
	rawResp, err := json.Marshal(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Execution struct {
			DirectActions int64 `json:"direct_actions"`
		} `json:"execution"`
		Slotfill struct {
			Total int64 `json:"total"`
		} `json:"slotfill"`
		Tools         []map[string]any `json:"tools"`
		OnlineQuality struct {
			SampledTurns int64            `json:"sampled_turns"`
			DailyTrend   []map[string]any `json:"daily_trend"`
		} `json:"online_quality"`
		ActiveAlerts []map[string]any `json:"active_alerts"`
	}
	if err := json.Unmarshal(rawResp, &got); err != nil {
		t.Fatal(err)
	}
	if got.Execution.DirectActions != 0 || got.Slotfill.Total != 0 || len(got.Tools) != 0 ||
		len(got.ActiveAlerts) != 0 || got.OnlineQuality.SampledTurns != 0 || len(got.OnlineQuality.DailyTrend) != 0 {
		t.Fatalf("other tenant/store data leaked into store A: %+v", got)
	}

	// 验证 Top-20 工具截断：写入 25 个不同工具时最多返回 20 条。
	txMany := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	for i := range 25 {
		dbtest.Exec(t, txMany, `INSERT INTO ai_tool_calls (tenant_id, store_id, called_at, run_kind, tool_name, channel, ok, error_kind, latency_ms, outcome)
			VALUES ($1,$2,$3,'chat',$4,'ai_chat',true,'none',10,'read')`,
			f.Res.TenantID, f.Res.StoreID, now.Add(-5*time.Minute), fmt.Sprintf("tool_%02d", i))
	}
	dbtest.Commit(t, txMany)

	resp2 := f.HTTP(t, &owner, "get_ai_health_metrics", map[string]any{"days": 1})
	if resp2.Status != 200 {
		t.Fatalf("status = %d body = %v", resp2.Status, resp2.Body)
	}
	rawResp2, err := json.Marshal(resp2.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawResp2, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Tools) != 20 {
		t.Fatalf("tools len = %d, want 20 cap", len(got.Tools))
	}
}

func TestGetAIHealthMetricsQueryCount(t *testing.T) {
	f := open(t)
	now := usageAt("2026-11-10", 15, 0)
	f.SetNow(now)

	insertEval := func(bdate string, idx int) {
		tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
		dbtest.Exec(t, tx, `INSERT INTO ai_online_evals
			(tenant_id, store_id, business_date, trace_id, source, sample_rate, step_count, tool_error_count, loop_detected, context_utilization_pct, faithfulness, answer_relevancy, judge_model, judge_status, created_at)
			VALUES ($1,$2,$3,$4,'chat',0.10,2,0,false,25.0,0.92,0.88,'deepseek-flash','ok',$5)`,
			f.Res.TenantID, f.Res.StoreID, bdate, fmt.Sprintf("tr-%d", idx), now.Add(-time.Minute))
		dbtest.Commit(t, tx)
	}
	insertEval("2026-11-10", 1)

	app, counter := optest.CountingApp(t, f.Pool)
	app.SetNow(now)
	caller := f.MustCaller(f.Owner)

	counter.Reset()
	r1 := app.HTTP(t, &caller, "get_ai_health_metrics", map[string]any{"days": 7})
	if r1.Status != 200 {
		t.Fatalf("r1 status = %d body = %v", r1.Status, r1.Body)
	}
	baseline := counter.Count()

	// 写入跨多天的 15 条在线抽样记录与多条工具调用，确认查询次数严格为常数（不随行数或天数增长）。
	for i := 2; i <= 16; i++ {
		day := fmt.Sprintf("2026-11-%02d", 10-(i%6))
		insertEval(day, i)
	}
	counter.Reset()
	r2 := app.HTTP(t, &caller, "get_ai_health_metrics", map[string]any{"days": 14})
	if r2.Status != 200 {
		t.Fatalf("r2 status = %d body = %v", r2.Status, r2.Body)
	}
	if got := counter.Count(); got != baseline {
		t.Fatalf("get_ai_health_metrics queries grew with rows/days: %d -> %d", baseline, got)
	}
}

// 命中率只数 AI 调的 fill_*；按操作分列与总数同一口径，排序固定，不混进别的门店。
func TestGetAIHealthMetricsByOperationAndSubmitFill(t *testing.T) {
	f := open(t)
	now := usageAt("2026-11-10", 15, 0)
	f.SetNow(now)
	owner := f.MustCaller(f.Owner)

	type metrics struct {
		Execution struct {
			DraftsTotal             int64            `json:"drafts_total"`
			DraftsConfirmed         int64            `json:"drafts_confirmed"`
			DraftsConfirmedModified int64            `json:"drafts_confirmed_modified"`
			DraftsRejected          int64            `json:"drafts_rejected"`
			DraftsExpired           int64            `json:"drafts_expired"`
			DirectActions           int64            `json:"direct_actions"`
			DirectUndone            int64            `json:"direct_undone"`
			ByOperation             []map[string]any `json:"by_operation"`
		} `json:"execution"`
		Slotfill map[string]float64 `json:"slotfill"`
	}
	get := func() metrics {
		resp := f.HTTP(t, &owner, "get_ai_health_metrics", map[string]any{"days": 7})
		if resp.Status != 200 {
			t.Fatalf("status = %d body = %v", resp.Status, resp.Body)
		}
		raw, err := json.Marshal(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		var out metrics
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	if got := get().Execution.ByOperation; got == nil || len(got) != 0 {
		t.Fatalf("by_operation without data = %#v, want empty array", got)
	}

	storeID, tenantID, ownerID := f.Res.StoreID, f.Res.TenantID, f.Res.OwnerID
	var storeB uuid.UUID
	tx := dbtest.AppTx(t, f.Pool, tenantID)
	if err := tx.QueryRow(context.Background(), `INSERT INTO stores (tenant_id, name, created_at) VALUES ($1, '二店', $2) RETURNING id`,
		tenantID, now.AddDate(-1, 0, 0)).Scan(&storeB); err != nil {
		t.Fatal(err)
	}
	insertDirect := func(store uuid.UUID, operation string, undone bool) {
		var undoneAt, undoneBy any
		if undone {
			undoneAt, undoneBy = now.Add(-time.Minute), ownerID
		}
		dbtest.Exec(t, tx, `INSERT INTO ai_direct_actions
			(tenant_id, store_id, staff_id, operation, input, output, inverse_operation, inverse_params, summary, verdict, business_day, executed_at, undone_at, undone_by)
			VALUES ($1,$2,$3,$4,'{}','{}','cancel_appointment','{}','摘要','{}','2026-11-10',$5,$6,$7)`,
			tenantID, store, ownerID, operation, now.Add(-10*time.Minute), undoneAt, undoneBy)
	}
	insertDirect(storeID, "create_appointment", true)
	insertDirect(storeID, "create_appointment", false)
	insertDirect(storeID, "open_order", false)
	insertDirect(storeB, "cancel_appointment", false)
	// submit_fill 全是 draft：算进去会把命中率从 1/4 抬高。
	for _, call := range []struct{ tool, outcome string }{
		{"fill_order", ai.ToolOutcomeDraft}, {"fill_order", ai.ToolOutcomeChoice},
		{"fill_order", ai.ToolOutcomeChoice}, {"fill_appointment", ai.ToolOutcomeMissing},
		{"submit_fill", ai.ToolOutcomeDraft}, {"submit_fill", ai.ToolOutcomeDirect}, {"submit_fill", ai.ToolOutcomeDraft},
	} {
		dbtest.Exec(t, tx, `INSERT INTO ai_tool_calls (tenant_id, store_id, called_at, run_kind, tool_name, channel, ok, error_kind, latency_ms, outcome)
			VALUES ($1,$2,$3,'chat',$4,'ai_chat',true,'none',10,$5)`, tenantID, storeID, now.Add(-10*time.Minute), call.tool, call.outcome)
	}
	dbtest.Commit(t, tx)

	f.insertDraft(storeID, "open_order", "confirmed", "2026-11-10", now.Add(time.Hour))
	f.insertDraft(storeID, "open_order", "confirmed_modified", "2026-11-10", now.Add(time.Hour))
	f.insertDraft(storeID, "open_order", "pending", "2026-11-10", now.Add(time.Hour))
	f.insertDraft(storeID, "add_order_item", "rejected", "2026-11-10", now.Add(time.Hour))
	f.insertDraft(storeID, "add_order_item", "pending", "2026-11-10", now.Add(-time.Minute))
	f.insertDraft(storeID, "checkout_order", "expired", "2026-11-10", now.Add(-time.Minute))
	f.insertDraft(storeB, "create_customer", "confirmed", "2026-11-10", now.Add(time.Hour))

	got := get()
	if s := got.Slotfill; s["total"] != 4 || s["draft"] != 1 || s["direct"] != 0 || s["choice"] != 2 || s["missing"] != 1 || s["one_shot_rate"] != 0.25 {
		t.Fatalf("slotfill = %+v, want fill_* only", s)
	}
	row := func(op string, confirmed, modified, rejected, expired, pending, direct, undone float64) map[string]any {
		return map[string]any{"operation": op, "confirmed": confirmed, "confirmed_modified": modified, "rejected": rejected,
			"expired": expired, "pending": pending, "direct": direct, "undone": undone}
	}
	e := got.Execution
	// 总次数 4、2、2、1；同为 2 的按操作名排，撤回次数不另算进总次数。
	want := []map[string]any{
		row("open_order", 1, 1, 0, 0, 1, 1, 0),
		row("add_order_item", 0, 0, 1, 1, 0, 0, 0),
		row("create_appointment", 0, 0, 0, 0, 0, 2, 1),
		row("checkout_order", 0, 0, 0, 1, 0, 0, 0),
	}
	if !reflect.DeepEqual(e.ByOperation, want) {
		t.Fatalf("by_operation = %v, want %v", e.ByOperation, want)
	}
	sum := map[string]float64{}
	for _, o := range e.ByOperation {
		for k, v := range o {
			if n, ok := v.(float64); ok {
				sum[k] += n
			}
		}
	}
	if int64(sum["confirmed"]) != e.DraftsConfirmed || int64(sum["confirmed_modified"]) != e.DraftsConfirmedModified ||
		int64(sum["rejected"]) != e.DraftsRejected || int64(sum["expired"]) != e.DraftsExpired ||
		int64(sum["confirmed"]+sum["confirmed_modified"]+sum["rejected"]+sum["expired"]+sum["pending"]) != e.DraftsTotal ||
		int64(sum["direct"]) != e.DirectActions || int64(sum["undone"]) != e.DirectUndone || e.DraftsTotal != 6 || e.DirectActions != 3 {
		t.Fatalf("column sums %v do not match totals %+v", sum, e)
	}
}
