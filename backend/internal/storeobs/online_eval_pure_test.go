package storeobs_test

import (
	"math"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

// #716：在线评测的开关解析与轨迹健康度是纯输入逻辑，不连库、不依赖 storeai 夹具；期望与原 storeai 测试一致。
func TestOnlineEvalConfigFromEnv(t *testing.T) {
	cfg, err := storeobs.OnlineEvalConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled() || cfg.SampleRate != 0 || cfg.DailyCap != 100 || cfg.JudgeEnabled || cfg.JudgeModel != "" {
		t.Fatalf("default cfg = %+v", cfg)
	}
	env := map[string]string{
		storeobs.AIOnlineEvalSampleRateEnv:   "0.10",
		storeobs.AIOnlineEvalDailyCapEnv:     "50",
		storeobs.AIOnlineEvalJudgeEnabledEnv: "on",
		storeobs.AIOnlineEvalJudgeModelEnv:   "deepseek-judge",
	}
	cfg, err = storeobs.OnlineEvalConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled() || math.Abs(cfg.SampleRate-0.10) > 1e-9 || cfg.DailyCap != 50 || !cfg.JudgeEnabled || cfg.JudgeModel != "deepseek-judge" {
		t.Fatalf("parsed cfg = %+v", cfg)
	}
	for _, bc := range []map[string]string{
		{storeobs.AIOnlineEvalSampleRateEnv: "-0.1"},
		{storeobs.AIOnlineEvalSampleRateEnv: "1.5"},
		{storeobs.AIOnlineEvalSampleRateEnv: "abc"},
		{storeobs.AIOnlineEvalDailyCapEnv: "-1"},
		{storeobs.AIOnlineEvalDailyCapEnv: "ten"},
		{storeobs.AIOnlineEvalJudgeEnabledEnv: "yes"},
	} {
		if _, err := storeobs.OnlineEvalConfigFromEnv(func(k string) string { return bc[k] }); err == nil {
			t.Fatalf("expected error for invalid env %+v", bc)
		}
	}
}

func TestOnlineEvalTrajectoryAnalysis(t *testing.T) {
	msgs := []ai.Message{
		{Role: ai.RoleUser, Content: "查一下今天预约"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "list_appointments", Arguments: `{"date":"2026-11-27","status":"confirmed"}`}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: `{"error":"timeout"}`, Failed: true},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c2", Name: "list_appointments", Arguments: `{"status": "confirmed", "date": "2026-11-27"}`}}},
		{Role: ai.RoleTool, ToolCallID: "c2", Content: `{"items":[]}`, Failed: false},
		{Role: ai.RoleAssistant, Content: "今天暂时没有已确认的预约。"},
	}
	traj := storeobs.AnalyzeOnlineTrajectory(msgs, 1000)
	if traj.StepCount != 3 || traj.ToolErrorCount != 1 || !traj.LoopDetected {
		t.Fatalf("traj = %+v, want step=3 err=1 loop=true", traj)
	}
	if traj.ContextUtilizationPct <= 0 || traj.ContextUtilizationPct > 100 {
		t.Fatalf("context_utilization_pct = %v, want (0, 100]", traj.ContextUtilizationPct)
	}
	noLoop := storeobs.AnalyzeOnlineTrajectory([]ai.Message{{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
		{ID: "c1", Name: "list_appointments", Arguments: `{"date":"2026-11-27"}`},
		{ID: "c2", Name: "list_appointments", Arguments: `{"date":"2026-11-28"}`},
	}}}, 1000)
	if noLoop.LoopDetected {
		t.Fatalf("different args must not trigger loop_detected: %+v", noLoop)
	}
}
