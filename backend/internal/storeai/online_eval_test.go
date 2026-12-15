package storeai_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/sdk/trace"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func TestOnlineEvalConfigFromEnv(t *testing.T) {
	// 默认全部关闭。
	cfg, err := storeai.OnlineEvalConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled() || cfg.SampleRate != 0 || cfg.DailyCap != 100 || cfg.JudgeEnabled || cfg.JudgeModel != "" {
		t.Fatalf("default cfg = %+v", cfg)
	}

	// 合法开启配置。
	env := map[string]string{
		storeai.AIOnlineEvalSampleRateEnv:   "0.10",
		storeai.AIOnlineEvalDailyCapEnv:     "50",
		storeai.AIOnlineEvalJudgeEnabledEnv: "on",
		storeai.AIOnlineEvalJudgeModelEnv:   "deepseek-judge",
	}
	cfg, err = storeai.OnlineEvalConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled() || math.Abs(cfg.SampleRate-0.10) > 1e-9 || cfg.DailyCap != 50 || !cfg.JudgeEnabled || cfg.JudgeModel != "deepseek-judge" {
		t.Fatalf("parsed cfg = %+v", cfg)
	}

	// 非法配置均报错。
	badCases := []map[string]string{
		{storeai.AIOnlineEvalSampleRateEnv: "-0.1"},
		{storeai.AIOnlineEvalSampleRateEnv: "1.5"},
		{storeai.AIOnlineEvalSampleRateEnv: "abc"},
		{storeai.AIOnlineEvalDailyCapEnv: "-1"},
		{storeai.AIOnlineEvalDailyCapEnv: "ten"},
		{storeai.AIOnlineEvalJudgeEnabledEnv: "yes"},
	}
	for _, bc := range badCases {
		if _, err := storeai.OnlineEvalConfigFromEnv(func(k string) string { return bc[k] }); err == nil {
			t.Fatalf("expected error for invalid env %+v", bc)
		}
	}
}

func TestOnlineEvalTrajectoryAnalysis(t *testing.T) {
	msgs := []ai.Message{
		{Role: ai.RoleUser, Content: "查一下今天预约"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			{ID: "c1", Name: "list_appointments", Arguments: `{"date":"2026-11-27","status":"confirmed"}`},
		}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: `{"error":"timeout"}`, Failed: true},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			// 键序不同但语义相同的重复调用也应检出循环。
			{ID: "c2", Name: "list_appointments", Arguments: `{"status": "confirmed", "date": "2026-11-27"}`},
		}},
		{Role: ai.RoleTool, ToolCallID: "c2", Content: `{"items":[]}`, Failed: false},
		{Role: ai.RoleAssistant, Content: "今天暂时没有已确认的预约。"},
	}
	traj := storeai.AnalyzeOnlineTrajectory(msgs, 1000)
	if traj.StepCount != 3 || traj.ToolErrorCount != 1 || !traj.LoopDetected {
		t.Fatalf("traj = %+v, want step=3 err=1 loop=true", traj)
	}
	if traj.ContextUtilizationPct <= 0 || traj.ContextUtilizationPct > 100 {
		t.Fatalf("context_utilization_pct = %v, want (0, 100]", traj.ContextUtilizationPct)
	}

	// 无重复参数调用时不误报循环。
	noLoop := storeai.AnalyzeOnlineTrajectory([]ai.Message{
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			{ID: "c1", Name: "list_appointments", Arguments: `{"date":"2026-11-27"}`},
			{ID: "c2", Name: "list_appointments", Arguments: `{"date":"2026-11-28"}`},
		}},
	}, 1000)
	if noLoop.LoopDetected {
		t.Fatalf("different args must not trigger loop_detected: %+v", noLoop)
	}
}

