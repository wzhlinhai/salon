package storeai_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/analysis"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 假执行器：固定返回一段带顾客姓名和完整手机号的文字，模拟脚本把身份打印了出来。
type leakyExec struct{ output string }

func (e leakyExec) Run(context.Context, map[string][]byte, string) (analysis.Result, error) {
	return analysis.Result{Output: e.output}, nil
}

func hasTool(names []string, want string) bool { return slices.Contains(names, want) }

// analyze_data 的文字输出和其他工具结果一样先去标识再发给外部模型：执行器输出里的顾客姓名、完整手机号发出去时已被替换；
// 配了执行器时对话里有这个工具。
func TestAnalyzeDataOutputIsDeidentifiedBeforeTheModelSeesIt(t *testing.T) {
	model := &scriptedModel{}
	shop, now, _, _ := chatShop(t, model)
	addFakeCustomer(t, shop, fakeName1, fakePhone1, "")
	model.turns = []ai.Message{
		toolTurn("analyze_data", map[string]any{"datasets": []string{"payments"}, "code": "print('x')"}),
		finalTurn("看完了"),
	}
	mustSend(t, shop, shop.Owner, "分析一下付款", nil)
	runner := newRunner(shop, model)
	runner.Analysis = leakyExec{output: "最高的顾客是 " + fakeName1 + "，电话 " + fakePhone1 + "，共 3 单"}
	runOnce(t, shop, now, runner.Run)

	if model.calls != 2 {
		t.Fatalf("model calls = %d, want 2", model.calls)
	}
	if !hasTool(model.toolNames(0), "analyze_data") {
		t.Fatalf("analyze_data is not offered with an executor: %v", model.toolNames(0))
	}
	sent := sentText(model)
	requireNoPersonalData(t, strings.ReplaceAll(sent, "分析一下付款", ""), fakeName1, fakePhone1)
	if !strings.Contains(sent, "共 3 单") {
		t.Fatalf("the tool result never reached the model:\n%s", sent)
	}
}

// 员工对话的构造：Analysis 为 nil 时指纹里没有 analyze_data，非 nil 时有（指纹含工具名）。
func TestNewConversationChatOffersAnalyzeDataOnlyWithAnExecutor(t *testing.T) {
	shop := optest.OpenShop(t)
	now := time.Now()
	var rules settings.Rules
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		_, rules, err = settings.CurrentRules(context.Background(), q, shop.Res.StoreID, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	caller, ok := shop.CallerFor(t, shop.Owner)
	if !ok {
		t.Fatal("no owner caller")
	}
	deps := storeai.ConversationChatDeps{Registry: shop.Registry, Now: func() time.Time { return now }, Rules: rules}
	without := storeai.NewConversationChat(deps).PromptFingerprint(caller)
	deps.Analysis = leakyExec{}
	with := storeai.NewConversationChat(deps).PromptFingerprint(caller)
	if without == with {
		t.Fatal("指纹没有反映 analyze_data 工具")
	}
	deps.Analysis = nil
	if again := storeai.NewConversationChat(deps).PromptFingerprint(caller); again != without {
		t.Fatal("没配执行器的指纹应当稳定")
	}
}

// Runner.ConstraintsOff（线上取自 AI_CONSTRAINTS_OFF）进到员工对话：关 plan、skills 后发给模型的工具里没有它们；默认都有。
func TestRunnerConstraintsOffReachesTheConversation(t *testing.T) {
	offered := func(off ai.ConstraintsOff) []string {
		model := &scriptedModel{}
		shop, now, _, _ := chatShop(t, model)
		model.turns = []ai.Message{finalTurn("好")}
		mustSend(t, shop, shop.Owner, "你好", nil)
		runner := newRunner(shop, model)
		runner.ConstraintsOff = off
		runOnce(t, shop, now, runner.Run)
		return model.toolNames(0)
	}
	on := offered(nil)
	if hasTool(on, ai.DelegateName) {
		t.Fatalf("员工对话不该有 delegate（#567）：%v", on)
	}
	for _, name := range []string{"plan_update", ai.LoadSkillName} {
		if !hasTool(on, name) {
			t.Fatalf("默认请求缺 %s：%v", name, on)
		}
	}
	off := offered(ai.ConstraintsOff{ai.ConstraintPlan: true, ai.ConstraintSkills: true})
	for _, name := range []string{"plan_update", ai.LoadSkillName} {
		if hasTool(off, name) {
			t.Fatalf("关掉后请求里还有 %s：%v", name, off)
		}
	}
	if !hasTool(off, "memory_write") {
		t.Fatalf("关约束不该动记忆工具：%v", off)
	}
}

// 员工对话里 analyze_data 跑过之后，打开会话时这条回答带着分析记录（数据集、代码、输出）。
func TestAnalyzeDataRecordIsShownOnTheAnswer(t *testing.T) {
	model := &scriptedModel{}
	shop, now, _, _ := chatShop(t, model)
	token := shop.Owner // 只有有 report.view 的人才有 analyze_data
	model.turns = []ai.Message{
		toolTurn("analyze_data", map[string]any{"datasets": []string{"payments", "orders"}, "code": "print('x')"}),
		finalTurn("看完了"),
	}
	conversationID, _ := mustSend(t, shop, token, "分析一下付款", nil)
	runner := newRunner(shop, model)
	runner.Analysis = leakyExec{output: "共 3 单"}
	runOnce(t, shop, now, runner.Run)

	detail := shop.Call(t, token, "get_ai_conversation", map[string]any{"id": conversationID}, 200).Body
	messages, _ := detail["messages"].([]any)
	last, _ := messages[len(messages)-1].(map[string]any)
	analyses, _ := last["analyses"].([]any)
	if last["role"] != "assistant" || len(analyses) != 1 {
		t.Fatalf("last message = %v", last)
	}
	got, _ := analyses[0].(map[string]any)
	datasets, _ := got["datasets"].([]any)
	if got["code"] != "print('x')" || got["output"] != "共 3 单" || got["exit_code"] != float64(0) || len(datasets) != 2 || datasets[0] != "payments" || datasets[1] != "orders" {
		t.Fatalf("analysis = %v", got)
	}
}
