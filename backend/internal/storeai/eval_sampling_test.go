package storeai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 线上抽样评测用例（#637）：营业日结束后从有料的员工对话轮次和运行会话里抽样，去标识后存成待审用例。用假时钟，不调模型。

// sampleEnv 在夜间提炼的测试环境上加抽样的读写辅助；营业日默认 00:00 结束，11-27 的记录在 11-28 00:00 之后可抽。
type sampleEnv struct {
	*nightlyEnv
}

func newSampleEnv(t *testing.T) *sampleEnv { return &sampleEnv{newNightlyEnv(t)} }

func (e *sampleEnv) tx(ctx context.Context, fn func(q *dbgen.Queries) error) error {
	return db.InTenant(ctx, e.shop.Pool, e.shop.Res.TenantID, fn)
}

func (e *sampleEnv) sample(t *testing.T, now time.Time) int {
	t.Helper()
	n, err := storeai.SampleEvalCases(t.Context(), e.tx, e.shop.Res.TenantID, e.shop.Res.StoreID, now)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

type sampleRow struct {
	kind, signal, question, calls, answer, day string
	sourceID                                   uuid.UUID
	role                                       *string
}

func (e *sampleEnv) rows(t *testing.T) []sampleRow { return samplesOf(t, e.shop, e.shop.Res.StoreID) }

func samplesOf(t *testing.T, shop *optest.Shop, storeID uuid.UUID) []sampleRow {
	t.Helper()
	rows, err := shop.Pool.Query(t.Context(), `SELECT source_kind, signal, question, actual_calls::text, actual_answer, sampled_on::text, source_id, role FROM ai_eval_samples WHERE store_id = $1 ORDER BY created_at, signal, source_id`, storeID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []sampleRow
	for rows.Next() {
		var r sampleRow
		if err := rows.Scan(&r.kind, &r.signal, &r.question, &r.calls, &r.answer, &r.day, &r.sourceID, &r.role); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func signalsOf(rows []sampleRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.kind+"/"+r.signal)
	}
	slices.Sort(out)
	return out
}

// addTraceIn 把一轮调用过程记进指定的对话（对话不存在就先建）。
func (e *sampleEnv) addTraceIn(t *testing.T, conversation, staffID uuid.UUID, messages []ai.Message, at time.Time) uuid.UUID {
	t.Helper()
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	pool, res := e.shop.Pool, e.shop.Res
	if _, err := pool.Exec(t.Context(), `INSERT INTO ai_conversations (id, tenant_id, store_id, staff_id, title, created_at, updated_at) VALUES ($1,$2,$3,$4,'对话',$5,$5) ON CONFLICT (id) DO NOTHING`,
		conversation, res.TenantID, res.StoreID, staffID, e.day); err != nil {
		t.Fatal(err)
	}
	var id uuid.UUID
	if err := pool.QueryRow(t.Context(), `INSERT INTO ai_chat_traces (tenant_id, store_id, conversation_id, run_id, ok, messages, created_at) VALUES ($1,$2,$3,$4,true,$5,$6) RETURNING id`,
		res.TenantID, res.StoreID, conversation, uuid.NewString(), raw, at).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func rejectedDraftTrace(words string) []ai.Message {
	return []ai.Message{
		{Role: ai.RoleUser, Content: words},
		{Role: ai.RoleAssistant, Content: "已起草，请确认"},
		{Role: ai.RoleUser, Content: aiconversations.EventPrefix + "草稿「开单」被拒绝：价格不对"},
		{Role: ai.RoleAssistant, Content: "好的，我重新看"},
	}
}

func okRunMessages() []ai.Message {
	return []ai.Message{
		{Role: ai.RoleUser, Content: `[{"kind":"periodic_due","payload":{"periodic_key":"daily_digest"}}]`},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "list_orders", Arguments: `{}`}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: "共 3 单"},
		{Role: ai.RoleAssistant, Content: "今日汇总已发"},
	}
}

func failedRunMessages() []ai.Message {
	return []ai.Message{
		{Role: ai.RoleUser, Content: `[{"kind":"follow_up_due","payload":{"note":"回访"}}]`},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "list_orders", Arguments: `{"day":"昨天"}`}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: "日期格式不对", Failed: true},
		{Role: ai.RoleAssistant, Content: "没查到"},
	}
}

