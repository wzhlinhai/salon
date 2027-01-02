package storeai

import (
	"maps"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// builtinToolAttrs 是一个运行内置工具的全部属性（#711）：可见于哪些运行、算不算写（重复检测、wrote 判定、写后保存策略）、
// 是否必须过分类器、软收尾后还留不留给模型、告警统计认不认它的名字、结果是不是数字回显（不算事实）。
// 工具的名称、说明和参数写在各自的 ops.Tool 变量里；注册表工具、MCP 外部工具不在表里，可见与否由注册表权限和 MCP 配置决定。
type builtinToolAttrs struct {
	tool       ops.Tool
	name       string // 非空时覆盖 tool.Name（用于并不由本包定义、但在写判定等属性上按内置处理的历史工具）
	runs       map[RunKind]bool
	write      bool
	classifier bool
	ending     bool
	alert      bool // 进告警名单（工具名不会夹带顾客资料的固定内置工具也列出来，便于统一计算）
	numberEcho bool
	// listed 为 true 时 rc.tools() 按本表的顺序把它发给模型；为 false 的由 rc.tools() 另外按条件追加，或由循环追加，表里只声明属性。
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

// builtinTools 是运行内置工具的唯一能力声明。listed 的条目从上到下的顺序就是每种运行发给模型的顺序，挪动一条会改变模型看到的清单。
var builtinTools = func() []builtinToolAttrs {
	memTools := aimemory.Tools()
	return []builtinToolAttrs{
		// 记忆四件、知识搜索：门店/员工运行（汇总没有）。
		{tool: memTools[0], runs: runsOf(RunStore, RunEmployee), alert: true, listed: true},
		{tool: memTools[1], runs: runsOf(RunStore, RunEmployee), alert: true, listed: true},
		{tool: memTools[2], runs: runsOf(RunStore, RunEmployee), alert: true, listed: true},
		{tool: memTools[3], runs: runsOf(RunStore, RunEmployee), alert: true, listed: true},
		{tool: aimemory.SearchKnowledgeTool(), runs: runsOf(RunStore, RunEmployee), alert: true, listed: true},
		// 门店运行专用：跟进、交办、回访、趋势简报。
		{tool: scheduleFollowUpTool, runs: runsOf(RunStore), write: true, classifier: true, alert: true, listed: true},
		{tool: createRequestTool, runs: runsOf(RunStore), write: true, alert: true, listed: true},
		{tool: handOverTool, runs: runsOf(RunStore), write: true, ending: true, alert: true, listed: true},
		{tool: cancelRequestTool, runs: runsOf(RunStore), write: true, alert: true, listed: true},
		{tool: assignRevisitTool, runs: runsOf(RunStore), write: true, alert: true, listed: true},
		{tool: saveTrendBriefTool, runs: runsOf(RunStore), write: true, alert: true},
		// 员工运行专用：提醒本人。
		{tool: remindMeTool, runs: runsOf(RunEmployee), write: true, classifier: true, ending: true, alert: true, numberEcho: true, listed: true},
		// 汇总运行专用：发出汇总。
		{tool: sendDigestTool, runs: runsOf(RunDigest), write: true, ending: true, alert: true, listed: true},
		// 计划清单：门店/员工运行（汇总没有）；回显模型自己写的内容不算事实。
		{tool: planUpdateTool, runs: runsOf(RunStore, RunEmployee), alert: true, numberEcho: true, listed: true},
		// 收尾：三种运行都有 finish；汇总运行的只能 closed，说明和参数不同，单独一条。
		{tool: finishRunTool, runs: runsOf(RunStore, RunEmployee), ending: true, alert: true, numberEcho: true, listed: true},
		{tool: digestFinishTool, runs: runsOf(RunDigest), ending: true, alert: true, numberEcho: true, listed: true},
		// 循环自己执行的工具：read_tool_result/compact 只在门店/员工运行（LoopTools 仅在那里追加；汇总运行不带）。
		{tool: ai.LoopTools[0], runs: runsOf(RunStore, RunEmployee), alert: true, listed: false},
		{tool: ai.LoopTools[1], runs: runsOf(RunStore, RunEmployee), alert: true, listed: false},
		// delegate/load_skill/tool_search（及按需起草 tool_search 同名的 DeferredToolSearchTool）只在门店/员工运行。
		{tool: ai.DelegateTool, runs: runsOf(RunStore, RunEmployee), alert: true, listed: false},
		{tool: ai.LoadSkillTool, runs: runsOf(RunStore, RunEmployee), alert: true, listed: false},
		{tool: ai.ToolSearchTool, runs: runsOf(RunStore, RunEmployee), alert: true, listed: false},
		// 门店运行专用：升级到门店（零自由文字）。
		{tool: escalateToStoreTool, runs: runsOf(RunStore), alert: true, listed: false},
		// 注册表里的两个趋势名单起草工具，定义不在本包：带 TrendDraft 事件的门店运行由 trendTools 从注册表取出；它们的调用算写。
		{name: "add_trend_keywords", runs: runsOf(RunStore), write: true},
		{name: "add_trend_accounts", runs: runsOf(RunStore), write: true},
	}
}()

// builtinByName 按名字查属性。同名的条目（两种 finish）合并成一条：任一条为真就为真，可见运行取并集，工具定义取先声明的。
var builtinByName = func() map[string]builtinToolAttrs {
	out := make(map[string]builtinToolAttrs, len(builtinTools))
	for _, spec := range builtinTools {
		merged, exists := out[spec.toolName()]
		if !exists {
			// runs 要复制：合并时往里加运行，不能改到 builtinTools 里的那条。
			spec.runs = maps.Clone(spec.runs)
			out[spec.toolName()] = spec
			continue
		}
		maps.Copy(merged.runs, spec.runs)
		merged.write = merged.write || spec.write
		merged.classifier = merged.classifier || spec.classifier
		merged.ending = merged.ending || spec.ending
		merged.alert = merged.alert || spec.alert
		merged.numberEcho = merged.numberEcho || spec.numberEcho
		out[spec.toolName()] = merged
	}
	return out
}()

// builtinSpec 返回内置工具能力；不在表里（注册表工具、MCP 外部工具）返回 false。
func builtinSpec(name string) (builtinToolAttrs, bool) {
	spec, ok := builtinByName[name]
	return spec, ok
}

// visibleIn 报告内置工具是否声明为某种运行可见；趋势工具另外还要本批有对应事件，见 builtinToolVisible。
func (s builtinToolAttrs) visibleIn(k RunKind) bool { return s.runs[k] }

// builtinToolsFor 是某种运行发给模型的内置工具定义，顺序同 builtinTools。
func builtinToolsFor(k RunKind) []ops.Tool {
	var out []ops.Tool
	for _, spec := range builtinTools {
		if spec.listed && spec.visibleIn(k) {
			out = append(out, spec.tool)
		}
	}
	return out
}

// builtinToolVisible 报告 name 是不是这次运行可见的内置工具；execute 靠它拒绝别的运行的工具。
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

// endingToolsFor 是进软收尾后还留给模型的工具：由 builtinTools 的 ending 属性按运行种类得到。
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
