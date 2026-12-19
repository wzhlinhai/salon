package storeai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func planArgs(items ...planItem) string {
	raw, _ := json.Marshal(map[string]any{"items": items})
	return string(raw)
}

func steps(n int) []planItem {
	out := make([]planItem, n)
	for i := range out {
		out[i] = planItem{Step: fmt.Sprintf("第%d步", i+1), Status: planPending}
	}
	return out
}

func TestPlanUpdateValidation(t *testing.T) {
	twoInProgress := []planItem{{"查券", planInProgress}, {"交办", planInProgress}}
	cases := []struct {
		name string
		args string
		want string
	}{
		{"没有项", planArgs(), "计划清单要 1 到 12 项"},
		{"13 项", planArgs(steps(13)...), "计划清单要 1 到 12 项"},
		{"步骤为空", planArgs(planItem{"  ", planPending}), "每一步要 1 到 60 字"},
		{"步骤 61 字", planArgs(planItem{strings.Repeat("字", 61), planPending}), "每一步要 1 到 60 字"},
		{"状态不认识", planArgs(planItem{"查券", "doing"}), "status 只能是 pending、in_progress 或 done"},
		{"两个 in_progress", planArgs(twoInProgress...), "同时最多一步 in_progress"},
	}
	for _, tc := range cases {
		if _, err := planUpdate(tc.args); err == nil || err.Error() != tc.want {
			t.Fatalf("%s: err = %v, want %s", tc.name, err, tc.want)
		}
	}
}

func TestPlanUpdateAcceptsTheLimitsAndReturnsTheList(t *testing.T) {
	long := planItem{"  " + strings.Repeat("字", 60) + "  ", planDone}
	raw, err := planUpdate(planArgs(append(steps(11), long)...))
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Items []planItem }
	if err := json.Unmarshal(raw, &got); err != nil || len(got.Items) != 12 || got.Items[11].Step != strings.Repeat("字", 60) {
		t.Fatalf("result = %s, err = %v", raw, err)
	}
	if raw, err := planUpdate(planArgs(planItem{"查券", planInProgress}, planItem{"交办", planPending}, planItem{"提醒", planDone})); err != nil {
		t.Fatalf("one in_progress rejected: %s %v", raw, err)
	}
}

func TestPlanUpdateOnlyInStoreAndEmployeeRuns(t *testing.T) {
	registry := &ops.Registry{}
	args := planArgs(planItem{"查券", planPending})
	for name, rc := range map[string]*runContext{
		"门店运行": {runner: &Runner{Registry: registry}, kind: RunStore},
		"员工运行": {runner: &Runner{Registry: registry}, kind: RunEmployee},
	} {
		if _, err := rc.execute(context.Background(), planUpdateName, args); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	digest := &runContext{runner: &Runner{Registry: registry}, kind: RunDigest, digest: &DigestContent{Key: DigestDaily, Tier: "daily"}}
	if _, err := digest.execute(context.Background(), planUpdateName, args); err == nil || err.Error() != "工具不存在或不可用：plan_update" {
		t.Fatalf("digest run err = %v", err)
	}
}

func planCall(id string, items ...planItem) ai.Message {
	return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: id, Name: planUpdateName, Arguments: planArgs(items...)}}}
}

func toolResult(id, content string) ai.Message {
	return ai.Message{Role: ai.RoleTool, ToolCallID: id, Content: content}
}

// planOK 是一次成功的 plan_update：调用和它的结果。
func planOK(id string, items ...planItem) []ai.Message {
	raw, _ := planUpdate(planArgs(items...))
	return []ai.Message{planCall(id, items...), toolResult(id, string(raw))}
}

func otherRound(id string) []ai.Message {
	return []ai.Message{
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: id, Name: "get_redemption", Arguments: `{"key":"` + id + `"}`}}},
		toolResult(id, "{}"),
	}
}

