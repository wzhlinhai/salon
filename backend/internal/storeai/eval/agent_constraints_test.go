package storeaieval

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

// TestRunAgentSuiteFinishVerifyOffSkipsVerifier 验证 --off finish-verify 真实生效且记录在报告中：
// 开启时 finish(closed) 触发收尾核对模型（核对打回一次后再放行）；关闭时跳过核对模型直接放行，且 report.ConstraintsOff 记录 finish-verify。
func TestRunAgentSuiteFinishVerifyOffSkipsVerifier(t *testing.T) {
	full, err := storeobs.LoadAgentSuite()
	if err != nil {
		t.Fatal(err)
	}
	var chosen storeobs.AgentCase
	for _, c := range full.Cases {
		if c.ID == "revisit-list-assigns" {
			chosen = c
			break
		}
	}
	if chosen.ID == "" {
		t.Fatal("agent_cases.json 中未找到 revisit-list-assigns 用例")
	}
	suite := &storeobs.AgentSuite{Cases: []storeobs.AgentCase{chosen}, Hash: full.Hash}

	runWith := func(off ai.ConstraintsOff) (AgentReport, int32) {
		var verifierCalls atomic.Int32
		mainFactory := func(c storeobs.AgentCase, f *eval.Fixture) ai.Model {
			oracle := &OracleAgent{Case: c, Fixture: f}
			return aitest.NewModel(func(ctx context.Context, _ int, history []ai.Message, tools []ops.Tool) (ai.Message, error) {
				// 被收尾核对打回时重新提交 finish(closed)。
				if last := history[len(history)-1]; last.Role == ai.RoleUser && strings.HasPrefix(last.Content, "收尾核对没通过：") {
					return agentToolCall("retry_finish", "finish", map[string]any{"status": "closed"}), nil
				}
				return oracle.Chat(ctx, history, tools)
			})
		}
		verifierFactory := func(_ storeobs.AgentCase, _ *eval.Fixture) ai.Model {
			return aitest.NewModel(func(_ context.Context, _ int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
				n := verifierCalls.Add(1)
				if n == 1 {
					return ai.Message{Role: ai.RoleAssistant, Content: `{"done":false,"reason":"请再核对一次"}`}, nil
				}
				return ai.Message{Role: ai.RoleAssistant, Content: `{"done":true,"reason":""}`}, nil
			})
		}
		report, err := RunAgentSuiteWithOptions(context.Background(), t, suite, AgentRunOptions{
			ModelName:   "scripted",
			BaseURLHost: "offline",
			Off:         off,
			Classifier:  verifierFactory,
		}, mainFactory)
		if err != nil {
			t.Fatalf("RunAgentSuiteWithOptions(off=%v): %v", off.Names(), err)
		}
		return report, verifierCalls.Load()
	}

	onReport, onCalls := runWith(nil)
	if onCalls < 2 {
		t.Fatalf("default finish-verify ON should invoke verifier (bounce + pass), got %d calls; case=%+v", onCalls, onReport.Cases)
	}
	if len(onReport.ConstraintsOff) != 0 {
		t.Fatalf("default report.ConstraintsOff = %v, want empty", onReport.ConstraintsOff)
	}

	offReport, offCalls := runWith(ai.ConstraintsOff{ai.ConstraintFinishVerify: true})
	if offCalls != 0 {
		t.Fatalf("finish-verify OFF must skip verifier completely, got %d calls", offCalls)
	}
	if !slices.Equal(offReport.ConstraintsOff, []string{ai.ConstraintFinishVerify}) {
		t.Fatalf("off report.ConstraintsOff = %v, want [finish-verify]", offReport.ConstraintsOff)
	}
	if offReport.Pass != 1 {
		t.Fatalf("off report expected pass=1, got %+v", offReport.Cases)
	}
}
