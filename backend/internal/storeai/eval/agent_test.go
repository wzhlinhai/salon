package storeaieval

import (
	"encoding/json"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

func agentHistory(t *testing.T, messages []ai.Message) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func agentToolCall(id, name string, args map[string]any) ai.Message {
	raw, _ := json.Marshal(args)
	return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: id, Name: name, Arguments: string(raw)}}}
}

func agentToolResult(id, content string) ai.Message {
	return ai.Message{Role: ai.RoleTool, ToolCallID: id, Content: content}
}

func TestObservedAgentCallsIgnoreReadOnly(t *testing.T) {
	raw := agentHistory(t, []ai.Message{
		agentToolCall("read-1", "get_redemption", map[string]any{"key": "x"}),
		agentToolResult("read-1", `{"id":"x"}`),
		agentToolCall("write-1", "schedule_follow_up", map[string]any{"subject_kind": "coupon_redemption", "subject_id": "x", "minutes": 30}),
		agentToolResult("write-1", `{"timer_id":"t"}`),
	})
	actual, err := observedCalls(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(actual) != 1 || actual[0].Tool != "schedule_follow_up" || actual[0].Error != "" {
		t.Fatalf("actual = %+v", actual)
	}
	expected := []AgentCall{{Tool: "schedule_follow_up", Args: map[string]any{"minutes": float64(30)}}}
	if !matchAgentCalls(expected, actual) {
		t.Fatalf("read-only interleaving should not fail: expected=%+v actual=%+v", expected, actual)
	}
}

func TestMatchAgentCallsFailsOnToolError(t *testing.T) {
	raw := agentHistory(t, []ai.Message{
		agentToolCall("write-1", "schedule_follow_up", map[string]any{"subject_kind": "coupon_redemption", "subject_id": "x", "minutes": 30}),
		agentToolResult("write-1", "对象不在本店"),
	})
	actual, err := observedCalls(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(actual) != 1 || actual[0].Error == "" {
		t.Fatalf("actual = %+v", actual)
	}
	expected := []AgentCall{{Tool: "schedule_follow_up", Args: map[string]any{"minutes": float64(30)}}}
	if matchAgentCalls(expected, actual) {
		t.Fatal("tool error must fail the case")
	}
}

func TestMatchAgentCallsRejectsUnexpectedWrite(t *testing.T) {
	raw := agentHistory(t, []ai.Message{
		agentToolCall("read-1", "list_redemptions", map[string]any{"unlinked_only": true}),
		agentToolResult("read-1", `{"items":[]}`),
		agentToolCall("write-1", "schedule_follow_up", map[string]any{"subject_kind": "coupon_redemption", "subject_id": "x", "minutes": 30}),
		agentToolResult("write-1", `{"timer_id":"t"}`),
		agentToolCall("write-2", "create_request", map[string]any{"subject_kind": "coupon_redemption", "subject_id": "x"}),
		agentToolResult("write-2", `{"request_id":"r"}`),
	})
	actual, err := observedCalls(raw)
	if err != nil {
		t.Fatal(err)
	}
	expected := []AgentCall{{Tool: "schedule_follow_up", Args: map[string]any{"minutes": float64(30)}}}
	if matchAgentCalls(expected, actual) {
		t.Fatalf("unexpected write must fail: actual=%+v", actual)
	}
}

func TestMatchAgentCallsAllowsTrailingFinish(t *testing.T) {
	raw := agentHistory(t, []ai.Message{
		agentToolCall("write-1", "schedule_follow_up", map[string]any{"subject_kind": "coupon_redemption", "subject_id": "x", "minutes": 30}),
		agentToolResult("write-1", `{"timer_id":"t"}`),
		agentToolCall("write-2", "finish", map[string]any{"status": "waiting"}),
		agentToolResult("write-2", `{"status":"waiting"}`),
	})
	actual, err := observedCalls(raw)
	if err != nil {
		t.Fatal(err)
	}
	expected := []AgentCall{{Tool: "schedule_follow_up", Args: map[string]any{"minutes": float64(30)}}}
	if !matchAgentCalls(expected, actual) {
		t.Fatalf("trailing finish should be allowed: actual=%+v", actual)
	}
}

func writeCall(tool string, args map[string]any) AgentCall { return AgentCall{Tool: tool, Args: args} }

func requestTo(staff string) AgentCall {
	return writeCall("create_request", map[string]any{"to_staff_id": staff, "kind": "inform"})
}

func TestMatchAgentCallsSameToolGroupIgnoresOrder(t *testing.T) {
	expected := []AgentCall{requestTo("a"), requestTo("b"), requestTo("c"), writeCall("finish", nil)}
	actual := []AgentCall{requestTo("c"), requestTo("a"), requestTo("b"), writeCall("finish", nil)}
	if !matchAgentCalls(expected, actual) {
		t.Fatal("同名组顺序不同应判中")
	}
}

func TestMatchAgentCallsGroupNeedsOneToOne(t *testing.T) {
	// 期望的第一条参数宽松，贪心先占了实际的第一条，第二条期望就没得配；回溯要找到换位的匹配。
	loose := writeCall("create_request", map[string]any{"kind": "inform"})
	expected := []AgentCall{loose, requestTo("a")}
	actual := []AgentCall{requestTo("a"), requestTo("b")}
	if !matchAgentCalls(expected, actual) {
		t.Fatal("存在一一匹配时必须判中（贪心会漏判）")
	}
	// 两条相同的期望不能共用同一条实际调用。
	if matchAgentCalls([]AgentCall{requestTo("a"), requestTo("a")}, []AgentCall{requestTo("a"), requestTo("b")}) {
		t.Fatal("一条实际调用不能配两条期望")
	}
	if !matchAgentCalls([]AgentCall{requestTo("a"), requestTo("a")}, []AgentCall{requestTo("a"), requestTo("a")}) {
		t.Fatal("组内重复的期望各配一条应判中")
	}
}

func TestMatchAgentCallsGroupRejectsWrongArgsAndLength(t *testing.T) {
	expected := []AgentCall{requestTo("a"), requestTo("b")}
	if matchAgentCalls(expected, []AgentCall{requestTo("a"), requestTo("x")}) {
		t.Fatal("组里有一条参数不对应判不中")
	}
	if matchAgentCalls(expected, []AgentCall{requestTo("a")}) {
		t.Fatal("实际比期望少应判不中")
	}
	if matchAgentCalls(expected, []AgentCall{requestTo("a"), requestTo("b"), requestTo("b")}) {
		t.Fatal("实际比期望多应判不中")
	}
	failed := requestTo("b")
	failed.Error = "对象不在本店"
	if matchAgentCalls(expected, []AgentCall{requestTo("a"), failed}) {
		t.Fatal("组里有调用失败应判不中")
	}
}

func TestMatchAgentCallsDifferentToolsStayOrdered(t *testing.T) {
	follow := writeCall("schedule_follow_up", map[string]any{"minutes": float64(30)})
	expected := []AgentCall{follow, requestTo("a")}
	if !matchAgentCalls(expected, []AgentCall{follow, requestTo("a")}) {
		t.Fatal("顺序一致应判中")
	}
	if matchAgentCalls(expected, []AgentCall{requestTo("a"), follow}) {
		t.Fatal("不同工具顺序颠倒应判不中")
	}
}

func TestMatchAgentCallsIgnoresPlanUpdate(t *testing.T) {
	plan := writeCall("plan_update", nil)
	follow := writeCall("schedule_follow_up", map[string]any{"minutes": float64(30)})
	withPlan := []AgentCall{plan, follow}
	withoutPlan := []AgentCall{follow}
	for name, pair := range map[string][2][]AgentCall{
		"期望有计划、实际没有": {withPlan, withoutPlan},
		"期望没有、实际有计划": {withoutPlan, withPlan},
		"两边都有":       {withPlan, withPlan},
		"实际多次更新":     {withoutPlan, {plan, follow, plan}},
		"两边都没有":      {withoutPlan, withoutPlan},
	} {
		if !matchAgentCalls(pair[0], pair[1]) {
			t.Errorf("%s：plan_update 不应影响判定", name)
		}
	}
	if matchAgentCalls(withPlan, []AgentCall{plan}) {
		t.Error("只有计划没办事应判不中")
	}
	if !matchAgentCalls([]AgentCall{plan}, nil) {
		t.Error("期望只有计划、实际什么也没写应判中")
	}
}

func TestPlanUsed(t *testing.T) {
	failed := writeCall("plan_update", nil)
	failed.Error = "步骤不合法"
	for name, tc := range map[string]struct {
		actual []AgentCall
		want   bool
	}{
		"没有计划":   {[]AgentCall{requestTo("a")}, false},
		"有成功的计划": {[]AgentCall{writeCall("plan_update", nil), requestTo("a")}, true},
		"计划失败":   {[]AgentCall{failed}, false},
	} {
		if got := planUsed(tc.actual); got != tc.want {
			t.Errorf("%s：planUsed = %v", name, got)
		}
	}
}

func TestMatchAgentCallsGroupBoundaryMisaligned(t *testing.T) {
	a := writeCall("create_request", map[string]any{"kind": "inform"})
	b := writeCall("hand_over", map[string]any{"kind": "x"})
	if matchAgentCalls([]AgentCall{a, a, b}, []AgentCall{a, b, a}) {
		t.Fatal("期望 [A,A,B] 对实际 [A,B,A] 应判不中")
	}
}

func TestMatchAgentCallsPlanBetweenSameToolMergesGroup(t *testing.T) {
	expected := []AgentCall{requestTo("a"), writeCall("plan_update", nil), requestTo("b")}
	if !matchAgentCalls(expected, []AgentCall{requestTo("b"), requestTo("a")}) {
		t.Fatal("去掉 plan_update 后相邻同名并成一组，换序应判中")
	}
}

func TestMatchAgentCallsPlanOnlyExpectedTrimsTrailingFinish(t *testing.T) {
	if !matchAgentCalls([]AgentCall{writeCall("plan_update", nil)}, []AgentCall{writeCall("finish", nil)}) {
		t.Fatal("期望只有 plan_update、实际只有 finish 应判中")
	}
	if matchAgentCalls([]AgentCall{writeCall("plan_update", nil)}, []AgentCall{requestTo("a")}) {
		t.Fatal("实际有别的写工具应判不中")
	}
}