var afterDay = at("2026-11-28", 12, 0) // 11-27 营业日已结束

// 有料的被抽到、无料的不抽：三类信号的对话轮次和有工具报错的运行进来，全成功的运行、只有草稿被确认的对话、没有员工发言的对话不进来。
func TestSamplingTakesOnlyRecordsWithSubstance(t *testing.T) {
	env := newSampleEnv(t)
	store := storeInbox(t, env.shop)
	env.addTrace(t, env.staffID, uuid.New(), correctionTrace("不对，报价要抹零到十位", "好的"))
	env.addTrace(t, env.staffID, uuid.New(), failedToolTrace("洗剪吹多少钱"))
	env.addTrace(t, env.staffID, uuid.New(), rejectedDraftTrace("给这位顾客开个单"))
	env.addTrace(t, env.staffID, uuid.New(), []ai.Message{
		{Role: ai.RoleUser, Content: aiconversations.EventPrefix + "草稿「开单」已确认"},
		{Role: ai.RoleAssistant, Content: "收到"},
	})
	env.addRunSession(t, store.ID, uuid.New(), failedRunMessages())
	env.addRunSession(t, store.ID, uuid.New(), okRunMessages())
	env.addRunSession(t, env.inbox.ID, uuid.New(), []ai.Message{
		{Role: ai.RoleUser, Content: `[{"kind":"draft_feedback","payload":{"draft_id":"d1","outcome":"rejected","note":"草稿被拒绝"}}]`},
		{Role: ai.RoleAssistant, Content: "已记下"},
	})

	if n := env.sample(t, afterDay); n != 5 {
		t.Fatalf("sampled %d, want 5", n)
	}
	got := signalsOf(env.rows(t))
	want := []string{"chat_turn/draft_rejected", "chat_turn/staff_words", "chat_turn/tool_error", "run/draft_rejected", "run/tool_error"}
	if !slices.Equal(got, want) {
		t.Fatalf("samples = %v, want %v", got, want)
	}
	for _, row := range env.rows(t) {
		if row.day != "2026-11-27" {
			t.Fatalf("sampled_on = %s, want the business day 2026-11-27", row.day)
		}
		if strings.Contains(row.question, "系统提示") || strings.Contains(row.calls, "系统提示") {
			t.Fatalf("system prompt leaked into a sample: %+v", row)
		}
	}
	// 实际工具调用和结果摘要、问题都存下来了。
	for _, row := range env.rows(t) {
		if row.kind == "chat_turn" && row.signal == "tool_error" {
			if row.question != "洗剪吹多少钱" || !strings.Contains(row.calls, "lookup_price") || !strings.Contains(row.calls, "查询失败") || row.answer != "抱歉，没查到" {
				t.Fatalf("tool error sample = %+v", row)
			}
		}
	}
}

