package ai

import (
	"maps"
	"slices"
	"strings"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// defaultDraftTool 是默认发的一个起草工具和它的用法要点（可为空）：Rules 是技能文件里规则标记的键（skills.go 的 {{键: 原文}}），不是文字。
type defaultDraftTool struct {
	Name  string
	Rules []string
}

// defaultDraftToolList 是 tool-trim 约束开着（默认）时员工对话默认就发的起草工具，Rules 指向压进工具说明的最常用的一两条要点：
// 要点的文字只在 skills/ 下的技能文件里写一处，这里只记键，拼进工具说明时按键取技能文件的原文（#609）。技能本身照旧可用。
// 标记写法 {{键: 原文}}（键是小写字母、数字、下划线和点，原文一行、不含花括号），见 backend/README.md「技能按需加载」。
// 键在技能文件里找不到时程序启动就 panic。compose_draft 和 update_draft_params 不在表里：它们总是发。表里没有的起草工具不进工具列表，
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
// 工单 #615 起员工对话里开单改用填槽位的 fill_order（open_order 被它代替、不进对话工具），表里第一个换成它；
// 代约和改约同样改用 fill_appointment（代替 create_appointment 和 reschedule_appointment），两行并成它一行，放在原来的位置。
var defaultDraftToolList = []defaultDraftTool{
	{"fill_order", []string{"fill_order.slots", "fill_order.choose", "fill_order.missing", "fill_order.new_customer", "fill_order.designated", "fill_order.blank_posts"}},
	{"checkout_orders", []string{"checkout.preview", "checkout.pay_total", "checkout.debt"}},
	{"open_groupbuy_order", []string{"groupbuy.unlinked", "groupbuy.deals", "groupbuy.items"}},
	{"add_order_item", []string{"order.add_find"}},
	{"set_order_item_staff", nil},
	{"adjust_card", nil},
	{"fill_appointment", []string{"fill_appointment.slots", "fill_appointment.choose", "fill_appointment.missing", "fill_appointment.conflict", "appt.timezone"}},
	{"cancel_appointment", []string{"appt.cancel_reason"}},
	{"open_card", nil},
	{"recharge_card", nil},
	{"remove_order_item", []string{"order.remove_find"}},
	{"reprice_order_item", []string{"reprice.reason"}},
}

// defaultDraftHints 是每个默认起草工具拼好的用法要点（工具名 → 文字，没有要点的不在里面），启动时按技能文件算好。
var defaultDraftHints = mustDraftHints(defaultDraftToolList, skills)

// mustDraftHints 按键从技能文件取每个工具的要点原文，用「；」连起来、句末补「。」；键找不到，或技能文件里标了规则却没有工具用它，就 panic。
func mustDraftHints(list []defaultDraftTool, from []Skill) map[string]string {
	rules := map[string]string{}
	for _, skill := range from {
		maps.Copy(rules, skill.Rules)
	}
	used := map[string]bool{}
	hints := map[string]string{}
	for _, d := range list {
		texts := make([]string, len(d.Rules))
		for i, key := range d.Rules {
			text, ok := rules[key]
			if !ok {
				panic("ai: tool " + d.Name + " hint key " + key + " is not marked in any skill file")
			}
			texts[i] = text
			used[key] = true
		}
		if len(texts) > 0 {
			hints[d.Name] = strings.Join(texts, "；") + "。"
		}
	}
	for key := range rules {
		if !used[key] {
			panic("ai: skill rule " + key + " is marked but no default draft tool uses it")
		}
	}
	return hints
}

// deferredReadTools 是 tool-trim 开着时移到按需取用（tool_search）的不常用管理配置与历史明细只读工具；
// 名单固定、按调用者权限过滤后按名字排序，保持前缀缓存稳定。核心日常读工具（lookup_customer_context、quote_price、
// find_orders、search_customers、list_items、list_staff_options、list_open_orders、list_appointments 等）留在默认列表；
// list_staff 移出默认列表以避免与 list_staff_options 冲突。
var deferredReadTools = map[string]bool{
	"get_aftersale":                   true,
	"get_collection":                  true,
	"get_commission_scheme":           true,
	"get_import_batch":                true,
	"get_order_refundable":            true,
	"get_payroll":                     true,
	"get_staff_attendance":            true,
	"get_trend_series":                true,
	"get_trend_snapshot":              true,
	"list_aftersales":                 true,
	"list_attendance_summary":         true,
	"list_audit_log":                  true,
	"list_base_salaries":              true,
	"list_card_adjustments":           true,
	"list_card_counts":                true,
	"list_card_ledger":                true,
	"list_card_points":                true,
	"list_card_upgrade_rules":         true,
	"list_card_upgrades":              true,
	"list_collections":                true,
	"list_commission_scheme_versions": true,
	"list_half_turn_items":            true,
	"list_import_batches":             true,
	"list_my_attendance":              true,
	"list_payroll_adjustments":        true,
	"list_payroll_months":             true,
	"list_permissions":                true,
	"list_role_options":               true,
	"list_roles":                      true,
	"list_rotation_events":            true,
	"list_setting_changes":            true,
	"list_shifts":                     true,
	"list_staff":                      true,
	"list_staff_shifts":               true,
	"list_trend_accounts":             true,
	"list_trend_keywords":             true,
	"payroll_precheck_facts":          true,
	"preview_card_refund":             true,
}

// IsDeferredReadTool 报告 name 是否在按需取用的不常用只读工具名单里。
func IsDeferredReadTool(name string) bool { return deferredReadTools[name] }

// SplitChatTools 把员工对话里调用者可用的工具分成默认发的 loaded 和按需取用的 deferred（都按名字排序）：
// tool-trim 约束开着时：
//   - 起草工具里只有 defaultDraftToolList、所有 fill_* 槽位填充工具和 compose_draft 留在 loaded（加上各自的用法要点），其余进 deferred；
//   - 只读工具里 deferredReadTools 中的不常用管理配置查询进 deferred，其余和 update_draft_params 留在 loaded。
//
// tool-trim 被关掉时 loaded 就是 registry 给的全部工具，deferred 为空，和以前逐字节相同。
// 同一调用者（同一权限）的结果固定，不随对话变化，前缀缓存才稳。
func SplitChatTools(registry *ops.Registry, caller ops.Caller, off ConstraintsOff) (loaded, deferred []ops.Tool) {
	all := registry.ChatTools(caller)
	if off.Has(ConstraintToolTrim) {
		return all, nil
	}
	for _, tool := range all {
		if !tool.Draft {
			if deferredReadTools[tool.Name] {
				deferred = append(deferred, tool)
			} else {
				loaded = append(loaded, tool)
			}
			continue
		}
		if tool.Name == ops.ComposeDraft {
			loaded = append(loaded, tool)
			continue
		}
		isFill := strings.HasPrefix(tool.Name, ops.FillPrefix)
		inDefault := slices.ContainsFunc(defaultDraftToolList, func(d defaultDraftTool) bool { return d.Name == tool.Name })
		if !isFill && !inDefault {
			deferred = append(deferred, tool)
			continue
		}
		if hint := defaultDraftHints[tool.Name]; hint != "" {
			tool.Description += " " + hint
		}
		loaded = append(loaded, tool)
	}
	return loaded, deferred
}

// deferredPromptText 是系统提示里按需取用工具的区块：列名字和一句话说明（deferred 已按名字排序）；没有时为空。
// 文字只由调用者的权限决定，不随对话变。低风险操作（带 ops.DirectNote）保留其直接执行说明，不再误写为只创建草稿。
// 起草工具区块第二句说清工具列表加这里就是全部起草工具（#624）。
func deferredPromptText(deferred []ops.Tool) string {
	if len(deferred) == 0 {
		return ""
	}
	var drafts, reads []ops.Tool
	for _, tool := range deferred {
		if tool.Draft {
			drafts = append(drafts, tool)
		} else {
			reads = append(reads, tool)
		}
	}
	var out strings.Builder
	if len(drafts) > 0 {
		out.WriteString("可按需取用的起草工具：下面这些写操作没有放进工具列表，要用时先用 " + ToolSearchName + " 取它的说明和参数，取到后才能调用；标明直接改好的低风险操作在员工明确要求时直接执行，其余调用只创建草稿。\n")
		out.WriteString("你能用的起草工具只有工具列表里的和下面列出的这些；要做的写操作在两处都没有对应的起草工具，就是没有对应的工具：直接说明你不能做，请有权限的同事在系统里操作，不要先追问细节，也不要用 " + ToolSearchName + " 找这里没列出的起草工具。\n")
		for _, tool := range drafts {
			desc := tool.Description
			if !strings.HasSuffix(desc, ops.DirectNote) {
				desc = strings.TrimSuffix(desc, ops.DraftNote)
			}
			out.WriteString("- " + tool.Name + "：" + desc + "\n")
		}
	}
	if len(reads) > 0 {
		if out.Len() > 0 {
			out.WriteString("\n")
		}
		out.WriteString("可按需取用的只读工具：下面这些不常用的查询工具没有放进工具列表，要用时先用 " + ToolSearchName + " 取它的说明和参数，取到后即可调用。\n")
		for _, tool := range reads {
			out.WriteString("- " + tool.Name + "：" + tool.Description + "\n")
		}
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