func TestOnlineEvalNonBlockingDropAndGracefulDrain(t *testing.T) {
	shop := open(t)
	now := at(alertDay1, 14, 0)
	cfg := storeai.OnlineEvalConfig{
		SampleRate:   1.0,
		DailyCap:     10,
		JudgeEnabled: false,
		QueueSize:    2,
		Workers:      1,
	}

	// 不启动 worker，先验证有界队列满时严格非阻塞丢弃并计数。
	ev := storeai.NewOnlineEvaluator(cfg, shop.Pool, nil, nil, discardLogger())
	job := storeai.OnlineEvalJob{
		TenantID: shop.Res.TenantID,
		StoreID:  shop.Res.StoreID,
		Now:      now,
		Source:   storeai.OnlineEvalSourceChat,
		Messages: []ai.Message{{Role: ai.RoleUser, Content: "你好"}, {Role: ai.RoleAssistant, Content: "您好"}},
	}
	if !ev.SampleAndEnqueue(job) {
		t.Fatal("1st job should enqueue into capacity-2 queue")
	}
	if !ev.SampleAndEnqueue(job) {
		t.Fatal("2nd job should enqueue into capacity-2 queue")
	}
	if ev.SampleAndEnqueue(job) {
		t.Fatal("3rd job should drop non-blockingly when queue is full")
	}
	if ev.Dropped() != 1 {
		t.Fatalf("dropped = %d, want 1", ev.Dropped())
	}

	// 启动 worker 后优雅排空并确认入库 2 条记录。
	ev.Start()
	drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ev.Shutdown(drainCtx); err != nil {
		t.Fatalf("shutdown failed: %v", err)
	}
	if ev.Processed() != 2 {
		t.Fatalf("processed = %d, want 2", ev.Processed())
	}
	var count int
	if err := shop.Pool.QueryRow(context.Background(), `SELECT count(*) FROM ai_online_evals WHERE store_id = $1`, shop.Res.StoreID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("db rows = %d, want 2", count)
	}
}

