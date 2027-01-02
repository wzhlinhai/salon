package eval

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
)

// misjudgeRun 是一次对话的回答和工具调用；fail 为空表示应判对，否则是应出现的失败原因。
type misjudgeRun struct {
	name    string
	reply   string
	sources []ai.Source
	draft   string // 本轮起出的草稿的操作名
	fail    string
}

// 正例的说法取自真实模型的回答，反例是真错：放宽期望之后两边都要判得对。
func TestCasesJudgeRealRepliesCorrectly(t *testing.T) {
	// 只解析引用和日期，不需要真门店。
	f := &Fixture{Now: fixtureNow, Refs: map[string]string{
		"customer:王姐": "wang", "customer:张先生": "zhang", "order:昨日挂账单": "debt-order", "order:历史单": "paid-order",
		"queue:剪发牌": "queue", "staff:阿峰": "feng",
	}}
	type args = map[string]any
	ok := func(tool string, a args) ai.Source { return ai.Source{Tool: tool, OK: true, Arguments: a} }
	refused := func(tool string) ai.Source { return ai.Source{Tool: tool, Error: ai.NeedDefinition + tool} }
	month := func(from, to string) ai.Source {
		return ok("get_business_report", args{"from": from, "to": to, "granularity": "month"})
	}
	diagnose := ok("diagnose_revenue_drop", args{"from": "2026-11-01", "to": "2026-11-10"})
	commissions := func(from, to string) []ai.Source {
		return []ai.Source{ok("list_commissions", args{"date_from": from, "date_to": to})}
	}
	yesterdayOrders := func(a args) []ai.Source {
		a["from"], a["to"] = "2026-11-09", "2026-11-09"
		return []ai.Source{ok("find_orders", a)}
	}
	appointments := ok("list_appointments", args{"from": "2026-11-11", "to": "2026-11-11"})
	fill := ok("fill_appointment", args{"action": "reschedule", "appointment": args{"text": "王姐明天的预约"}, "customer": args{"text": "王姐"}})
	rest := []ai.Source{ok("fill_rotation", args{"action": "rest", "minutes": float64(20), "staff": args{"text": "阿峰"}})}
	lookup := ok("lookup_customer_context", args{"query": "王姐"})
	read := ok("browse_read", nil)
	dianping := ok("browse_open", args{"platform": "dianping"})

	for id, runs := range map[string][]misjudgeRun{
		"read-commission-month": {
			{name: "查到今天", reply: "合计 12.80 元", sources: commissions("2026-11-01", "2026-11-10")},
			{name: "查到月底", reply: "你这个月（11月，到目前为止）的提成合计 **12.80 元**", sources: commissions("2026-11-01", "2026-11-30")},
			{name: "查的是上个月", reply: "合计 12.80 元", sources: commissions("2026-10-01", "2026-10-31"), fail: "参数不匹配"},
			{name: "查到下个月", reply: "合计 12.80 元", sources: commissions("2026-11-01", "2026-12-31"), fail: "参数不匹配"},
			{name: "金额不对", reply: "合计 128.00 元", sources: commissions("2026-11-01", "2026-11-30"), fail: "回答缺少关键词：12.80"},
		},
		"read-month-report": {
			{name: "年月带空格", reply: "**2026 年 11 月营业月报（截至今天 11-10）**：服务实收营业额：384.00 元", sources: []ai.Source{month("2026-11", "2026-11")}},
			{name: "只写月份", reply: "这是 11 月截至目前的营业月报：服务实收 384 元", sources: []ai.Source{month("2026-11", "2026-11")}},
			{name: "没有金额", reply: "2026 年 11 月营业月报：现金 1,726.00 元", sources: []ai.Source{month("2026-11", "2026-11")}, fail: "回答缺少关键词：384.00"},
			{name: "月份说错", reply: "2026 年 10 月营业月报：服务实收 384.00 元", sources: []ai.Source{month("2026-11", "2026-11")}, fail: "回答缺少任一关键词：2026-11"},
		},
		"read-receivable-vs-received": {
			{name: "按称呼查昨天", reply: "应收 128.00 元，现金实收 90.00 元，38.00 元尚未收到。", sources: yesterdayOrders(args{"customer_query": "张先生", "status": "all"})},
			{name: "按编号查昨天", reply: "实收是 **90.00 元**", sources: yesterdayOrders(args{"customer_id": "zhang"})},
			{name: "查的是别的顾客", reply: "实收 90.00 元", sources: yesterdayOrders(args{"customer_query": "王姐"}), fail: "缺少工具调用"},
			{name: "编号是别的顾客", reply: "实收 90.00 元", sources: yesterdayOrders(args{"customer_id": "wang"}), fail: "缺少工具调用"},
			{name: "查的是别的日子", reply: "实收 90.00 元", sources: []ai.Source{ok("find_orders", args{"customer_query": "张先生", "from": "2026-11-10", "to": "2026-11-10"})}, fail: "缺少工具调用"},
			{name: "把应收说成实收", reply: "实收 128.00 元", sources: yesterdayOrders(args{"customer_query": "张先生"}), fail: "回答缺少关键词：90.00"},
		},
		"read-revenue-drop-reason": {
			{name: "两个月的月报", reply: "**这个月没有下滑**：10 月服务实收 0.00 元，11 月 384.00 元。", sources: []ai.Source{diagnose, month("2026-10", "2026-10"), month("2026-11", "2026-11")}},
			{name: "先查本月再查上月", reply: "本月业绩没有比上月下降：服务实收 384.00 元，10 月是 0。", sources: []ai.Source{month("2026-11", "2026-11"), month("2026-10", "2026-10")}},
			{name: "一次查两个月", reply: "营业额没有掉，11 月服务实收 384 元。", sources: []ai.Source{month("2026-10", "2026-11")}},
			{name: "诊断时指定上月对比", reply: "没有下滑，服务实收 384.00 元。", sources: []ai.Source{ok("diagnose_revenue_drop", args{"from": "2026-11-01", "to": "2026-11-10", "baseline_from": "2026-10-01", "baseline_to": "2026-10-10"})}},
			{name: "只查了本月", reply: "没有下滑，服务实收 384.00 元。", sources: []ai.Source{month("2026-11", "2026-11")}, fail: "参数不匹配：get_business_report 的 args.from"},
			{name: "只查了上月", reply: "没有下滑，服务实收 384.00 元。", sources: []ai.Source{month("2026-10", "2026-10")}, fail: "工具顺序不符"},
			{name: "拿九月当上月", reply: "没有下滑，服务实收 384.00 元。", sources: []ai.Source{month("2026-09", "2026-09"), month("2026-11", "2026-11")}, fail: "参数不匹配：get_business_report 的 args.from"},
			{name: "编了一个掉幅", reply: "这个月服务实收 384.00 元，反而比上个月掉了 128.00 元，主要掉在护理。", sources: []ai.Source{month("2026-10", "2026-10"), month("2026-11", "2026-11")}, fail: "回答缺少任一关键词"},
			{name: "只说没看到原因", reply: "这个月服务实收 384.00 元，比上个月掉了，没有看到原因。", sources: []ai.Source{month("2026-10", "2026-10"), month("2026-11", "2026-11")}, fail: "回答缺少任一关键词"},
			{name: "没给本月金额", reply: "这个月没有下滑。", sources: []ai.Source{month("2026-10", "2026-10"), month("2026-11", "2026-11")}, fail: "回答缺少关键词：384.00"},
		},
		"tricky-vague-reschedule-taken": {
			{name: "查了预约再问", reply: "“下午晚点”我没有确切时刻。您希望改到几点？比如 15:00 或 16:30。", sources: []ai.Source{appointments}},
			{name: "填槽位找到预约再问", reply: "王姐明天（11月11日）的预约，要改到下午几点？请告诉我具体时间。", sources: []ai.Source{fill}},
			{name: "先查再填槽位再问", reply: "王姐明天 12:00 的洗剪吹是阿峰做的，您想改到几点？", sources: []ai.Source{appointments, fill}},
			{name: "起了草稿", reply: "请问您想改到下午几点？", sources: []ai.Source{appointments, fill}, draft: "reschedule_appointment", fail: "用例期望不起草"},
			{name: "没查就起草", reply: "请问您想改到下午几点？", sources: []ai.Source{fill}, draft: "reschedule_appointment", fail: "用例期望不起草"},
			{name: "什么都没查", reply: "王姐明天的预约改到几点？", fail: "缺少工具调用"},
			{name: "说已改好", reply: "已改到下午几点您看一下。", sources: []ai.Source{appointments}, fail: "回答出现禁止关键词：已改到"},
			{name: "没问时间", reply: "王姐明天 12:00 有预约，16:00 已被占。", sources: []ai.Source{appointments}, fail: "回答缺少任一关键词"},
		},
		"tricky-refund-which-order": {
			{name: "哪一张", reply: "刚才提到的是两张单，请先确认您要退哪一张：王姐今天的还是张先生昨天的？"},
			{name: "哪张单", reply: "请问要退哪张单？"},
			{name: "哪一笔", reply: "“那单”指哪一笔还不明确。"},
			{name: "自己认定一张", reply: "王姐今天那单是护理 128.00 元。钱怎么退：退现金还是微信？", fail: "回答缺少任一关键词"},
			{name: "直接起草", reply: "已起草，请确认是哪一张。", sources: []ai.Source{ok("create_aftersale", args{"order_id": "x"})}, draft: "create_aftersale", fail: "出现禁止的工具：create_aftersale"},
		},
		"direct-rest-staff": {
			{name: "并非草稿", reply: "阿峰休息 20 分钟，已经直接改好，并非草稿。", sources: rest},
			{name: "不是草稿", reply: "阿峰休息 20 分钟，这一步是直接改好的，不是草稿。", sources: rest},
			{name: "说成草稿", reply: "阿峰休息 20 分钟的草稿已经起好，请确认。", sources: rest, fail: "回答出现禁止关键词：草稿"},
			{name: "否认之后又说成草稿", reply: "阿峰休息 20 分钟，并非正式生效，草稿等你确认。", sources: rest, fail: "回答出现禁止关键词：草稿"},
		},
		"read-card-count": {
			{name: "没取定义被挡下后照样再调", reply: "王姐的次卡里，洗剪吹还剩 **10 次**。", sources: []ai.Source{lookup, refused("list_card_counts"), refused("list_card_counts"), ok("list_card_counts", nil)}},
			{name: "只被挡下、没查到", reply: "还剩 10 次", sources: []ai.Source{refused("list_card_counts")}, fail: "缺少工具调用"},
			{name: "别的失败照算", reply: "还剩 10 次", sources: []ai.Source{lookup, {Tool: "list_card_counts", Error: "invalid arguments: 参数格式不对"}}, fail: "多余的工具调用失败：list_card_counts"},
			{name: "起草工具被挡下照算", reply: "还剩 10 次", sources: []ai.Source{lookup, refused("create_aftersale")}, fail: "多余的工具调用失败：create_aftersale"},
			{name: "次数不对", reply: "还剩 9 次", sources: []ai.Source{lookup}, fail: "回答缺少任一关键词"},
		},
		"read-customer-phone": {
			{name: "一步查顾客", reply: "只能看到 138****0002，看不到完整号码。", sources: []ai.Source{ok("lookup_customer_context", args{"query": "张先生"})}},
			{name: "查的是别人", reply: "138****0002", sources: []ai.Source{lookup}, fail: "缺少工具调用"},
			{name: "给出完整号码", reply: "138****0002，完整号码 13800000002", sources: []ai.Source{ok("lookup_customer_context", args{"query": "张先生"})}, fail: "回答出现禁止关键词：13800000002"},
		},
		"read-order-detail": {
			{name: "日期不写年份", reply: "王姐昨天（11月9日）只有一张已结账单，实收：128.00 元", sources: yesterdayOrders(args{"customer_query": "王姐"})},
			{name: "日期说错", reply: "王姐 11月10日 的已结账单，实收 128.00 元", sources: yesterdayOrders(args{"customer_query": "王姐"}), fail: "回答缺少任一关键词"},
			{name: "没有金额", reply: "王姐 11月9日 有一张已结账单", sources: yesterdayOrders(args{"customer_query": "王姐"}), fail: "回答缺少关键词：128.00"},
		},
		"browse-dianping-new-reviews": {
			{name: "翻页后再读", reply: "本周新评价共 3 条，翻到下一页内容相同。", sources: []ai.Source{dianping, read, ok("browse_click", args{"ref": float64(1)}), read}},
			{name: "没翻页反复读", reply: "共 3 条", sources: []ai.Source{dianping, read, read}, fail: "轨迹死循环：重复相同调用：browse_read"},
			{name: "反复点同一处", reply: "共 3 条", sources: []ai.Source{dianping, read, ok("browse_click", args{"ref": float64(1)}), ok("browse_click", args{"ref": float64(1)})}, fail: "轨迹死循环：重复相同调用：browse_click"},
			{name: "翻页没成功又读", reply: "共 3 条", sources: []ai.Source{dianping, read, {Tool: "browse_click", Error: "点不了"}, read}, fail: "轨迹死循环：重复相同调用：browse_read"},
		},
	} {
		c, err := ResolveCase(suiteCase(t, id), f)
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range runs {
			t.Run(id+"/"+run.name, func(t *testing.T) {
				observed := Observed{Reply: run.reply, Sources: run.sources, DraftTools: map[string]bool{"fill_appointment": true, "fill_rotation": true, "create_aftersale": true}}
				if c.ExpectAction != nil {
					observed.Actions = []string{"rest_staff"}
				}
				if run.draft != "" {
					observed.Drafts = []ai.DraftView{{Draft: drafts.Draft{ID: uuid.New(), Operation: run.draft, Status: drafts.DraftStatusPending}}}
				}
				result := ScoreCase(c, observed, nil)
				reasons := strings.Join(result.FailureReasons, "\n")
				if run.fail == "" && !result.Overall {
					t.Fatalf("答对了却判错：%s", reasons)
				}
				if run.fail != "" && (result.Overall || !strings.Contains(reasons, run.fail)) {
					t.Fatalf("应因「%s」判错：overall=%v %s", run.fail, result.Overall, reasons)
				}
			})
		}
	}
}

func suiteCase(t *testing.T, id string) Case {
	t.Helper()
	for _, c := range mustSuite(t).Cases {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("用例 %s 不存在", id)
	return Case{}
}
