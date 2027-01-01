package storeobs

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// #716：告警判定（阈值、工具报错/未登记名字过滤、在线质量、趋势）是纯输入函数，不连库、不依赖 storeai 夹具；
// 阈值与提醒正文的关键内容与原集成测试期望一致。
func TestAlertJudgeIsPureInput(t *testing.T) {
	// 花费：不到阈值/到 80%/到 100%/未设上限。
	if warn, full := spendLevels(0, 1<<60); warn || full {
		t.Fatal("no limit must not breach")
	}
	limit := int64(100) * 100 * aiusage.CostPerCent // 100 元上限的 limit 值：spent 用同一 CostPerCent 单位
	if warn, full := spendLevels(100, limit/2); warn || full {
		t.Fatalf("50%%: warn=%v full=%v", warn, full)
	}
	if warn, full := spendLevels(100, limit*80/100); !warn || full {
		t.Fatalf("80%%: warn=%v full=%v", warn, full)
	}
	if warn, full := spendLevels(100, limit); !warn || !full {
		t.Fatalf("100%%: warn=%v full=%v", warn, full)
	}
	// 工具报错率：次数不够或比例不够不报；刚好 20 次、50% 报；提醒正文有工具名/次数/去哪看，不含顾客资料。
	tools := []dbgen.AlertToolCallsRow{
		{Tool: "list_customers", Calls: 19, Failures: 19},
		{Tool: "get_bill", Calls: 40, Failures: 19},
	}
	c := alertCounts{tools: tools}
	if got := judgeAlerts(c); len(got) != 0 {
		t.Fatalf("below threshold breaches = %+v", got)
	}
	c.tools = append(c.tools, dbgen.AlertToolCallsRow{Tool: "create_customer", Calls: 20, Failures: 10})
	got := judgeAlerts(c)
	if len(got) != 1 || got[0].metric != "tool_errors:create_customer" || !strings.Contains(got[0].text, "create_customer") || !strings.Contains(got[0].text, "20 次") || !strings.Contains(got[0].text, "AI 运行记录") {
		t.Fatalf("tool breach = %+v", got)
	}
	// 带手机号/非法的名字不报；不在本次目录里的名字不报（knownTools）。
	c = alertCounts{
		knownTools: map[string]bool{"list_items": true, "made_up_tool": false, "a13800000001": true, "张先生查询": true},
		tools: []dbgen.AlertToolCallsRow{
			{Tool: "13800000001", Calls: 30, Failures: 30},
			{Tool: "张先生查询", Calls: 30, Failures: 30},
			{Tool: "a13800000001", Calls: 30, Failures: 30},
			{Tool: "made_up_tool", Calls: 30, Failures: 30},
		},
	}
	if got := judgeAlerts(c); len(got) != 0 {
		t.Fatalf("non-reportable tools breached: %+v", got)
	}
	// 失败事件 >=3、重试 >=1、草稿 >=10 且拒 >=50%、耗时 >=5s 且 >=2 倍、填槽命中 <50%、直接执行撤回 >=30%。
	c = alertCounts{failedEvents: 3, retryingEvents: 1, drafted: 10, rejected: 5, latency: dbgen.AlertChatLatencyRow{RecentTurns: 10, BaseTurns: 30, RecentMedianMs: 5000, BaseMedianMs: 2500}, slotfillCalls: 10, slotfillOneShot: 4, directActions: 5, directUndone: 2}
	got = judgeAlerts(c)
	metrics := map[string]bool{}
	for _, b := range got {
		metrics[b.metric] = true
	}
	for _, want := range []string{"failed_events", "retrying_events", "draft_rejections", "answer_latency", "slotfill_hit_rate", "direct_action_undo"} {
		if !metrics[want] {
			t.Errorf("missing breach %s in %+v", want, got)
		}
	}
	// 提醒正文指向的页面要存在：命中率和撤回率在「设置」里的「AI 成效」；在线评分和循环页面上不展示，不让人去找。
	c.onlineQuality = dbgen.AlertOnlineQualityRow{SampledTurns: 10, JudgedTurns: 10, LoopTurns: 2, AvgFaithfulness: 0.5, AvgRelevancy: 0.5}
	seen := 0
	for _, b := range judgeAlerts(c) {
		switch b.metric {
		case "slotfill_hit_rate", "direct_action_undo":
			seen++
			if !strings.HasSuffix(b.text, "具体看「设置」里的「AI 成效」。") {
				t.Errorf("%s text = %q", b.metric, b.text)
			}
		case "online_faithfulness_drop", "online_relevancy_drop", "online_loop_spike":
			seen++
			if strings.Contains(b.text, "具体看") || strings.Contains(b.text, "AI 健康") {
				t.Errorf("%s text = %q", b.metric, b.text)
			}
		}
	}
	if seen != 5 {
		t.Errorf("checked %d alert texts, want 5", seen)
	}
	// 趋势：登录失效按平台报；错误 >=5 报。
	if got := trendBreaches(trendAlertCounts{loginExpired: []string{"meituan"}, errors: 4}); len(got) != 1 || got[0].metric != "trend_login:meituan" || !strings.Contains(got[0].text, "重新登录") {
		t.Fatalf("trend breaches = %+v", got)
	}
	if got := trendBreaches(trendAlertCounts{errors: 5}); len(got) != 1 || got[0].metric != "trend_errors" {
		t.Fatalf("trend error breaches = %+v", got)
	}
}
