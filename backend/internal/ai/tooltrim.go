package ai

import (
	"slices"
	"strings"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// defaultDraftTool 是默认发的一个起草工具和它的用法要点（可为空）。
type defaultDraftTool struct{ Name, Hint string }

// defaultDraftToolList 是 tool-trim 约束开着（默认）时员工对话默认就发的起草工具，Hint 是压进工具说明的最常用的一两条要点（取自
// skills/ 下的技能文件，技能本身照旧可用）。compose_draft 和 update_draft_params 不在表里：它们总是发。表里没有的起草工具不进工具列表，
// 只在提示里列名字，模型用 tool_search 取到定义后才能调（#568）。
//
// 出处（2026-12-06 统计）：
//   - 用例期望：python3 -c 统计 backend/internal/ai/eval/cases.json 里 expected_calls 的起草工具，共 13 个，
//     open_order 4、checkout_orders 2，其余各 1（set_order_item_staff、open_groupbuy_order、adjust_card、create_appointment、
//     reschedule_appointment、cancel_appointment、open_card、recharge_card、add_order_item、remove_order_item、reprice_order_item）。
//   - 真模型运行记录：统计 docs/ai-eval/20261204-deepseek-v4.1-flash-v5.json、-v6.json、20261205-deepseek-v4.1-flash-v7.json 里每个用例 sources 的起草工具调用，
//     open_order 6、checkout_orders 6、open_groupbuy_order 5、add_order_item 4，上面其余 9 个各 3，另有 create_customer 1（不在期望里，偶发，不进表）。
//   - 评测录像 baseline.cassette.json 是 oracle 按期望录的，调用次数等于用例期望，不另给信息。
//
// 表里的 13 个就是上面两处出现过的全部起草工具：两处没有出现的都按需取。次序按调用次数从多到少。
var defaultDraftToolList = []defaultDraftTool{
	{"open_order", "先 search_customers 找顾客，重名先问不猜；手机号查不到就 compose_draft 先 create_customer 再开单。要带男客或女客、员工；说了员工没说指定就按指定开并说明，没提的岗位留空，缺几项一次问齐。"},
	{"checkout_orders", "结账前先用 preview_checkout 试算；每张单的支付合计必须等于它的实收，挂账的支付方式是 debt。"},
	{"open_groupbuy_order", "先用 list_redemptions（unlinked_only=true）找已核销、未关联的券，再用 list_groupbuy_deals 找团购商品；开单项目必须包含团购商品对应的项目。"},
	{"add_order_item", "先用 list_open_orders 找到要加项目的那张挂单。"},
	{"set_order_item_staff", ""},
	{"adjust_card", ""},
	{"create_appointment", "起草前先用 list_appointments 查那位员工那个时段有没有冲突，有冲突先问员工换时间或换人；时间带 +08:00，开始不能早于当前时刻。"},
	{"reschedule_appointment", "起草前先用 list_appointments 查新时段有没有冲突。"},
	{"cancel_appointment", "必须选原因（顾客取消、门店取消、改约或其他），选其他要写说明；员工没说就问。"},
	{"open_card", ""},
	{"recharge_card", ""},
	{"remove_order_item", "先用 list_open_orders 找到那张挂单。"},
	{"reprice_order_item", "改价必须有原因，员工没说就问。"},
}

// SplitChatTools 把员工对话里调用者可用的工具分成默认发的 loaded 和按需取用的 deferred（都按名字排序）：
// tool-trim 约束开着时，起草工具里只有 defaultDraftToolList 和 compose_draft 留在 loaded（加上各自的用法要点），其余进 deferred；
// 只读工具和 update_draft_params 总是在 loaded。tool-trim 被关掉时 loaded 就是 registry 给的全部工具，deferred 为空，和以前逐字节相同。
// 同一调用者（同一权限）的结果固定，不随对话变化，前缀缓存才稳。
func SplitChatTools(registry *ops.Registry, caller ops.Caller, off ConstraintsOff) (loaded, deferred []ops.Tool) {
	all := registry.ChatTools(caller)
	if off.Has(ConstraintToolTrim) {
		return all, nil
	}
	for _, tool := range all {
		if !tool.Draft || tool.Name == ops.ComposeDraft {
			loaded = append(loaded, tool)
			continue
		}
		i := slices.IndexFunc(defaultDraftToolList, func(d defaultDraftTool) bool { return d.Name == tool.Name })
		if i < 0 {
			deferred = append(deferred, tool)
			continue
		}
		if hint := defaultDraftToolList[i].Hint; hint != "" {
			tool.Description += " " + hint
		}
		loaded = append(loaded, tool)
	}
	return loaded, deferred
}

// deferredPromptText 是系统提示里「可按需取用的起草工具」区块：列名字和一句话说明（deferred 已按名字排序）；没有时为空。
// 文字只由调用者的权限决定，不随对话变。
func deferredPromptText(deferred []ops.Tool) string {
	if len(deferred) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("可按需取用的起草工具：下面这些起草工具没有放进工具列表，要用时先用 " + ToolSearchName + " 取它的说明和参数，取到后才能调用；调用同样只创建草稿。\n")
	for _, tool := range deferred {
		out.WriteString("- " + tool.Name + "：" + strings.TrimSuffix(strings.TrimSuffix(tool.Description, ops.DraftNote), ops.DirectNote) + "\n")
	}
	return out.String()
}

// DefaultDraftToolNames 返回 tool-trim 开着时默认发的起草工具名（不含总是发的 compose_draft），次序同 defaultDraftToolList。
func DefaultDraftToolNames() []string {
	names := make([]string, len(defaultDraftToolList))
	for i, d := range defaultDraftToolList {
		names[i] = d.Name
	}
	return names
}
