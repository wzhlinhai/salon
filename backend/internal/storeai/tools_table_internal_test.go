package storeai

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

// #711 表驱动核对：运行种类 × 内置工具，断言「可见 ⇔ 可执行」以及属性与改前一致。
// baseline 是从改前（94e91f8）代码抄出的固定清单：storeRunTools/employeeRunTools/digestRunTools、isWriteTool、
// classifierTools、endingTools、numberEchoTools、alertToolCatalogue。改后的 builtinTools 必须逐项一致。
func TestRunToolTableMatchesBaseline(t *testing.T) {
	// 每种运行固定工具表里的内置工具（不含注册表读/起草工具、MCP/循环自加工具）：改前 rc.tools() 固定拼接的内置清单。
	baselineVisible := map[RunKind][]string{
		RunStore:    {"memory_list", "memory_read", "memory_write", "memory_delete", "search_knowledge", "schedule_follow_up", "create_request", "hand_over", "cancel_request", "assign_revisit", "plan_update", "finish"},
		RunEmployee: {"memory_list", "memory_read", "memory_write", "memory_delete", "search_knowledge", "remind_me", "plan_update", "finish"},
		RunDigest:   {"send_digest", "finish"},
	}
	// 改前 isWriteTool 返回 true 的名字（门店/员工/汇总写工具）。
	baselineWrite := []string{"schedule_follow_up", "create_request", "hand_over", "cancel_request", "remind_me", "send_digest", "assign_revisit", "save_trend_brief", "add_trend_keywords", "add_trend_accounts"}
	// 改前 classifierTools。
	baselineClassifier := []string{"remind_me", "schedule_follow_up"}
	// 改前 endingTools 按运行。
	baselineEnding := map[RunKind][]string{
		RunStore:    {"finish", "hand_over"},
		RunDigest:   {"finish", "send_digest"},
		RunEmployee: {"finish", "remind_me"},
	}
	// 改前 numberEchoTools。
	baselineEcho := []string{"remind_me", "finish", "plan_update"}

	// 1) 固定工具表：改后按表组出的清单与改前逐项相同（顺序也相同）。
	for _, k := range []RunKind{RunStore, RunEmployee} {
		got := builtinToolListFor(k)
		if !slices.Equal(got, baselineVisible[k]) {
			t.Errorf("%s: builtin table list = %v, want %v", k, got, baselineVisible[k])
		}
		var names []string
		for _, tool := range builtinToolsFor(k) {
			names = append(names, tool.Name)
		}
		if !slices.Equal(names, baselineVisible[k]) {
			t.Errorf("%s: builtinToolsFor = %v, want %v", k, names, baselineVisible[k])
		}
	}
	if got := builtinToolListFor(RunDigest); !slices.Equal(got, baselineVisible[RunDigest]) {
		t.Errorf("digest list = %v", got)
	}
	var digestNames []string
	for _, tool := range digestRunTools {
		digestNames = append(digestNames, tool.Name)
	}
	if !slices.Equal(digestNames, baselineVisible[RunDigest]) {
		t.Errorf("digestRunTools = %v", digestNames)
	}

	// 2) 可见 ⇔ 可执行：每个运行 × 每个内置工具（含趋势事件工具与循环工具）。
	//    execute 的放行表是 rc.builtinToolVisible(name)，对表里的工具按运行种类 + 趋势事件条件；可见性等价于工具会出现在该运行的工具表（固定或条件）。
	for _, k := range []RunKind{RunStore, RunEmployee, RunDigest} {
		for _, name := range builtinToolNamesSorted() {
			spec, _ := builtinSpec(name)
			visible := spec.runs[k]
			// 趋势工具：可见还需事件条件；用 rc.events 造对应事件分别核对。
			if name == "save_trend_brief" || name == "add_trend_keywords" || name == "add_trend_accounts" {
				// rc.tools 里这些按事件另给；表里只声明运行种类，单独见下。
				rcStore := &runContext{kind: RunStore}
				if got := rcStore.builtinToolVisible(name); got {
					t.Errorf("%s: visible without trend event", name)
				}
				continue
			}
			rc := &runContext{kind: k}
			executable := rc.builtinToolVisible(name)
			if executable != visible {
				t.Errorf("run %s tool %s: visible=%v executable=%v", k, name, visible, executable)
			}
		}
	}

	// 2b) 非固定表内置工具（循环/MCP/事件工具）的运行可见性基线：旧代码里它们由 rc.tools 按运行固定拼接或按事件筛选，
	// 这里断言能力表 runs 与改前一致；任一工具 runs 被翻转会失败（不靠同源恒等）。
	baselineUnlistedRuns := map[string]map[RunKind]bool{
		"save_trend_brief":   {RunStore: true},
		"add_trend_keywords": {RunStore: true},
		"add_trend_accounts": {RunStore: true},
		"read_tool_result":   {RunStore: true, RunEmployee: true},
		"compact":            {RunStore: true, RunEmployee: true},
		"delegate":           {RunStore: true, RunEmployee: true},
		"load_skill":         {RunStore: true, RunEmployee: true},
		"tool_search":        {RunStore: true, RunEmployee: true},
		"escalate_to_store":  {RunStore: true},
	}
	for name, wantRuns := range baselineUnlistedRuns {
		spec, ok := builtinSpec(name)
		if !ok {
			t.Errorf("missing builtin spec %s", name)
			continue
		}
		for _, k := range []RunKind{RunStore, RunEmployee, RunDigest} {
			if spec.runs[k] != wantRuns[k] {
				t.Errorf("tool %s run %s: runs=%v want=%v", name, k, spec.runs[k], wantRuns[k])
			}
		}
	}
	// 2c) 告警名单精确等于改前内置+循环工具的并集（不能漏，也不能多出误标 alert 的工具）。
	baselineAlert := []string{
		"read_tool_result", "compact", "memory_list", "memory_read", "memory_write", "memory_delete", "search_knowledge",
		"schedule_follow_up", "create_request", "hand_over", "cancel_request", "assign_revisit", "save_trend_brief",
		"remind_me", "send_digest", "finish", "plan_update", "delegate", "load_skill", "tool_search", "escalate_to_store",
	}
	sort.Strings(baselineAlert)
	gotAlert := alertBuiltinToolNames()
	sort.Strings(gotAlert)
	if !slices.Equal(gotAlert, baselineAlert) {
		t.Errorf("alert catalogue = %v, want exactly %v", gotAlert, baselineAlert)
	}
	// 3) 写判定：每个工具属性 write 与改前 isWriteTool 完全一致。
	for _, name := range builtinToolNamesSorted() {
		spec, _ := builtinSpec(name)
		want := slices.Contains(baselineWrite, name)
		if spec.write != want || isWriteTool(name) != want {
			t.Errorf("tool %s: write attr=%v isWriteTool=%v want=%v", name, spec.write, isWriteTool(name), want)
		}
	}
	// 3b) 实际 execute 入口：运行种类不可见的内置工具直接按「工具不存在或不可用」拒绝（同一能力表）；可见的 finish 可执行。
	for _, k := range []RunKind{RunStore, RunEmployee, RunDigest} {
		rc := &runContext{kind: k}
		for _, name := range builtinToolNamesSorted() {
			spec, _ := builtinSpec(name)
			if spec.runs[k] {
				continue
			}
			_, err := rc.execute(t.Context(), name, `{}`)
			if err == nil || !strings.Contains(err.Error(), "工具不存在或不可用") {
				t.Errorf("run %s: execute(%s) = %v, want 工具不存在或不可用 (not visible)", k, name, err)
			}
		}
		// finish 三种运行都可见且可执行（汇总/员工/门店共有的收尾）。
		if raw, err := rc.execute(t.Context(), "finish", `{"status":"closed"}`); err != nil || raw == nil {
			t.Errorf("run %s: execute(finish) = %s, %v", k, raw, err)
		}
	}
	// 4) 分类器属性与改前一致。
	for _, name := range builtinToolNamesSorted() {
		spec, _ := builtinSpec(name)
		want := slices.Contains(baselineClassifier, name)
		if spec.classifier != want || isClassifierTool(name) != want {
			t.Errorf("tool %s: classifier=%v isClassifierTool=%v want=%v", name, spec.classifier, isClassifierTool(name), want)
		}
	}
	// 5) 收尾工具按运行与改前一致。
	for k, want := range baselineEnding {
		rc := &runContext{kind: k}
		got := rc.endingTools()
		sorted := mapKeys(got)
		if !slices.Equal(sorted, sortedCopy(want)) {
			t.Errorf("run %s ending = %v, want %v", k, sorted, want)
		}
		for name := range got {
			if !rc.endingTool(name) || !rc.builtinToolVisible(name) {
				t.Errorf("run %s ending %s must be visible and executable", k, name)
			}
		}
	}
	// 6) 数字回显属性与改前一致。
	for _, name := range builtinToolNamesSorted() {
		spec, _ := builtinSpec(name)
		want := slices.Contains(baselineEcho, name)
		if spec.numberEcho != want || numberEchoTool(name) != want {
			t.Errorf("tool %s: numberEcho=%v want=%v", name, spec.numberEcho, want)
		}
	}
	// 7) 告警名单：能力表 alert 的并集覆盖改前内置工具并集（memoryTools/storeRun/employee/digest/search/plan/saveTrend/escalate/Loop/LoadSkill/Delegate/ToolSearch + 趋势注册表工具经 Registry）。
	var alert []string
	for _, spec := range builtinTools {
		if spec.alert {
			alert = append(alert, spec.toolName())
		}
	}
	slices.Sort(alert)
	alert = slices.Compact(alert)
	for _, tool := range append(append(append(append([]ops.Tool{}, aimemory.Tools()...), storeRunTools...), employeeRunTools...), digestRunTools...) {
		if !slices.Contains(alert, tool.Name) {
			t.Errorf("alert catalogue misses builtin %s", tool.Name)
		}
	}
	for _, tool := range []ops.Tool{aimemory.SearchKnowledgeTool(), planUpdateTool, saveTrendBriefTool, escalateToStoreTool, ai.LoopTools[0], ai.LoopTools[1], ai.LoadSkillTool, ai.DelegateTool, ai.ToolSearchTool} {
		if !slices.Contains(alert, tool.Name) {
			t.Errorf("alert catalogue misses %s", tool.Name)
		}
	}
}