// 硬护栏测试：真实顾客姓名、别名和 11 位手机号绝对不能到达裁判 LLM 的 HTTP 接口，且 DB 行同样零隐私。
func TestOnlineEvalDeidentificationHardGuardBeforeJudgeHTTP(t *testing.T) {
	shop := open(t)
	now := at(alertDay1, 15, 0)
	shop.SetNow(now)

	const secretName = "王小红"
	const secretAlias = "王大姐"
	const secretPhone = "13912349876"
	custResp := shop.Call(t, shop.Owner, "create_customer", map[string]any{
		"name": secretName, "phone": secretPhone, "gender": "female",
	}, 200)
	custID := custResp.Body["customer"].(map[string]any)["id"].(string)
	shop.Call(t, shop.Owner, "set_customer_aliases", map[string]any{
		"id": custID, "aliases": []string{secretAlias},
	}, 200)

	var mu sync.Mutex
	var judgeReqBodies []string
	judgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		judgeReqBodies = append(judgeReqBodies, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "chatcmpl-judge-1",
			"object": "chat.completion",
			"created": 1700000000,
			"model": "judge-test-model",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "{\"faithfulness\": 0.92, \"answer_relevancy\": 0.88}"}, "finish_reason": "stop"}]
		}`))
	}))
	defer judgeSrv.Close()

	// 同时验证 Langfuse Scores REST API 上报与脱敏。
	var lfAuth string
	var lfPayloads []map[string]any
	lfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/public/scores" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		mu.Lock()
		lfAuth = r.Header.Get("Authorization")
		lfPayloads = append(lfPayloads, m)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer lfSrv.Close()

	sink, err := storeai.NewLangfuseScoreSink(lfSrv.URL+"?token=secret-lf-query", "pk-lf-test", "sk-lf-test", discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sink.RedactedURL(), "secret-lf-query") {
		t.Fatalf("Langfuse RedactedURL leaked query: %q", sink.RedactedURL())
	}

	judgeModel := ai.NewOpenAIModel(ai.OpenAIConfig{
		BaseURL: judgeSrv.URL,
		APIKey:  "test-judge-key",
		Model:   "judge-test-model",
	})
	cfg := storeai.OnlineEvalConfig{
		SampleRate:   1.0,
		DailyCap:     10,
		JudgeEnabled: true,
		JudgeModel:   "judge-test-model",
		QueueSize:    16,
		Workers:      1,
	}
	ev := storeai.NewOnlineEvaluator(cfg, shop.Pool, func() ai.Model { return judgeModel }, sink, discardLogger())
	ev.Start()

	const traceID = "0123456789abcdef0123456789abcdef"
	ev.SampleAndEnqueue(storeai.OnlineEvalJob{
		TenantID: shop.Res.TenantID,
		StoreID:  shop.Res.StoreID,
		Now:      now,
		TraceID:  traceID,
		Source:   storeai.OnlineEvalSourceChat,
		Messages: []ai.Message{
			{Role: ai.RoleUser, Content: "帮我查一下王小红（王大姐），手机号 13912349876 今天的预约"},
			{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "t1", Name: "get_customer", Arguments: `{"id":"` + custID + `"}`}}},
			{Role: ai.RoleTool, ToolCallID: "t1", Content: `{"name":"王小红","alias":"王大姐","phone":"13912349876","balance":"300.00"}`},
			{Role: ai.RoleAssistant, Content: "王小红（王大姐，13912349876）当前卡内余额 300 元。"},
		},
	})

	drainCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ev.Shutdown(drainCtx); err != nil {
		t.Fatalf("shutdown failed: %v", err)
	}

	mu.Lock()
	bodies := append([]string(nil), judgeReqBodies...)
	gotLFAuth := lfAuth
	gotLFPayloads := append([]map[string]any(nil), lfPayloads...)
	mu.Unlock()

	if len(bodies) != 1 {
		t.Fatalf("judge HTTP calls = %d, want 1", len(bodies))
	}
	for _, pii := range []string{secretName, secretAlias, secretPhone} {
		if strings.Contains(bodies[0], pii) {
			t.Fatalf("judge HTTP request leaked PII %q:\n%s", pii, bodies[0])
		}
	}
	if !strings.Contains(bodies[0], "顾客A") {
		t.Fatalf("expected de-identified customer code 顾客A in judge HTTP body:\n%s", bodies[0])
	}

	// 验证数据库写入行的值与零隐私。
	var (
		gotTrace, gotSource, gotModel, gotStatus string
		gotFaith, gotRel                         float64
	)
	if err := shop.Pool.QueryRow(context.Background(),
		`SELECT trace_id, source, judge_model, judge_status, faithfulness::float8, answer_relevancy::float8
		 FROM ai_online_evals WHERE store_id = $1`, shop.Res.StoreID,
	).Scan(&gotTrace, &gotSource, &gotModel, &gotStatus, &gotFaith, &gotRel); err != nil {
		t.Fatal(err)
	}
	if gotTrace != traceID || gotSource != storeai.OnlineEvalSourceChat || gotModel != "judge-test-model" ||
		gotStatus != storeai.OnlineEvalJudgeOK || math.Abs(gotFaith-0.92) > 1e-4 || math.Abs(gotRel-0.88) > 1e-4 {
		t.Fatalf("db row = trace=%q source=%q model=%q status=%q faith=%v rel=%v", gotTrace, gotSource, gotModel, gotStatus, gotFaith, gotRel)
	}

	// 验证 Langfuse Scores 上报。
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("pk-lf-test:sk-lf-test"))
	if gotLFAuth != wantAuth {
		t.Fatalf("Langfuse Authorization header mismatch")
	}
	if len(gotLFPayloads) != 2 {
		t.Fatalf("Langfuse score pushes = %d, want 2: %+v", len(gotLFPayloads), gotLFPayloads)
	}
	scoreMap := map[string]float64{}
	for _, p := range gotLFPayloads {
		if p["traceId"] != traceID || p["dataType"] != "NUMERIC" {
			t.Fatalf("unexpected Langfuse score payload: %+v", p)
		}
		scoreMap[p["name"].(string)] = p["value"].(float64)
	}
	if math.Abs(scoreMap["faithfulness"]-0.92) > 1e-4 || math.Abs(scoreMap["answer_relevancy"]-0.88) > 1e-4 {
		t.Fatalf("Langfuse scores = %+v", scoreMap)
	}
}

func TestOnlineEvalDailyCapEnforced(t *testing.T) {
	shop := open(t)
	now := at(alertDay1, 16, 0)

	var judgeCalls atomic.Int32
	judgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		judgeCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "chatcmpl-cap",
			"object": "chat.completion",
			"created": 1700000000,
			"model": "judge-cap-model",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "{\"faithfulness\": 0.95, \"answer_relevancy\": 0.90}"}, "finish_reason": "stop"}]
		}`))
	}))
	defer judgeSrv.Close()

	judgeModel := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: judgeSrv.URL, APIKey: "k", Model: "judge-cap-model"})
	ev := storeai.NewOnlineEvaluator(storeai.OnlineEvalConfig{
		SampleRate:   1.0,
		DailyCap:     1,
		JudgeEnabled: true,
		QueueSize:    16,
		Workers:      1, // 串行处理确保每日上限精确生效
	}, shop.Pool, func() ai.Model { return judgeModel }, nil, discardLogger())
	ev.Start()

	for range 3 {
		ev.SampleAndEnqueue(storeai.OnlineEvalJob{
			TenantID: shop.Res.TenantID,
			StoreID:  shop.Res.StoreID,
			Now:      now,
			Source:   storeai.OnlineEvalSourceStoreRun,
			Messages: []ai.Message{{Role: ai.RoleUser, Content: "汇总今日数据"}, {Role: ai.RoleAssistant, Content: "已完成汇总。"}},
		})
	}
	drainCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ev.Shutdown(drainCtx); err != nil {
		t.Fatal(err)
	}

	if judgeCalls.Load() != 1 {
		t.Fatalf("judge calls = %d, want 1 (daily cap)", judgeCalls.Load())
	}
	var total, okCount, skippedCount int
	if err := shop.Pool.QueryRow(context.Background(), `
		SELECT count(*),
		       count(*) FILTER (WHERE judge_status = 'ok'),
		       count(*) FILTER (WHERE judge_status = 'skipped')
		FROM ai_online_evals WHERE store_id = $1`, shop.Res.StoreID,
	).Scan(&total, &okCount, &skippedCount); err != nil {
		t.Fatal(err)
	}
	if total != 3 || okCount != 1 || skippedCount != 2 {
		t.Fatalf("total=%d ok=%d skipped=%d, want 3/1/2", total, okCount, skippedCount)
	}
}

