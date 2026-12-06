package eval

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// request 是假模型收到的一次请求：系统提示和工具名。
type request struct {
	system string
	tools  []string
}

// captureModel 记下每次请求，并按脚本回复：第一次调 delegate（只在工具里有它时），之后回复「完成：」加上最后一条工具结果。
type captureModel struct {
	mu       sync.Mutex
	requests []request
	sub      string
	calls    int
	// toolResult 是最后一次看到的工具结果（delegate 的结论）。
	toolResult string
}

func (m *captureModel) Chat(_ context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	m.requests = append(m.requests, request{system: messages[0].Content, tools: names})
	m.calls++
	last := messages[len(messages)-1]
	switch {
	case slices.Contains(names, ai.DelegateName) && m.calls == 1:
		args, _ := json.Marshal(map[string]string{"task": "查一下"})
		return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "d1", Name: ai.DelegateName, Arguments: string(args)}}}, nil
	case last.Role == ai.RoleTool:
		m.toolResult = last.Content
		return ai.Message{Role: ai.RoleAssistant, Content: "完成：" + last.Content}, nil
	default:
		return ai.Message{Role: ai.RoleAssistant, Content: m.sub}, nil
	}
}

func (m *captureModel) first() request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests[0]
}

func oneCaseRun(t *testing.T, cfg RunConfig) (Report, *captureModel) {
	t.Helper()
	suite := &Suite{Hash: mustSuite(t).Hash, Cases: repeatSuite(t).Cases[:1]}
	model := &captureModel{sub: "真子运行结论"}
	cfg.ModelName, cfg.BaseURLHost = "fake", "offline"
	report, err := Run(context.Background(), t, suite, cfg, func(Case, *Fixture) ai.Model { return model })
	if err != nil {
		t.Fatal(err)
	}
	return report, model
}

// 默认两个机制都在：说明里有计划和记忆，工具里有 plan_update 和 delegate。
func TestEvalDefaultRequestHasPlanAndDelegate(t *testing.T) {
	report, model := oneCaseRun(t, RunConfig{})
	req := model.first()
	if !strings.Contains(req.system, "plan_update") || !slices.Contains(req.tools, "plan_update") || !slices.Contains(req.tools, ai.DelegateName) {
		t.Fatalf("默认请求缺计划或 delegate：tools = %v", req.tools)
	}
	if len(report.Run.ConstraintsOff) != 0 || report.Run.RealSubRun {
		t.Fatalf("默认报告不该记开关：%+v", report.Run)
	}
	raw, _ := json.Marshal(report.Run)
	for _, key := range []string{"constraints_off", "real_sub_run"} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("默认报告元数据带了 %s：%s", key, raw)
		}
	}
}

func TestEvalNoPlanDropsPlanGuideAndTool(t *testing.T) {
	report, model := oneCaseRun(t, RunConfig{Off: offOf(t, ai.ConstraintPlan)})
	req := model.first()
	if strings.Contains(req.system, "plan_update") || slices.Contains(req.tools, "plan_update") {
		t.Fatalf("关计划后请求里还有计划：tools = %v", req.tools)
	}
	if !slices.Contains(req.tools, ai.DelegateName) || !slices.Contains(req.tools, "memory_write") || !strings.Contains(req.system, "记忆") {
		t.Fatalf("关计划不该动 delegate 和记忆：tools = %v", req.tools)
	}
	if !slices.Equal(report.Run.ConstraintsOff, []string{ai.ConstraintPlan}) {
		t.Fatalf("报告元数据 = %+v", report.Run)
	}
}

func TestEvalNoDelegateDropsDelegateTool(t *testing.T) {
	report, model := oneCaseRun(t, RunConfig{Off: offOf(t, ai.ConstraintDelegate)})
	req := model.first()
	if slices.Contains(req.tools, ai.DelegateName) {
		t.Fatalf("关 delegate 后工具里还有它：%v", req.tools)
	}
	if !slices.Contains(req.tools, "plan_update") || !strings.Contains(req.system, "plan_update") {
		t.Fatalf("关 delegate 不该动计划：tools = %v", req.tools)
	}
	if !slices.Equal(report.Run.ConstraintsOff, []string{ai.ConstraintDelegate}) {
		t.Fatalf("报告元数据 = %+v", report.Run)
	}
}

