package storeai

import (
	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 运行内置工具的能力表（#711）：每个运行内置工具在 builtinTools 一处声明它的全部属性——
// 可见于哪些运行（门店/员工/汇总）、算不算写（重复检测、wrote 判定、写后保存策略）、是否必须过分类器、软收尾后是否还算收尾工具、
// alert 统计是否把它当工具（工具名是否会夹带顾客资料时按白名单另算）、结果是否数字回显（不算事实）。
// 工具定义本身仍来自各自的 ops.Tool 变量（描述/参数只写一份）；注册工具（读工具、普通起草、fill_*）和 MCP/循环工具
// 不在这张表里（它们是否可见由注册表/MCP/循环按运行种类决定）。新增内置工具只改这里的表，不再散在 run.go/alerts.go/reminder_numbers.go。
type builtinToolAttrs struct {
	tool       ops.Tool
	name       string // 非空时覆盖 tool.Name（用于并不由本包定义、但在写判定等属性上按内置处理的历史工具）
	runs       map[RunKind]bool
	write      bool
	classifier bool
	ending     bool
	alert      bool // 进告警名单（工具名不会夹带顾客资料的固定内置工具也列出来，便于统一计算）
	numberEcho bool
	// listed 表示该工具是否出现在后台运行的固定工具表 rc.tools() 里（Loop/MCP 自己追加的工具不在此列，只声明能力属性）。
	listed bool
}

func (s builtinToolAttrs) toolName() string {
	if s.name != "" {
		return s.name
	}
	return s.tool.Name
}

func runsOf(ks ...RunKind) map[RunKind]bool {
	m := make(map[RunKind]bool, len(ks))
	for _, k := range ks {
		m[k] = true
	}
	return m
}

// builtinTools 是运行内置工具的唯一能力声明（顺序同各运行工具表：普通工具按名字稳定排序时由调用方决定）。
// 行为与改前逐工具一致：previous 的可见列表、isWriteTool、classifierTools、endingTools、alert 名单、numberEchoTools。
var builtinTools = []builtinToolAttrs{
	// 读工具的包装（注册表工具另算）：记忆四件、知识搜索只在门店/员工运行，汇总运行没有。
	{tool: memoryTools[0], runs: runsOf(RunStore, RunEmployee), alert: true, listed: true},
	{tool: memoryTools[1], runs: runsOf(RunStore, RunEmployee), alert: true, listed: true},
	{tool: memoryTools[2], runs: runsOf(RunStore, RunEmployee), alert: true, listed: true},
	{tool: memoryTools[3], runs: runsOf(RunStore, RunEmployee), alert: true, listed: true},
	{tool: searchKnowledgeTool, runs: runsOf(RunStore, RunEmployee), alert: true, listed: true},
	// 门店运行专用：交办/跟进/回访/汇总类。
	{tool: storeRunTools[0], runs: runsOf(RunStore), write: true, classifier: true, alert: true, listed: true},
	{tool: storeRunTools[1], runs: runsOf(RunStore), write: true, alert: true, listed: true},
	{tool: storeRunTools[2], runs: runsOf(RunStore), write: true, ending: true, alert: true, listed: true},
	{tool: storeRunTools[3], runs: runsOf(RunStore), write: true, alert: true, listed: true},
	{tool: storeRunTools[4], runs: runsOf(RunStore), write: true, alert: true, listed: true},
	{tool: saveTrendBriefTool, runs: runsOf(RunStore), write: true, alert: true},
	// 员工运行专用：提醒本人（过分类器）、结束。
	{tool: employeeRunTools[0], runs: runsOf(RunEmployee), write: true, classifier: true, ending: true, alert: true, numberEcho: true, listed: true},
	// 汇总运行专用：发出汇总、结束。
	{tool: digestRunTools[0], runs: runsOf(RunDigest), write: true, ending: true, alert: true, listed: true},
	// 三种后台运行都有的收尾：finish（汇总的 finish 定义与员工/门店不同描述，取 finishRunTool；digestRunTools[1] 是同名定义）。
	{tool: finishRunTool, runs: runsOf(RunStore, RunEmployee, RunDigest), ending: true, alert: true, numberEcho: true, listed: true},
	// 计划清单：门店/员工运行（汇总没有）；回显模型自己写的内容不算事实。
	{tool: planUpdateTool, runs: runsOf(RunStore, RunEmployee), alert: true, numberEcho: true, listed: true},
	// 循环自己执行的工具：read_tool_result/compact 只在门店/员工运行（LoopTools 仅在那里追加；汇总运行不带）。
	{tool: ai.LoopTools[0], runs: runsOf(RunStore, RunEmployee), alert: true, listed: false},
	{tool: ai.LoopTools[1], runs: runsOf(RunStore, RunEmployee), alert: true, listed: false},
	// delegate/load_skill/tool_search（及按需起草 tool_search 同名的 DeferredToolSearchTool）只在门店/员工运行。
	{tool: ai.DelegateTool, runs: runsOf(RunStore, RunEmployee), alert: true, listed: false},
	{tool: ai.LoadSkillTool, runs: runsOf(RunStore, RunEmployee), alert: true, listed: false},
	{tool: ai.ToolSearchTool, runs: runsOf(RunStore, RunEmployee), alert: true, listed: false},
	// 门店运行专用：升级到门店（零自由文字）。
	{tool: escalateToStoreTool, runs: runsOf(RunStore), alert: true, listed: false},
	// 下面是注册表里的两个趋势名单起草工具（不是本包定义的内置工具），旧 isWriteTool 把它们的调用算作写（wrote=true）；
	// 它们只在门店运行且带 TrendDraft 事件时由 trendTools 从注册表工具表取出，可见性仍由 trendTools/Registry 决定；这里保留写属性以免行为变化。
	{name: "add_trend_keywords", runs: runsOf(RunStore), write: true},
	{name: "add_trend_accounts", runs: runsOf(RunStore), write: true},
}

var builtinByName = func() map[string]builtinToolAttrs {
	out := make(map[string]builtinToolAttrs, len(builtinTools))
	for _, spec := range builtinTools {
		// 同名工具（finish 有两种描述、tool_search 两种描述）以先声明的能力为准；定义的选用仍由各运行工具表给。
		if _, exists := out[spec.toolName()]; !exists {
			out[spec.toolName()] = spec
		} else {
			// 合并可见运行（如 tool_search 两种描述同属门店/员工；finish 已在首条声明三运行）。
			prior := out[spec.toolName()]
			for k := range spec.runs {
				prior.runs[k] = true
			}
			prior.write = prior.write || spec.write
			prior.classifier = prior.classifier || spec.classifier
			prior.ending = prior.ending || spec.ending
			prior.alert = prior.alert || spec.alert
			prior.numberEcho = prior.numberEcho || spec.numberEcho
			out[spec.toolName()] = prior
		}
	}
	return out
}()

// builtinSpec 返回内置工具能力；不在表里（注册表工具、MCP 外部工具）返回 false。
func builtinSpec(name string) (builtinToolAttrs, bool) {
	spec, ok := builtinByName[name]
	return spec, ok
}

// visibleIn 报告内置工具在某种运行里是否在工具表中。动态事件条件（趋势简报/名单）由 trendTools 另外按事件筛。
func (s builtinToolAttrs) visibleIn(k RunKind) bool { return s.runs[k] }

// listedOrder 是门店/员工运行固定工具表里内置工具的顺序（与 #711 改动前 rc.tools 拼接顺序逐项一致；汇总运行直接返回 digestRunTools 定义）。
var listedOrder = map[RunKind][]string{
	RunStore:    {"memory_list", "memory_read", "memory_write", "memory_delete", "search_knowledge", "schedule_follow_up", "create_request", "hand_over", "cancel_request", "assign_revisit", "plan_update", "finish"},
	RunEmployee: {"memory_list", "memory_read", "memory_write", "memory_delete", "search_knowledge", "remind_me", "plan_update", "finish"},
}

// builtinToolsFor 按 listedOrder 取某运行固定工具表里的内置工具定义（不含趋势事件工具、循环工具、MCP/注册表工具）；
// 可见集合由 builtinTools 的 runs 声明过滤（表里列出的工具必须在该运行可见，否则测试会抓）。
func builtinToolsFor(k RunKind) []ops.Tool {
	var out []ops.Tool
	for _, name := range listedOrder[k] {
		spec, ok := builtinByName[name]
		if !ok || !spec.listed || !spec.visibleIn(k) {
			continue
		}
		out = append(out, spec.tool)
	}
	return out
}

// builtinToolVisible 报告 name 是不是某运行可见的内置工具（工具表中列出）。
func (rc *runContext) builtinToolVisible(name string) bool {
	if spec, ok := builtinSpec(name); ok {
		if !spec.visibleIn(rc.kind) {
			return false
		}
		// 趋势类工具只在对应事件的门店运行可见。
		switch name {
		case "save_trend_brief":
			return hasTrendEvent(rc.events)
		case "add_trend_keywords", "add_trend_accounts":
			return rc.kind == RunStore && hasTrendDraftEvent(rc.events)
		}
		return true
	}
	return false
}

// isWriteTool 报告工具调用是否写数据（门店/员工运行内置：内置表里 write；注册表/AI 循环工具按其本身的写判定由调用方处理）。
func isWriteTool(name string) bool {
	if spec, ok := builtinSpec(name); ok {
		return spec.write
	}
	return false
}

// isClassifierTool 报告内置工具是否必须经过分类器放行（唯一声明在 builtinTools）。
func isClassifierTool(name string) bool {
	spec, ok := builtinSpec(name)
	return ok && spec.classifier
}

// endingTools 是进软收尾后还留给模型的工具：由 builtinTools 的 ending 属性按运行种类得到。
func endingToolsFor(k RunKind) map[string]bool {
	out := map[string]bool{}
	for _, spec := range builtinTools {
		if spec.ending && spec.visibleIn(k) {
			out[spec.toolName()] = true
		}
	}
	return out
}

// numberEchoTool 报告工具结果是否是模型自己写的内容回显（不算数字事实）。
func numberEchoTool(name string) bool {
	spec, ok := builtinSpec(name)
	return ok && spec.numberEcho
}

// alertBuiltinToolNames 是告警统计白名单用到的后台内置工具名（按能力表 alert 属性）。
func alertBuiltinToolNames() []string {
	var out []string
	seen := map[string]bool{}
	for _, spec := range builtinTools {
		if spec.alert && !seen[spec.toolName()] {
			seen[spec.toolName()] = true
			out = append(out, spec.toolName())
		}
	}
	return out
}

// builtinToolNameSet 返回所有内置工具名（用于测试可见⇔可执行）。
func builtinToolNameSet() map[string]bool {
	out := map[string]bool{}
	for name := range builtinByName {
		out[name] = true
	}
	return out
}

// builtinToolListFor 返回某运行固定工具表里内置工具的声明顺序（测试核对可见列表用；汇总运行是 send_digest, finish）。
func builtinToolListFor(k RunKind) []string {
	if k == RunDigest {
		return []string{"send_digest", "finish"}
	}
	return append([]string(nil), listedOrder[k]...)
}

// builtinClassifierToolNames 是所有声明了 classifier 属性的内置工具名（测试核对分类器覆盖用）。
func builtinClassifierToolNames() map[string]bool {
	out := map[string]bool{}
	for _, spec := range builtinTools {
		if spec.classifier {
			out[spec.toolName()] = true
		}
	}
	return out
}

// numberEchoToolsForTest 返回能力表里 numberEcho 的工具名集合（供 NumberFacts.AddHistory 跳过模型自己写的回显结果）。
func numberEchoToolsForTest() map[string]bool {
	out := map[string]bool{}
	for _, spec := range builtinTools {
		if spec.numberEcho {
			out[spec.toolName()] = true
		}
	}
	return out
}