// 营业日没结束不抽；结束后抽一次，之后每小时来也不再抽；同一来源不重复（即使一天的标记被清掉重来）。
func TestSamplingRunsOncePerBusinessDayAndNeverRepeatsASource(t *testing.T) {
	env := newSampleEnv(t)
	env.addTrace(t, env.staffID, uuid.New(), correctionTrace("以后叫顾客大名", "好的"))

	if n := env.sample(t, at("2026-11-27", 23, 0)); n != 0 {
		t.Fatalf("sampled %d before the business day ended", n)
	}
	if n := env.sample(t, at("2026-11-28", 0, 0)); n != 1 {
		t.Fatalf("sampled %d at the day end, want 1", n)
	}
	if n := env.sample(t, afterDay); n != 0 {
		t.Fatalf("sampled %d on the second pass, want 0", n)
	}
	if _, err := env.shop.Pool.Exec(t.Context(), `DELETE FROM ai_eval_sample_days`); err != nil {
		t.Fatal(err)
	}
	if n := env.sample(t, afterDay); n != 0 || len(env.rows(t)) != 1 {
		t.Fatalf("sampled %d again after the day marker was cleared, rows = %d, want the same source not repeated", n, len(env.rows(t)))
	}

	// 一个运行会话跨两天都有报错：同一天不重复，次天的新报错照样能抽到（来源编号按会话加营业日派生）。
	store := storeInbox(t, env.shop)
	session := env.addRunSession(t, store.ID, uuid.New(), failedRunMessages())
	if _, err := env.shop.Pool.Exec(t.Context(), `DELETE FROM ai_eval_sample_days`); err != nil {
		t.Fatal(err)
	}
	if n := env.sample(t, afterDay); n != 1 {
		t.Fatalf("sampled %d for the run session, want 1", n)
	}
	if _, err := env.shop.Pool.Exec(t.Context(), `DELETE FROM ai_eval_sample_days`); err != nil {
		t.Fatal(err)
	}
	if n := env.sample(t, afterDay); n != 0 {
		t.Fatalf("sampled %d for the same session on the same day, want 0", n)
	}
	more := append(failedRunMessages(), failedRunMessages()...)
	env.extendRunSession(t, store.ID, session, more, at("2026-11-28", 10, 0))
	if n := env.sample(t, at("2026-11-29", 12, 0)); n != 1 {
		t.Fatalf("sampled %d for the session's next-day error, want 1", n)
	}
	runs := 0
	for _, row := range env.rows(t) {
		if row.kind == "run" {
			runs++
		}
	}
	if runs != 2 {
		t.Fatalf("run samples = %d, want one per business day (2)", runs)
	}
}

// 每天上限生效；三类信号轮流取；同一个对话只取一条。
func TestSamplingHonoursTheDailyCapRoundRobinAndOnePerConversation(t *testing.T) {
	env := newSampleEnv(t)
	for i := range 9 {
		env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace(fmt.Sprintf("纠正第 %d 条", i), "好的"), env.day.Add(time.Duration(i)*time.Minute))
	}
	env.addTraceAt(t, env.staffID, uuid.New(), failedToolTrace("查价一"), env.day.Add(20*time.Minute))
	env.addTraceAt(t, env.staffID, uuid.New(), failedToolTrace("查价二"), env.day.Add(21*time.Minute))
	env.addTraceAt(t, env.staffID, uuid.New(), rejectedDraftTrace("开单一"), env.day.Add(22*time.Minute))
	// 同一个对话两轮都有报错：只取一条。
	conversation := uuid.New()
	env.addTraceIn(t, conversation, env.staffID, failedToolTrace("同一对话第一轮"), env.day.Add(30*time.Minute))
	env.addTraceIn(t, conversation, env.staffID, failedToolTrace("同一对话第二轮"), env.day.Add(31*time.Minute))

	if n := env.sample(t, afterDay); n != storeai.EvalSampleDailyMax {
		t.Fatalf("sampled %d, want the daily cap %d", n, storeai.EvalSampleDailyMax)
	}
	counts := map[string]int{}
	same := 0
	for _, row := range env.rows(t) {
		counts[row.signal]++
		if strings.HasPrefix(row.question, "同一对话") {
			same++
		}
	}
	// 轮流取：第一圈每类一条（3 条），第二圈工具报错和员工发言各一条（草稿被拒已取完），第三圈只剩名额给工具报错：工具报错 3、草稿被拒 1、员工发言 2；同一个对话的两轮只取一条。
	if counts[storeai.SampleSignalToolError] != 3 || counts[storeai.SampleSignalDraftRejected] != 1 || counts[storeai.SampleSignalStaffWords] != 2 || same != 1 {
		t.Fatalf("by signal = %v, same-conversation samples = %d", counts, same)
	}
	// 已抽满的那天，再有新的有料记录也不会超上限（日标记被清也一样）。
	env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("晚到的纠正", "好的"), env.day.Add(40*time.Minute))
	if _, err := env.shop.Pool.Exec(t.Context(), `DELETE FROM ai_eval_sample_days`); err != nil {
		t.Fatal(err)
	}
	if n := env.sample(t, afterDay); n != 0 || len(env.rows(t)) != storeai.EvalSampleDailyMax {
		t.Fatalf("sampled %d more past the cap, rows = %d", n, len(env.rows(t)))
	}
	// 名额只给没抽过的来源：删掉非工具报错的 3 条，还剩 3 个名额；已抽过的 3 条工具报错不占名额，新抽的正好补满。
	if _, err := env.shop.Pool.Exec(t.Context(), `DELETE FROM ai_eval_samples WHERE signal <> 'tool_error'`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.shop.Pool.Exec(t.Context(), `DELETE FROM ai_eval_sample_days`); err != nil {
		t.Fatal(err)
	}
	if n := env.sample(t, afterDay); n != 3 || len(env.rows(t)) != storeai.EvalSampleDailyMax {
		t.Fatalf("sampled %d into the free slots, rows = %d, want 3 and %d", n, len(env.rows(t)), storeai.EvalSampleDailyMax)
	}
}