func TestEvalTogglesChangePromptHash(t *testing.T) {
	hashes := map[string]bool{}
	for _, cfg := range []RunConfig{{}, {Off: offOf(t, ai.ConstraintPlan)}, {Off: offOf(t, ai.ConstraintDelegate)}, {Off: offOf(t, ai.ConstraintPlan, ai.ConstraintDelegate)}, {Off: offOf(t, ai.ConstraintSkills)}, {Off: offOf(t, ai.ConstraintHowTo)}} {
		report, _ := oneCaseRun(t, cfg)
		hashes[report.Run.PromptHash] = true
	}
	if len(hashes) != 6 {
		t.Fatalf("六组开关应有六个提示词指纹，实际 %d 个", len(hashes))
	}
}

// 默认的子运行是固定假模型：对话模型只被调两次（派 delegate、收结论），结论是假的；
// RealSubRun 时子运行也走对话模型，结论是它说的，多一次模型调用。
func TestEvalSubRunStubByDefaultAndRealOnRequest(t *testing.T) {
	stubReport, stubModel := oneCaseRun(t, RunConfig{})
	if stubModel.calls != 2 || stubReport.Cases[0].ModelCalls != 2 {
		t.Fatalf("默认：模型调用 %d，报告记 %d，想要 2", stubModel.calls, stubReport.Cases[0].ModelCalls)
	}
	realReport, realModel := oneCaseRun(t, RunConfig{RealSubRun: true})
	if realModel.calls != 3 || realReport.Cases[0].ModelCalls != 3 {
		t.Fatalf("接真子运行：模型调用 %d，报告记 %d，想要 3", realModel.calls, realReport.Cases[0].ModelCalls)
	}
	if !realReport.Run.RealSubRun {
		t.Fatalf("报告没记子运行接了真模型：%+v", realReport.Run)
	}
	if !strings.Contains(stubModel.toolResult, "评测用的子运行结论") || !strings.Contains(realModel.toolResult, "真子运行结论") || strings.Contains(realModel.toolResult, "评测用的子运行结论") {
		t.Fatalf("delegate 的结果：默认 %q，接真子运行 %q", stubModel.toolResult, realModel.toolResult)
	}
}

func TestEvalSettingDiffsAndCompareNotice(t *testing.T) {
	if got := SettingDiffs(RunMeta{}, RunMeta{}); len(got) != 0 {
		t.Fatalf("相同开关不该有提示：%v", got)
	}
	got := SettingDiffs(RunMeta{}, RunMeta{ConstraintsOff: []string{"delegate", "plan"}, RealSubRun: true})
	if len(got) != 3 || !strings.Contains(got[0], "delegate") || !strings.Contains(got[1], "plan") || !strings.Contains(got[2], "真实模型") {
		t.Fatalf("diffs = %v", got)
	}
	oldReport, newReport := reportOf(runsOf("a", false, true)), reportOf(runsOf("a", false, true))
	newReport.Run.ConstraintsOff = []string{"delegate"}
	cmp, err := Compare(oldReport, newReport, false)
	if err != nil {
		t.Fatalf("开关不同只提示，不该报错：%v", err)
	}
	if len(cmp.Settings) != 1 || !strings.Contains(cmp.Settings[0], "delegate") {
		t.Fatalf("settings = %v", cmp.Settings)
	}
	same, err := Compare(oldReport, oldReport, false)
	if err != nil || len(same.Settings) != 0 {
		t.Fatalf("同开关：%v %v", same.Settings, err)
	}
}

// 开关能和 --repeat 一起用：每次运行都按开关组对话，报告里每次运行各占一条。
func TestEvalTogglesWorkWithRepeat(t *testing.T) {
	report, model := oneCaseRun(t, RunConfig{Repeat: 2, Off: offOf(t, ai.ConstraintPlan, ai.ConstraintDelegate)})
	if len(report.Cases) != 2 || report.Run.Repeat != 2 || !slices.Equal(report.Run.ConstraintsOff, []string{ai.ConstraintDelegate, ai.ConstraintPlan}) {
		t.Fatalf("report = %+v", report.Run)
	}
	for _, req := range model.requests {
		if slices.Contains(req.tools, "plan_update") || slices.Contains(req.tools, ai.DelegateName) {
			t.Fatalf("重复运行里请求还带着被关的工具：%v", req.tools)
		}
	}
}

func offOf(t *testing.T, names ...string) ai.ConstraintsOff {
	t.Helper()
	off, err := ai.NewConstraintsOff(names)
	if err != nil {
		t.Fatal(err)
	}
	return off
}