func TestOnlineEvalEndToEndRunnerChatHook(t *testing.T) {
	shop := open(t)
	now := at(alertDay1, 11, 30)
	shop.SetNow(now)

	tp := trace.NewTracerProvider()
	defer func() { _ = tp.Shutdown(context.Background()) }()
	restore := aitrace.Install(tp, false)
	defer restore()

	model := &scriptedModel{
		turns: []ai.Message{
			{Role: ai.RoleAssistant, Content: "今天营业时间正常。"},
		},
	}
	shop.SetAIModel(model)

	ev := storeai.NewOnlineEvaluator(storeai.OnlineEvalConfig{
		SampleRate:   1.0,
		DailyCap:     10,
		JudgeEnabled: false,
		QueueSize:    16,
		Workers:      1,
	}, shop.Pool, nil, nil, discardLogger())
	ev.Start()

	runner := &storeai.Runner{
		Registry:   shop.Registry,
		Model:      func() ai.Model { return model },
		Logger:     discardLogger(),
		OnlineEval: ev,
	}
	shop.Call(t, shop.Owner, "send_ai_message", map[string]any{"content": "今天几点关门"}, 200)
	storeai.RunOnce(t.Context(), shop.Pool, func() time.Time { return now }, runner.Run, discardLogger())

	drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ev.Shutdown(drainCtx); err != nil {
		t.Fatal(err)
	}

	var traceID, source, judgeStatus string
	var stepCount int
	if err := shop.Pool.QueryRow(context.Background(),
		`SELECT trace_id, source, judge_status, step_count FROM ai_online_evals WHERE store_id = $1`,
		shop.Res.StoreID,
	).Scan(&traceID, &source, &judgeStatus, &stepCount); err != nil {
		t.Fatal(err)
	}
	if traceID == "" || source != storeai.OnlineEvalSourceChat || judgeStatus != storeai.OnlineEvalJudgeSkipped || stepCount != 1 {
		t.Fatalf("row = trace=%q source=%q status=%q step=%d", traceID, source, judgeStatus, stepCount)
	}
	if _, err := uuid.Parse(shop.Res.StoreID.String()); err != nil {
		t.Fatal(err)
	}
}