// 抽到的内容里没有顾客姓名、员工姓名和手机号：问题、工具参数、工具结果、回答都换成代号或打码。
func TestSampledCasesHaveNoNamesOrPhones(t *testing.T) {
	env := newSampleEnv(t)
	customer := uuid.New()
	if _, err := env.shop.Pool.Exec(t.Context(), `INSERT INTO customers (id,tenant_id,store_id,name,phone,created_by) VALUES ($1,$2,$3,'测试顾客甲','13800138002',$4)`,
		customer, env.shop.Res.TenantID, env.shop.Res.StoreID, env.shop.Res.OwnerID); err != nil {
		t.Fatal(err)
	}
	// 员工阿美的话里带顾客姓名、别名、手机号；工具参数和结果也带别名；员工别名同样不能进样本。
	addFakeAlias(t, env.shop, customer, "小红")
	addStaffAlias(t, env.shop, env.shop.Res.StoreID, env.staffID, "阿美")
	codesBefore := env.codeRows(t)
	env.addTrace(t, env.staffID, uuid.New(), []ai.Message{
		{Role: ai.RoleSystem, Content: "系统提示"},
		{Role: ai.RoleUser, Content: "我是阿美，帮我查小红的卡，电话 13800138002"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "find_customer", Arguments: fmt.Sprintf(`{"customer_id":"%s","name":"小红","phone":"13800138002","by":"阿美"}`, customer)}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: `{"name":"小红","phone":"13800138002","note":"找阿美做"}`, Failed: true},
		{Role: ai.RoleAssistant, Content: "小红的电话 13800138002，没查到卡，已通知阿美"},
	})
	if n := env.sample(t, afterDay); n != 1 {
		t.Fatalf("sampled %d, want 1", n)
	}
	row := env.rows(t)[0]
	text := row.question + "\n" + row.calls + "\n" + row.answer
	for _, secret := range []string{"测试顾客甲", "小红", "13800138002", "阿美"} {
		if strings.Contains(text, secret) {
			t.Fatalf("sample still contains %q: %s", secret, text)
		}
	}
	for _, code := range []string{"顾客A", "员工"} {
		if !strings.Contains(text, code) {
			t.Fatalf("sample lacks the code %q: %s", code, text)
		}
	}
	// 抽样用内存里的代号账本，不往线上的 ai_customer_codes 里写。
	if after := env.codeRows(t); after != codesBefore {
		t.Fatalf("ai_customer_codes rows %d -> %d: sampling must not write the online code book", codesBefore, after)
	}
}