func join(parts ...[]ai.Message) []ai.Message {
	var out []ai.Message
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

func TestPlanFromHistoryTakesTheLastSuccessfulCall(t *testing.T) {
	first := planItem{"查券", planInProgress}
	second := []planItem{{"查券", planDone}, {"交办", planInProgress}}
	failed := []planItem{{"乱写", planInProgress}, {"乱写二", planInProgress}}
	if got := planFromHistory(nil); got != nil {
		t.Fatalf("no history: %+v", got)
	}
	history := join(planOK("p1", first), otherRound("a"), planOK("p2", second...))
	if got := planFromHistory(history); len(got) != 2 || got[1] != second[1] {
		t.Fatalf("last success = %+v", got)
	}
	// 最后一次调用被拒（两个 in_progress）：以前一次成功的为准。
	_, rejected := planUpdate(planArgs(failed...))
	history = append(history, planCall("p3", failed...), toolResult("p3", rejected.Error()))
	if got := planFromHistory(history); len(got) != 2 || got[1] != second[1] {
		t.Fatalf("after a rejected call = %+v", got)
	}
	// 中断在调用上、没有结果的那次也不算。
	history = append(history, planCall("p4", planItem{"丢了", planPending}))
	if got := planFromHistory(history); got[0].Step != "查券" || len(got) != 2 {
		t.Fatalf("after an unanswered call = %+v", got)
	}
}

func TestPlanReminderAfterThreeRoundsWithoutUpdate(t *testing.T) {
	rc := &runContext{}
	open := planItem{"查券", planInProgress}
	reminders := func(history []ai.Message) int {
		extra, err := rc.beforeModel(context.Background(), history)
		if err != nil {
			t.Fatal(err)
		}
		if len(extra) > 0 && (extra[0].Role != ai.RoleUser || extra[0].Content != planReminderText) {
			t.Fatalf("reminder = %+v", extra)
		}
		return len(extra)
	}
	history := planOK("p1", open)
	for i, want := range []int{0, 0, 1} {
		history = append(history, otherRound(fmt.Sprintf("r%d", i))...)
		if got := reminders(history); got != want {
			t.Fatalf("after %d rounds: reminders = %d, want %d", i+1, got, want)
		}
	}
	// 提醒发出后计数清零：再过两轮不提醒，第三轮再提醒。
	history = append(history, ai.Message{Role: ai.RoleUser, Content: planReminderText})
	for i, want := range []int{0, 0, 1} {
		history = append(history, otherRound(fmt.Sprintf("s%d", i))...)
		if got := reminders(history); got != want {
			t.Fatalf("after the reminder, %d rounds: reminders = %d, want %d", i+1, got, want)
		}
	}
	// 更新清单也让计数清零，哪怕这次更新被拒（模型确实在更新）。
	history = join(planOK("p1", open), otherRound("a"), otherRound("b"), planOK("p2", open), otherRound("c"), otherRound("d"))
	if got := reminders(history); got != 0 {
		t.Fatalf("update reset the count: reminders = %d", got)
	}
	_, rejected := planUpdate(planArgs(planItem{"x", planInProgress}, planItem{"y", planInProgress}))
	history = join(planOK("p1", open), otherRound("a"), otherRound("b"),
		[]ai.Message{planCall("p2", planItem{"x", planInProgress}, planItem{"y", planInProgress}), toolResult("p2", rejected.Error())}, otherRound("c"))
	if got := reminders(history); got != 0 {
		t.Fatalf("a rejected update still counts as updating: reminders = %d", got)
	}
}

func TestPlanReminderCountsOnlyThisRunsRounds(t *testing.T) {
	open := planItem{"查券", planInProgress}
	// 上次运行留下了清单和 4 轮没更新的调用；本次运行（runStart 之后）才数。
	previous := join(planOK("p1", open), otherRound("a"), otherRound("b"), otherRound("c"), otherRound("d"))
	rc := &runContext{runStart: len(previous)}
	history := append(previous, ai.Message{Role: ai.RoleUser, Content: "新事件"})
	reminders := func() int {
		extra, err := rc.beforeModel(context.Background(), history)
		if err != nil {
			t.Fatal(err)
		}
		return len(extra)
	}
	if got := reminders(); got != 0 {
		t.Fatalf("a new run starts counting from 0: reminders = %d", got)
	}
	for i, want := range []int{0, 0, 1} {
		history = append(history, otherRound(fmt.Sprintf("n%d", i))...)
		if got := reminders(); got != want {
			t.Fatalf("after %d rounds of this run: reminders = %d, want %d", i+1, got, want)
		}
	}
}

func TestPlanReminderNeedsAnUnfinishedPlan(t *testing.T) {
	rc := &runContext{}
	rounds := join(otherRound("a"), otherRound("b"), otherRound("c"), otherRound("d"))
	for name, history := range map[string][]ai.Message{
		"没有清单":    rounds,
		"全部 done": join(planOK("p1", planItem{"查券", planDone}, planItem{"交办", planDone}), rounds),
	} {
		extra, err := rc.beforeModel(context.Background(), history)
		if err != nil || len(extra) != 0 {
			t.Fatalf("%s: extra = %+v, err = %v", name, extra, err)
		}
	}
}

func TestRunNoticesAreNotRequests(t *testing.T) {
	for content, want := range map[string]bool{
		planReminderText: true,
		verifyRejectPrefix + "还没查券。办完后再 finish(closed)": true,
		`[{"kind":"coupon_redeemed"}]`:                  false,
	} {
		if got := isRunNotice(ai.Message{Role: ai.RoleUser, Content: content}); got != want {
			t.Fatalf("isRunNotice(%q) = %v", content, got)
		}
	}
	if isRunNotice(ai.Message{Role: ai.RoleAssistant, Content: planReminderText}) {
		t.Fatal("only user messages are run notices")
	}
}

func TestVerifyInputUsesToolResultsOfThisRunOnly(t *testing.T) {
	phone := "13812345678"
	history := join(
		[]ai.Message{{Role: ai.RoleUser, Content: "旧事件"}},
		otherRound("old"),
		[]ai.Message{{Role: ai.RoleUser, Content: "新事件 " + phone}},
		[]ai.Message{
			{Role: ai.RoleAssistant, Content: "自述：我全办完了", ToolCalls: []ai.ToolCall{
				{ID: "c1", Name: "test_counter", Arguments: `{"key":"k1"}`}, {ID: planUpdateName, Name: planUpdateName, Arguments: "{}"}, {ID: "f", Name: "finish", Arguments: `{"status":"closed"}`},
			}},
			toolResult("c1", `{"ok":"结果一"}`), toolResult(planUpdateName, "{}"), toolResult("f", `{"status":"closed"}`),
			{Role: ai.RoleUser, Content: planReminderText},
		},
	)
	rc := &runContext{runStart: 3}
	input := rc.verifyInput(history, []planItem{{"查券", planDone}, {"交办", planInProgress}})
	for _, want := range []string{"新事件", "[手机号]", "- [done] 查券", "- [in_progress] 交办", "工具 test_counter 参数 {\"key\":\"k1\"} 结果：{\"ok\":\"结果一\"}"} {
		if !strings.Contains(input, want) {
			t.Fatalf("input lacks %q:\n%s", want, input)
		}
	}
	for _, unwanted := range []string{"旧事件", "get_redemption", phone, "自述", "finish", "【提醒】"} {
		if strings.Contains(input, unwanted) {
			t.Fatalf("input contains %q:\n%s", unwanted, input)
		}
	}
	if !strings.Contains((&runContext{}).verifyInput(nil, nil), "（没有）") {
		t.Fatal("empty plan and calls are shown as none")
	}
}

func TestVerifyToolLinesTruncateAndDropOldestWhole(t *testing.T) {
	var history []ai.Message
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("c%02d", i)
		history = append(history,
			ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: id, Name: "test_counter", Arguments: fmt.Sprintf(`{"i":%d}`, i)}}},
			toolResult(id, strings.Repeat("字", 3000)))
	}
	lines := verifyToolLines(history)
	if got := byteLen(lines); got > maxVerifyToolBytes {
		t.Fatalf("tool lines = %d bytes, limit %d", got, maxVerifyToolBytes)
	}
	entries := strings.Split(strings.TrimSuffix(lines, "\n"), "\n")
	if len(entries) < 2 || len(entries) >= 20 {
		t.Fatalf("kept %d of 20 entries", len(entries))
	}
	for _, entry := range entries {
		// 每条结果截到 1500 字；整条保留或整条丢弃，不会剩半条。
		_, result, _ := strings.Cut(entry, "结果：")
		if got := len([]rune(result)); got != maxVerifyResultRunes {
			t.Fatalf("entry holds %d result runes, want %d", got, maxVerifyResultRunes)
		}
	}
	if strings.Contains(lines, `{"i":0}`) || !strings.Contains(lines, `{"i":19}`) {
		t.Fatalf("oldest entries must go first:\n%s", lines)
	}
}
