package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
	"github.com/wzhlinhai/salon/backend/internal/trends"
)

// 每种运行发给模型的内置工具，手抄的名单，不从 builtinTools 推出来：表里改了可见运行、顺序或漏标 listed，这里就对不上。
// 注册表是空的，所以 rc.tools() 里只有内置工具和固定放在末尾的四个。
func TestRunToolsSendTheseBuiltinToolsInOrder(t *testing.T) {
	memory := []string{"memory_list", "memory_read", "memory_write", "memory_delete", "search_knowledge"}
	store := slices.Concat(memory, []string{"schedule_follow_up", "create_request", "hand_over", "cancel_request", "assign_revisit", "plan_update", "finish"})
	tail := []string{"delegate", "load_skill", "read_tool_result", "compact"}
	for _, tc := range []struct {
		name string
		kind RunKind
		key  string
		want []string
	}{
		{"store", RunStore, "", slices.Concat(store, tail)},
		{"store with a trend brief event", RunStore, TrendBrief, slices.Concat(store, []string{"save_trend_brief"}, tail)},
		{"employee", RunEmployee, "", slices.Concat(memory, []string{"remind_me", "plan_update", "finish"}, tail)},
		{"digest", RunDigest, "", []string{"send_digest", "finish"}},
	} {
		rc := toolRun(tc.kind, ops.NewRegistry(nil, nil, time.Now), tc.key)
		if got := toolNames(rc.tools()); !slices.Equal(got, tc.want) {
			t.Errorf("%s run tools = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// 三种运行都有 finish，汇总运行用它自己的那一条：说明不同，status 只能是 closed，没有 waiting_for。
func TestRunToolsUseTheFinishOfTheirRun(t *testing.T) {
	for kind, want := range map[RunKind]struct {
		description string
		status      []string
		waitingFor  bool
	}{
		RunStore:    {"结束这次运行：closed 表示这件事办完了；waiting 表示在等别人。", []string{"closed", "waiting"}, true},
		RunEmployee: {"结束这次运行：closed 表示这件事办完了；waiting 表示在等别人。", []string{"closed", "waiting"}, true},
		RunDigest:   {"结束这次运行；汇总不发时也结束。", []string{"closed"}, false},
	} {
		tools := toolRun(kind, ops.NewRegistry(nil, nil, time.Now), "").tools()
		finish := tools[slices.IndexFunc(tools, func(tool ops.Tool) bool { return tool.Name == "finish" })]
		properties := finish.Parameters["properties"].(map[string]any)
		status := properties["status"].(map[string]any)["enum"].([]string)
		_, waitingFor := properties["waiting_for"]
		if finish.Description != want.description || !slices.Equal(status, want.status) || waitingFor != want.waitingFor {
			t.Errorf("%s finish = %q, status %v, waiting_for %v", kind, finish.Description, status, waitingFor)
		}
	}
}

// 可见 ⇔ 可执行：模型看到的内置工具都能执行，看不到的（别的运行的、本批没有对应趋势事件的）调了一律按「工具不存在或不可用」拒绝。
// 参数给空对象、事务一律失败，能执行的工具因此报别的错或成功，不会碰数据库。
func TestRunToolsVisibleIffExecutable(t *testing.T) {
	_, api := humatest.New(t)
	registry := ops.NewRegistry(nil, api, time.Now)
	trends.Register(registry, nil)
	// 这几个在声明可见的运行里也不由 rc.execute 执行：前五个归循环，escalate_to_store 声明了门店可见但不在清单里。
	outsideExecute := []string{"read_tool_result", "compact", "delegate", "load_skill", "tool_search", "escalate_to_store"}
	for _, kind := range []RunKind{RunStore, RunEmployee, RunDigest} {
		for _, key := range []string{"", TrendBrief, TrendDraft} {
			rc := toolRun(kind, registry, key)
			sent := toolNames(rc.tools())
			for _, name := range builtinNames(func(builtinToolAttrs) bool { return true }) {
				if spec, _ := builtinSpec(name); spec.visibleIn(kind) && slices.Contains(outsideExecute, name) {
					continue
				}
				if kind == RunEmployee && strings.HasPrefix(name, "add_trend_") {
					// 员工运行里这两个是注册表给的普通起草工具，清单里有没有不由能力表定。
					continue
				}
				visible := slices.Contains(sent, name)
				_, err := rc.execute(t.Context(), name, `{}`)
				refused := err != nil && strings.Contains(err.Error(), "工具不存在或不可用")
				if refused == visible {
					t.Errorf("%s run, event %q, %s: sent to the model = %v, execute error = %v", kind, key, name, visible, err)
				}
			}
		}
	}
}

// 能力表属性的基准，手抄的名单：写、分类器、收尾、数字回显、告警，以及不在固定清单里的工具声明给哪些运行。
func TestRunToolTableMatchesBaseline(t *testing.T) {
	// isWriteTool 返回 true 的名字（门店/员工/汇总写工具）。
	baselineWrite := []string{"schedule_follow_up", "create_request", "hand_over", "cancel_request", "remind_me", "send_digest", "assign_revisit", "save_trend_brief", "add_trend_keywords", "add_trend_accounts"}
	baselineClassifier := []string{"remind_me", "schedule_follow_up"}
	baselineEnding := map[RunKind][]string{
		RunStore:    {"finish", "hand_over"},
		RunDigest:   {"finish", "send_digest"},
		RunEmployee: {"finish", "remind_me"},
	}
	baselineEcho := []string{"remind_me", "finish", "plan_update"}

	// 不在固定清单里的内置工具（循环、MCP、事件工具）声明给哪些运行。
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
	// 告警名单精确相等：不能漏，也不能多出误标 alert 的工具。
	baselineAlert := []string{
		"read_tool_result", "compact", "memory_list", "memory_read", "memory_write", "memory_delete", "search_knowledge",
		"schedule_follow_up", "create_request", "hand_over", "cancel_request", "assign_revisit", "save_trend_brief",
		"remind_me", "send_digest", "finish", "plan_update", "delegate", "load_skill", "tool_search", "escalate_to_store",
	}
	sort.Strings(baselineAlert)
	gotAlert := builtinNames(func(spec builtinToolAttrs) bool { return spec.alert })
	if !slices.Equal(gotAlert, baselineAlert) {
		t.Errorf("alert catalogue = %v, want exactly %v", gotAlert, baselineAlert)
	}
	for _, name := range builtinNames(func(builtinToolAttrs) bool { return true }) {
		spec, _ := builtinSpec(name)
		want := slices.Contains(baselineWrite, name)
		if spec.write != want || isWriteTool(name) != want {
			t.Errorf("tool %s: write attr=%v isWriteTool=%v want=%v", name, spec.write, isWriteTool(name), want)
		}
	}
	for _, name := range builtinNames(func(builtinToolAttrs) bool { return true }) {
		spec, _ := builtinSpec(name)
		want := slices.Contains(baselineClassifier, name)
		if spec.classifier != want || isClassifierTool(name) != want {
			t.Errorf("tool %s: classifier=%v isClassifierTool=%v want=%v", name, spec.classifier, isClassifierTool(name), want)
		}
	}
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
	for _, name := range builtinNames(func(builtinToolAttrs) bool { return true }) {
		spec, _ := builtinSpec(name)
		want := slices.Contains(baselineEcho, name)
		if spec.numberEcho != want || numberEchoTool(name) != want {
			t.Errorf("tool %s: numberEcho=%v want=%v", name, spec.numberEcho, want)
		}
	}
}

// storeobs 的评测用例校验（LoadClassifierSuite）自带的分类器工具名集合必须与 #711 工具能力表 classifier 属性一致（防两处漂移）。
func TestEvalClassifierToolsMatchToolTable(t *testing.T) {
	want := builtinNames(func(spec builtinToolAttrs) bool { return spec.classifier })
	got := storeobs.EvalClassifierToolNames()
	if len(got) != len(want) {
		t.Fatalf("storeobs eval classifier tools = %v, want %v", got, want)
	}
	for _, name := range want {
		if !got[name] {
			t.Errorf("storeobs eval cases missing classifier tool %s", name)
		}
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

// toolRun 造一次只用来取工具清单和执行内置工具的运行：事务一律失败，key 非空时本批有一条带这个 periodic_key 的事件。
func toolRun(kind RunKind, registry *ops.Registry, key string) *runContext {
	rc := &runContext{
		runner: &Runner{Registry: registry}, kind: kind, caller: storeCaller(uuid.New(), uuid.New()), digest: &DigestContent{},
		in: RunInput{Tx: func(context.Context, func(*dbgen.Queries) error) error { return errors.New("no database in this test") }},
	}
	if key != "" {
		rc.events = []dbgen.AiInboxEvent{trendEventForTest(key)}
	}
	return rc
}

func toolNames(tools []ops.Tool) []string {
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	return names
}

// builtinNames 是能力表里符合条件的工具名，排好序、去掉重名。
func builtinNames(match func(builtinToolAttrs) bool) []string {
	var names []string
	for _, spec := range builtinTools {
		if match(spec) {
			names = append(names, spec.toolName())
		}
	}
	slices.Sort(names)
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