func (e *sampleEnv) codeRows(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.shop.Pool.QueryRow(t.Context(), `SELECT count(*) FROM ai_customer_codes`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// 别的租户、别的门店的记录抽不到，也不会往它们那边写。
func TestSamplingIsTenantAndStoreIsolated(t *testing.T) {
	env := newSampleEnv(t)
	other := newSampleEnv(t) // 另一个租户的门店
	other.addTrace(t, other.staffID, uuid.New(), correctionTrace("别家的纠正", "好的"))
	env.addTrace(t, env.staffID, uuid.New(), correctionTrace("本店的纠正", "好的"))

	// 本租户的事务采别家门店：行级安全下什么都读不到，也写不进去。
	n, err := storeai.SampleEvalCases(t.Context(), env.tx, env.shop.Res.TenantID, other.shop.Res.StoreID, afterDay)
	if err != nil || n != 0 {
		t.Fatalf("sampling another tenant's store from this tenant = %d, %v; want 0", n, err)
	}
	if rows := samplesOf(t, other.shop, other.shop.Res.StoreID); len(rows) != 0 {
		t.Fatalf("another tenant's store got %d samples", len(rows))
	}
	if n := env.sample(t, afterDay); n != 1 {
		t.Fatalf("own store sampled %d, want 1", n)
	}
	rows := env.rows(t)
	if len(rows) != 1 || rows[0].question != "本店的纠正" {
		t.Fatalf("own samples = %+v", rows)
	}
	if rows := samplesOf(t, other.shop, other.shop.Res.StoreID); len(rows) != 0 {
		t.Fatalf("another store got %d samples from this store's run", len(rows))
	}

	// 同一租户的另一家门店的记录也不混进来。
	second := uuid.New()
	if _, err := env.shop.Pool.Exec(t.Context(), `INSERT INTO stores (id,tenant_id,name,created_at) VALUES ($1,$2,'分店',$3)`, second, env.shop.Res.TenantID, env.day); err != nil {
		t.Fatal(err)
	}
	var branchStaff uuid.UUID
	if err := env.shop.Pool.QueryRow(t.Context(), `INSERT INTO staff (tenant_id, store_id, name, number) VALUES ($1,$2,'分店员工','900') RETURNING id`, env.shop.Res.TenantID, second).Scan(&branchStaff); err != nil {
		t.Fatal(err)
	}
	conv := uuid.New()
	raw, _ := json.Marshal(correctionTrace("分店的纠正", "好的"))
	if _, err := env.shop.Pool.Exec(t.Context(), `INSERT INTO ai_conversations (id, tenant_id, store_id, staff_id, title, created_at, updated_at) VALUES ($1,$2,$3,$4,'对话',$5,$5)`, conv, env.shop.Res.TenantID, second, branchStaff, env.day); err != nil {
		t.Fatal(err)
	}
	if _, err := env.shop.Pool.Exec(t.Context(), `INSERT INTO ai_chat_traces (tenant_id, store_id, conversation_id, run_id, ok, messages, created_at) VALUES ($1,$2,$3,'r',true,$4,$5)`, env.shop.Res.TenantID, second, conv, raw, env.day); err != nil {
		t.Fatal(err)
	}
	if _, err := env.shop.Pool.Exec(t.Context(), `DELETE FROM ai_eval_sample_days`); err != nil {
		t.Fatal(err)
	}
	env.sample(t, afterDay)
	if rows := env.rows(t); len(rows) != 1 {
		t.Fatalf("a second store of the same tenant leaked into the sample: %+v", rows)
	}
}

// 抽样随告警检查跑（不调模型）：一次运行里有报错的会话，营业日结束后的下一次检查把它抽出来。
func TestAlertCheckSamplesFinishedBusinessDays(t *testing.T) {
	env := newAlertEnv(t)
	env.toolSession(t, env.shop.Res.StoreID, "list_orders", 1, 1, at(alertDay1, 12, 0))
	env.tick(t, alertDay2, 4)
	rows := samplesOf(t, env.shop, env.shop.Res.StoreID)
	if len(rows) != 1 || rows[0].kind != "run" || rows[0].signal != "tool_error" || rows[0].day != alertDay1 {
		t.Fatalf("samples after the check = %+v", rows)
	}
	if env.model.calls != 0 {
		t.Fatalf("model calls = %d, sampling must not call a model", env.model.calls)
	}
}

// 第一次上线（门店从没抽过）只抽最近一个已结束的营业日，不补抽旧数据。
func TestFirstSamplingOnlyTakesTheLatestFinishedDay(t *testing.T) {
	env := newSampleEnv(t)
	env.addTrace(t, env.staffID, uuid.New(), correctionTrace("更早一天的纠正", "好的"))                             // 11-27
	env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("最近一天的纠正", "好的"), env.day.AddDate(0, 0, 1)) // 11-28
	if n := env.sample(t, at("2026-11-29", 12, 0)); n != 1 {
		t.Fatalf("first sampling took %d, want 1", n)
	}
	if rows := env.rows(t); len(rows) != 1 || rows[0].question != "最近一天的纠正" {
		t.Fatalf("rows = %+v, want only the latest day's", rows)
	}
}

// 一天出错不卡后面：出错的那天不记已抽过、下次再来，别的日子照抽，错误汇总返回。
func TestOneFailingDayDoesNotBlockTheOthers(t *testing.T) {
	env := newSampleEnv(t)
	env.addTrace(t, env.staffID, uuid.New(), correctionTrace("十一月二十七日的纠正", "好的"))                             // 11-27
	env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("十一月二十八日的纠正", "好的"), env.day.AddDate(0, 0, 1)) // 11-28
	// 11-26 及以前的保留期内都已抽过：不是第一次上线，11-27 和 11-28 都要补。
	if _, err := env.shop.Pool.Exec(t.Context(), `INSERT INTO ai_eval_sample_days (tenant_id, store_id, day) SELECT $1, $2, d::date FROM generate_series('2026-11-15'::date, '2026-11-26'::date, '1 day') d`, env.shop.Res.TenantID, env.shop.Res.StoreID); err != nil {
		t.Fatal(err)
	}
	calls := 0
	failing := func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
		calls++
		if calls == 2 { // 第 1 次是规划，第 2 次是 11-27
			return fmt.Errorf("boom")
		}
		return env.tx(ctx, fn)
	}
	n, err := storeai.SampleEvalCases(t.Context(), failing, env.shop.Res.TenantID, env.shop.Res.StoreID, at("2026-11-29", 12, 0))
	if err == nil || !strings.Contains(err.Error(), "2026-11-27") || n != 1 {
		t.Fatalf("n = %d, err = %v, want 1 sample from 11-28 and an error naming 11-27", n, err)
	}
	if rows := env.rows(t); len(rows) != 1 || rows[0].question != "十一月二十八日的纠正" {
		t.Fatalf("rows = %+v", rows)
	}
	// 下次再来：11-27 补上（日标记中间有缺口，不会被当成已抽完）。
	if n := env.sample(t, at("2026-11-29", 13, 0)); n != 1 || len(env.rows(t)) != 2 {
		t.Fatalf("retry sampled %d, rows = %d, want 1 and 2", n, len(env.rows(t)))
	}
}