func TestAlertOnlineQualityDegradationThresholdsAndWebhook(t *testing.T) {
	const secret = "online-quality-webhook-secret"
	var mu sync.Mutex
	var transitions []storeai.AlertWebhookPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p storeai.AlertWebhookPayload
		if json.Unmarshal(body, &p) == nil {
			mu.Lock()
			transitions = append(transitions, p)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	wh, err := storeai.NewAlertWebhook(srv.URL, secret, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	env := newAlertEnv(t)
	env.runner.AlertWebhook = wh
	storeID := env.shop.Res.StoreID
	tenantID := env.shop.Res.TenantID

	insertEval := func(bdate string, loop bool, faith, rel float64) {
		env.exec(t, `INSERT INTO ai_online_evals
			(tenant_id, store_id, business_date, trace_id, source, sample_rate, step_count, tool_error_count, loop_detected, context_utilization_pct, faithfulness, answer_relevancy, judge_model, judge_status, created_at)
			VALUES ($1,$2,$3,'trace-1','chat',0.10,2,0,$4,12.5,$5,$6,'deepseek-flash','ok',$7)`,
			tenantID, storeID, bdate, loop, faith, rel, at(alertDay1, 10, 30))
	}

	// 1. 样本不足 10 条时即使很差也不误报。
	for range 9 {
		insertEval(alertDay1, true, 0.50, 0.50)
	}
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)
	if len(env.states(t, storeID)) != 0 {
		t.Fatalf("below min sample threshold must not fire alerts: %v", env.states(t, storeID))
	}

	// 2. 补第 10 条（平均忠实度 0.50 < 0.80，平均相关性 0.50 < 0.80，循环率 100% > 10%）-> 三项全触发并推送 Webhook。
	insertEval(alertDay1, true, 0.50, 0.50)
	env.tick(t, alertDay1, 12)
	states := env.states(t, storeID)
	for _, metric := range []string{"online_faithfulness_drop", "online_relevancy_drop", "online_loop_spike"} {
		if !states[metric] {
			t.Fatalf("expected %s active, got states=%v", metric, states)
		}
	}
	bodies := env.requireAlerts(t, 3)
	for _, b := range bodies {
		if strings.Contains(b, "139") || strings.Contains(b, "王小红") {
			t.Fatalf("alert body leaked PII: %q", b)
		}
	}

	// 3. 补足高质量样本把均值拉回阈值之上、循环率拉回 10% 以下 -> 三项全部恢复并推送 alert.resolved。
	for range 100 {
		insertEval(alertDay1, false, 0.99, 0.99)
	}
	env.tick(t, alertDay1, 13)
	states = env.states(t, storeID)
	for _, metric := range []string{"online_faithfulness_drop", "online_relevancy_drop", "online_loop_spike"} {
		if states[metric] {
			t.Fatalf("expected %s resolved, got states=%v", metric, states)
		}
	}

	mu.Lock()
	got := append([]storeai.AlertWebhookPayload(nil), transitions...)
	mu.Unlock()
	seen := map[string]bool{}
	for _, p := range got {
		seen[p.Event+":"+p.Metric] = true
	}
	for _, want := range []string{
		"alert.opened:online_faithfulness_drop",
		"alert.opened:online_relevancy_drop",
		"alert.opened:online_loop_spike",
		"alert.resolved:online_faithfulness_drop",
		"alert.resolved:online_relevancy_drop",
		"alert.resolved:online_loop_spike",
	} {
		if !seen[want] {
			t.Fatalf("missing webhook transition %q; got %+v", want, got)
		}
	}
}

type onlineJudgeTestModel struct {
	calls atomic.Int32
}

func (*onlineJudgeTestModel) ModelName() string { return limitModelName }

func (m *onlineJudgeTestModel) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	m.calls.Add(1)
	input := int64(100_000)
	return ai.Message{
		Role:    ai.RoleAssistant,
		Content: `{"faithfulness":0.91,"answer_relevancy":0.87}`,
		Usage:   &ai.Usage{InputTokens: &input},
	}, nil
}