func TestEvalSkillsOffDropsCatalogAndLoadSkill(t *testing.T) {
	_, onModel := oneCaseRun(t, RunConfig{})
	if on := onModel.first(); !strings.Contains(on.system, "技能目录") || !slices.Contains(on.tools, ai.LoadSkillName) {
		t.Fatalf("默认请求缺技能：tools = %v", on.tools)
	}
	report, model := oneCaseRun(t, RunConfig{Off: offOf(t, ai.ConstraintSkills)})
	req := model.first()
	if strings.Contains(req.system, "技能目录") || slices.Contains(req.tools, ai.LoadSkillName) {
		t.Fatalf("关技能后请求里还有技能：tools = %v", req.tools)
	}
	if !slices.Contains(req.tools, "plan_update") || !slices.Contains(req.tools, ai.DelegateName) {
		t.Fatalf("关技能不该动计划和 delegate：%v", req.tools)
	}
	if !slices.Equal(report.Run.ConstraintsOff, []string{ai.ConstraintSkills}) {
		t.Fatalf("报告元数据 = %+v", report.Run)
	}
}

// 数字打回和打转检测在请求里看不出来（没有提示词或工具差别），但要写进报告，compare 才能提示两边开关不同。
func TestEvalRecordsEveryOffConstraintInTheReport(t *testing.T) {
	var all []string
	for _, c := range ai.Constraints() {
		all = append(all, c.Name)
	}
	report, _ := oneCaseRun(t, RunConfig{Off: offOf(t, all...)})
	want := slices.Sorted(slices.Values(all))
	if !slices.Equal(report.Run.ConstraintsOff, want) {
		t.Fatalf("constraints_off = %v, want %v", report.Run.ConstraintsOff, want)
	}
}

func TestEvalHowToOffDropsTheTeachingParagraphs(t *testing.T) {
	_, onModel := oneCaseRun(t, RunConfig{})
	if !strings.Contains(onModel.first().system, "compose_draft") {
		t.Fatal("默认请求里应有 compose_draft 的用法")
	}
	report, model := oneCaseRun(t, RunConfig{Off: offOf(t, ai.ConstraintHowTo)})
	req := model.first()
	if strings.Contains(req.system, "compose_draft") || strings.Contains(req.system, "【草稿结果】") || !slices.Contains(req.tools, "compose_draft") {
		t.Fatalf("关 howto：说明里不该有两段，工具不变：tools = %v", req.tools)
	}
	if !slices.Equal(report.Run.ConstraintsOff, []string{ai.ConstraintHowTo}) {
		t.Fatalf("报告元数据 = %+v", report.Run)
	}
}

// #577 之前的 aieval 把开关写成 no_plan、no_delegate：读入后折进 constraints_off，compare 的提示和新格式一致，重打分往返不丢。
func TestEvalLegacyToggleFieldsReadAsConstraintsOff(t *testing.T) {
	read := func(runJSON string) Report {
		t.Helper()
		var report Report
		if err := json.Unmarshal([]byte(`{"run":`+runJSON+`,"cases":[],"aggregates":{},"known_gaps":{}}`), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	legacy := read(`{"model":"m","no_plan":true,"no_delegate":true,"real_sub_run":true}`)
	current := read(`{"model":"m","constraints_off":["delegate","plan"],"real_sub_run":true}`)
	if !slices.Equal(legacy.Run.ConstraintsOff, []string{"delegate", "plan"}) || !slices.Equal(legacy.Run.ConstraintsOff, current.Run.ConstraintsOff) {
		t.Fatalf("legacy = %v, current = %v", legacy.Run.ConstraintsOff, current.Run.ConstraintsOff)
	}
	base := read(`{"model":"m","real_sub_run":true}`)
	if got, want := SettingDiffs(base.Run, legacy.Run), SettingDiffs(base.Run, current.Run); len(got) != 2 || !slices.Equal(got, want) {
		t.Fatalf("legacy diffs = %v, current = %v", got, want)
	}
	merged := read(`{"model":"m","no_plan":true,"constraints_off":["plan","skills"]}`)
	if !slices.Equal(merged.Run.ConstraintsOff, []string{"plan", "skills"}) {
		t.Fatalf("merged = %v", merged.Run.ConstraintsOff)
	}
	legacy.Cases = []CaseResult{{ID: "a"}}
	rescored, _, err := Rescore(legacy, &Suite{Cases: []Case{{ID: "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rescored)
	if err != nil {
		t.Fatal(err)
	}
	var back Report
	if err := json.Unmarshal(raw, &back); err != nil || !slices.Equal(back.Run.ConstraintsOff, []string{"delegate", "plan"}) || strings.Contains(string(raw), "no_plan") {
		t.Fatalf("round trip: %v, %v, %s", back.Run.ConstraintsOff, err, raw[:200])
	}
}
