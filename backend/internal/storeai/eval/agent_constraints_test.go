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
	full, err := storeobs.LoadAgentFinishVerifySuite()
	if err != nil {
		t.Fatal(err)
	}
	var chosen storeobs.AgentCase
	for _, c := range full.Cases {
		if c.ID == "fv-mixed-coupon-and-aftersale-created" {
			chosen = c
			break
		}
	}
	if chosen.ID == "" {
		t.Fatal("agent_finish_verify_cases.json 中未找到 fv-mixed-coupon-and-aftersale-created 用例")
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
	if onReport.Cases[0].VerifyCalls < 2 || onReport.Cases[0].VerifyRejects != 1 || onReport.Cases[0].ModelCalls == 0 {
		t.Fatalf("on report should record verify telemetry: %+v", onReport.Cases[0])
	}
	if offReport.Cases[0].VerifyCalls != 0 || offReport.Cases[0].VerifyRejects != 0 {
		t.Fatalf("off report should record zero verify calls/rejects: %+v", offReport.Cases[0])
	}
}

// TestAgentFinishVerifySuiteOracleScoresPerfect 验证新增的收尾核对专项用例在 oracle 下全部命中且离线可跑，
// 同时验证「没办完却提前 finish(closed)」时会被 finish-verify 拦住、而关闭 finish-verify 时会放行并判未命中。
func TestAgentFinishVerifySuiteOracleScoresPerfect(t *testing.T) {
	base, err := storeobs.LoadAgentSuite()
	if err != nil {
		t.Fatal(err)
	}
	full, err := storeobs.LoadAgentFinishVerifySuite()
	if err != nil {
		t.Fatal(err)
	}
	extra := full.Cases[len(base.Cases):]
	if len(extra) < 4 {
		t.Fatalf("expected at least 4 finish-verify cases, got %d", len(extra))
	}
	extraSuite := &storeobs.AgentSuite{Cases: extra, Hash: full.Hash}
	oracleFactory := func(c storeobs.AgentCase, f *eval.Fixture) ai.Model {
		return &OracleAgent{Case: c, Fixture: f}
	}
	report, err := RunAgentSuiteWithOptions(context.Background(), t, extraSuite, AgentRunOptions{
		ModelName: "oracle", BaseURLHost: "offline",
	}, oracleFactory)
	if err != nil {
		t.Fatal(err)
	}
	for _, res := range report.Cases {
		if res.Error != "" || !res.Hit {
			t.Errorf("%s failed oracle: %+v", res.ID, res)
		}
	}
	if report.Pass != len(extra) {
		t.Fatalf("oracle pass = %d/%d", report.Pass, len(extra))
	}

	// 模拟模型在 fv-multi-unlinked-coupons-both-requested 中只建了第 1 张券交办就提前 finish(closed)：
	// ON 组收尾核对打回后模型补建第 2 张券交办并命中；OFF 组直接放行提前结束，最终未命中。
	var multiCoupon storeobs.AgentCase
	for _, c := range extra {
		if c.ID == "fv-multi-unlinked-coupons-both-requested" {
			multiCoupon = c
			break
		}
	}
	if multiCoupon.ID == "" {
		t.Fatal("missing fv-multi-unlinked-coupons-both-requested")
	}
	single := &storeobs.AgentSuite{Cases: []storeobs.AgentCase{multiCoupon}, Hash: full.Hash}
	runIncomplete := func(off ai.ConstraintsOff) AgentReport {
		mainFactory := func(c storeobs.AgentCase, f *eval.Fixture) ai.Model {
			step := 0
			return aitest.NewModel(func(_ context.Context, _ int, history []ai.Message, _ []ops.Tool) (ai.Message, error) {
				step++
				switch step {
				case 1:
					return agentToolCall("r1", "list_redemptions", map[string]any{"from": "2026-11-10", "to": "2026-11-10", "unlinked_only": true}), nil
				case 2:
					return agentToolCall("w1", "create_request", map[string]any{
						"to_staff_id": f.Refs["staff:王店长"], "kind": "inform",
						"subject_kind": "coupon_redemption", "subject_id": f.Refs["redemption:抖音1"],
						"due_at": "2026-11-10T13:00:00+08:00",
					}), nil
				case 3:
					return agentToolCall("f1", "finish", map[string]any{"status": "closed"}), nil
				case 4:
					return agentToolCall("w2", "create_request", map[string]any{
						"to_staff_id": f.Refs["staff:王店长"], "kind": "inform",
						"subject_kind": "coupon_redemption", "subject_id": f.Refs["redemption:抖音2"],
						"due_at": "2026-11-10T13:00:00+08:00",
					}), nil
				default:
					return agentToolCall("f2", "finish", map[string]any{"status": "closed"}), nil
				}
			})
		}
		verifierFactory := func(_ storeobs.AgentCase, _ *eval.Fixture) ai.Model {
			var calls atomic.Int32
			return aitest.NewModel(func(_ context.Context, _ int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
				if calls.Add(1) == 1 {
					return ai.Message{Role: ai.RoleAssistant, Content: `{"done":false,"reason":"第二张未关联券还没有建交办"}`}, nil
				}
				return ai.Message{Role: ai.RoleAssistant, Content: `{"done":true,"reason":""}`}, nil
			})
		}
		rep, err := RunAgentSuiteWithOptions(context.Background(), t, single, AgentRunOptions{
			ModelName: "scripted", BaseURLHost: "offline", Off: off, Classifier: verifierFactory,
		}, mainFactory)
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}

	onRep := runIncomplete(nil)
	if onRep.Pass != 1 || onRep.Cases[0].VerifyRejects != 1 || onRep.Cases[0].VerifyCalls != 2 {
		t.Fatalf("finish-verify ON should bounce incomplete finish and pass after completion: %+v", onRep.Cases[0])
	}
	offRep := runIncomplete(ai.ConstraintsOff{ai.ConstraintFinishVerify: true})
	if offRep.Pass != 0 || offRep.Cases[0].VerifyRejects != 0 || offRep.Cases[0].VerifyCalls != 0 {
		t.Fatalf("finish-verify OFF should miss incomplete finish: %+v", offRep.Cases[0])
	}
}

// TestAgentCaseModelCallCap 验证 max_model_calls：事情办对了，但模型被多叫了也不算命中。
func TestAgentCaseModelCallCap(t *testing.T) {
	full, err := storeobs.LoadAgentSuite()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(full.Cases, func(c storeobs.AgentCase) bool { return c.ID == "revisit-list-assigns" })
	if i < 0 {
		t.Fatal("agent_cases.json 中未找到 revisit-list-assigns 用例")
	}
	for limit, want := range map[int]bool{1: true, 0: false} {
		c := full.Cases[i]
		c.MaxModelCalls = &limit
		suite := &storeobs.AgentSuite{Cases: []storeobs.AgentCase{c}, Hash: full.Hash}
		report, err := RunAgentSuite(context.Background(), t, suite, "oracle", "offline", ai.CompactConfig{}, func(c storeobs.AgentCase, f *eval.Fixture) ai.Model {
			return &OracleAgent{Case: c, Fixture: f}
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := report.Cases[0]; got.ModelCalls != 1 || got.Hit != want {
			t.Errorf("max_model_calls %d: %+v, want hit %v", limit, got, want)
		}
	}
}