// 每日上限在并发下也成立：另一路事务正持有这个门店营业日的抽样锁、已经存了满额的条数时，这一路要等它提交，再看到满额而不再抽。
func TestDailyCapHoldsWhileAnotherSamplerIsMidTransaction(t *testing.T) {
	env := newSampleEnv(t)
	env.addTrace(t, env.staffID, uuid.New(), correctionTrace("本店的纠正", "好的"))
	holder, err := env.shop.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(t.Context()) }()
	store := env.shop.Res.StoreID
	if _, err := holder.Exec(t.Context(), `SELECT pg_advisory_xact_lock(hashtextextended('ai_eval_samples:' || $1::uuid::text || ':' || $2::date::text, 0))`, store, "2026-11-27"); err != nil {
		t.Fatal(err)
	}
	for range storeai.EvalSampleDailyMax {
		if _, err := holder.Exec(t.Context(), `INSERT INTO ai_eval_samples (tenant_id, store_id, source_kind, source_id, signal, sampled_on, question, created_at) VALUES ($1,$2,'chat_turn',$3,'staff_words','2026-11-27','别路抽的',now())`,
			env.shop.Res.TenantID, store, uuid.New()); err != nil {
			t.Fatal(err)
		}
	}
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := storeai.SampleEvalCases(t.Context(), env.tx, env.shop.Res.TenantID, store, afterDay)
		done <- result{n, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("the sampler did not wait for the day lock: %+v", r)
	case <-time.After(300 * time.Millisecond):
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || r.n != 0 {
		t.Fatalf("sampled %+v after the other sampler filled the day", r)
	}
	if rows := env.rows(t); len(rows) != storeai.EvalSampleDailyMax {
		t.Fatalf("rows = %d, want the cap %d", len(rows), storeai.EvalSampleDailyMax)
	}
}