func onlineEvalJobForTest(shop *optest.Shop, now time.Time) storeai.OnlineEvalJob {
	return storeai.OnlineEvalJob{
		TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, Now: now,
		Source: storeai.OnlineEvalSourceChat,
		Messages: []ai.Message{
			{Role: ai.RoleUser, Content: "查一下今天的预约"},
			{Role: ai.RoleAssistant, Content: "今天没有预约。"},
		},
	}
}

// 裁判模型必须写 ai_model_calls，和主模型一样出现在每日花费里。
func TestOnlineEvalJudgeRecordsModelUsage(t *testing.T) {
	shop := open(t)
	setDailyLimit(t, shop, 10)
	now := at(alertDay1, 16, 0)
	shop.SetNow(now)
	judge := &onlineJudgeTestModel{}
	ev := storeai.NewOnlineEvaluator(storeai.OnlineEvalConfig{
		SampleRate: 1, DailyCap: 10, JudgeEnabled: true, QueueSize: 4, Workers: 1,
	}, shop.Pool, func() ai.Model { return judge }, nil, discardLogger())
	ev.SetLimiter(aiusage.NewLimiter(limitPrices(t), func() time.Time { return now }))
	ev.Start()
	ev.SampleAndEnqueue(onlineEvalJobForTest(shop, now))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ev.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if judge.calls.Load() != 1 {
		t.Fatalf("judge calls = %d, want 1", judge.calls.Load())
	}
	var n int
	var model, runKind string
	if err := shop.Pool.QueryRow(context.Background(), `SELECT count(*), min(model), min(run_kind) FROM ai_model_calls WHERE store_id=$1 AND run_kind='online_eval'`, shop.Res.StoreID).Scan(&n, &model, &runKind); err != nil {
		t.Fatal(err)
	}
	if n != 1 || model != limitModelName || runKind != ai.RunKindOnlineEval {
		t.Fatalf("judge usage rows = %d model=%q run_kind=%q", n, model, runKind)
	}
}

// 每天花费到上限后，裁判也不能再调模型；这次评测记 skipped，不产生调用记录。
func TestOnlineEvalJudgeStopsAtDailyAILimit(t *testing.T) {
	shop := open(t)
	setDailyLimit(t, shop, 1)
	now := at(alertDay1, 16, 0)
	shop.SetNow(now)
	spendToday(t, shop, now, 1)
	judge := &onlineJudgeTestModel{}
	ev := storeai.NewOnlineEvaluator(storeai.OnlineEvalConfig{
		SampleRate: 1, DailyCap: 10, JudgeEnabled: true, QueueSize: 4, Workers: 1,
	}, shop.Pool, func() ai.Model { return judge }, nil, discardLogger())
	ev.SetLimiter(aiusage.NewLimiter(limitPrices(t), func() time.Time { return now }))
	ev.Start()
	ev.SampleAndEnqueue(onlineEvalJobForTest(shop, now))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ev.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if judge.calls.Load() != 0 {
		t.Fatalf("judge calls = %d, want 0 after daily AI limit was reached", judge.calls.Load())
	}
	var status string
	if err := shop.Pool.QueryRow(context.Background(), `SELECT judge_status FROM ai_online_evals WHERE store_id=$1`, shop.Res.StoreID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != storeai.OnlineEvalJudgeSkipped {
		t.Fatalf("judge_status = %q, want skipped", status)
	}
	var n int
	if err := shop.Pool.QueryRow(context.Background(), `SELECT count(*) FROM ai_model_calls WHERE store_id=$1 AND run_kind='online_eval'`, shop.Res.StoreID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("blocked judge produced %d model usage rows", n)
	}
}