// 汇总运行的两个工具是它自己的定义（send_digest/finish 描述与员工不同）；finish 在表里只声明一次但两处同定义名。
// storeobs 的评测用例校验（LoadClassifierSuite）自带的分类器工具名集合必须与 #711 工具能力表 classifier 属性一致（防两处漂移）。
func TestEvalClassifierToolsMatchToolTable(t *testing.T) {
	want := builtinClassifierToolNames()
	got := storeobs.EvalClassifierToolNames()
	if len(got) != len(want) {
		t.Fatalf("storeobs eval classifier tools = %v, want %v", got, want)
	}
	for name := range want {
		if !got[name] {
			t.Errorf("storeobs eval cases missing classifier tool %s", name)
		}
	}
}

func TestDigestToolListUnchanged(t *testing.T) {
	if len(digestRunTools) != 2 || digestRunTools[0].Name != "send_digest" || digestRunTools[1].Name != "finish" || digestRunTools[0].Description == finishRunTool.Description {
		t.Fatalf("digest tools = %+v", digestRunTools)
	}
}

// 趋势工具只在对应事件的门店运行可见/可执行：save_trend_brief 需 TrendBrief 事件；名单起草走注册表工具，由 trendTools 按事件筛选。
func TestTrendToolVisibilityFollowsEvents(t *testing.T) {
	// rc.builtinToolVisible 对 save_trend_brief 看 hasTrendEvent。
	rc := &runContext{kind: RunStore}
	if rc.builtinToolVisible("save_trend_brief") {
		t.Fatal("save_trend_brief visible without TrendBrief event")
	}
	rc.events = []dbgen.AiInboxEvent{trendEventForTest(TrendBrief)}
	if !rc.builtinToolVisible("save_trend_brief") {
		t.Fatal("save_trend_brief not visible with TrendBrief event")
	}
	rc2 := &runContext{kind: RunEmployee, events: []dbgen.AiInboxEvent{trendEventForTest(TrendBrief)}}
	if rc2.builtinToolVisible("save_trend_brief") {
		t.Fatal("employee run must never see save_trend_brief")
	}
	for _, name := range []string{"add_trend_keywords", "add_trend_accounts"} {
		rcDraft := &runContext{kind: RunStore}
		if rcDraft.builtinToolVisible(name) {
			t.Fatalf("%s visible without TrendDraft event", name)
		}
		rcDraft.events = []dbgen.AiInboxEvent{trendEventForTest(TrendDraft)}
		if !rcDraft.builtinToolVisible(name) {
			t.Fatalf("%s not visible with TrendDraft event", name)
		}
	}
}

func builtinToolNamesSorted() []string {
	var names []string
	for _, spec := range builtinTools {
		if spec.toolName() != "" {
			names = append(names, spec.toolName())
		}
	}
	sort.Strings(names)
	return slices.Compact(names)
}
func mapKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// trendEventForTest 造一条带指定 periodic_key 的周期事件，只用于工具可见性判定（不落库）。
func trendEventForTest(key string) dbgen.AiInboxEvent {
	payload, _ := json.Marshal(map[string]any{"periodic_key": key})
	return dbgen.AiInboxEvent{Kind: "periodic_due", Payload: payload}
}
