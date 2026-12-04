package eval

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// fakeClock 是确定的时钟：只在 Advance 时前进。
type fakeClock struct{ now time.Time }

func newFakeClock() *fakeClock { return &fakeClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// scriptModel 在一次调用里按脚本推进假时钟并交出流式文字，然后返回固定回复。
type scriptModel struct {
	clock  *fakeClock
	script func(ctx context.Context, clock *fakeClock)
	// afterAsk 在对话结束后、评分之前由 runner 调用 Finish 时执行，用来模拟收尾和评分耗时。
	afterAsk func(clock *fakeClock)
}

func (m scriptModel) Finish() error {
	if m.afterAsk != nil {
		m.afterAsk(m.clock)
	}
	return nil
}

func (m scriptModel) Chat(ctx context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
	m.script(ctx, m.clock)
	return ai.Message{Role: ai.RoleAssistant, Content: "好的"}, nil
}

func scriptedRun(t *testing.T, timed bool, script func(ctx context.Context, clock *fakeClock)) Report {
	t.Helper()
	return scriptedRunAfter(t, timed, script, nil)
}

func scriptedRunAfter(t *testing.T, timed bool, script func(ctx context.Context, clock *fakeClock), afterAsk func(clock *fakeClock)) Report {
	t.Helper()
	clock := newFakeClock()
	suite := mustSuite(t)
	one := &Suite{Cases: suite.Cases[:1], Hash: suite.Hash, Raw: suite.Raw}
	factory := func(Case, *Fixture) ai.Model { return scriptModel{clock: clock, script: script, afterAsk: afterAsk} }
	report, err := Run(context.Background(), t, one, RunConfig{ModelName: "script", BaseURLHost: "offline", Now: clock.Now, Timed: timed}, factory)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestEvalLatencyFirstReplyBeforeTotal(t *testing.T) {
	report := scriptedRun(t, true, func(ctx context.Context, clock *fakeClock) {
		clock.Advance(200 * time.Millisecond)
		ai.DeltaFrom(ctx)("你")
		clock.Advance(300 * time.Millisecond)
		ai.DeltaFrom(ctx)("好")
		clock.Advance(500 * time.Millisecond)
	})
	result := report.Cases[0]
	if result.FirstReplyMS == nil || *result.FirstReplyMS != 200 || result.LatencyMS == nil || *result.LatencyMS != 1000 || result.ModelCalls != 1 {
		t.Fatalf("first=%v total=%v calls=%d", result.FirstReplyMS, result.LatencyMS, result.ModelCalls)
	}
	latency := report.Aggregates.Latency
	if latency == nil || latency.FirstReplyMS == nil || latency.FirstReplyMS.P50 != 200 || latency.TotalMS.P90 != 1000 || latency.ModelCalls.P50 != 1 {
		t.Fatalf("aggregate latency = %+v", latency)
	}
}

func TestEvalLatencyNotStreamedFirstReplyEqualsTotal(t *testing.T) {
	report := scriptedRun(t, true, func(_ context.Context, clock *fakeClock) { clock.Advance(700 * time.Millisecond) })
	result := report.Cases[0]
	if result.FirstReplyMS == nil || *result.FirstReplyMS != 700 || result.LatencyMS == nil || *result.LatencyMS != 700 {
		t.Fatalf("first=%v total=%v", result.FirstReplyMS, result.LatencyMS)
	}
}

func TestEvalLatencyReplayLeavesTimingEmpty(t *testing.T) {
	cassette, err := LoadCassette(baselinePath)
	if err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock()
	report := replayReport(t, cassette, RunConfig{Now: func() time.Time { clock.Advance(time.Second); return clock.Now() }})
	for _, result := range report.Cases {
		if result.LatencyMS != nil || result.FirstReplyMS != nil || result.ModelCalls == 0 {
			t.Fatalf("%s: replay must not invent timing: %+v %+v calls=%d", result.ID, result.LatencyMS, result.FirstReplyMS, result.ModelCalls)
		}
	}
	latency := report.Aggregates.Latency
	if latency == nil || latency.FirstReplyMS != nil || latency.TotalMS != nil || latency.ModelCalls == nil {
		t.Fatalf("replay aggregate latency = %+v", latency)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		Cases []map[string]any `json:"cases"`
	}
	_ = json.Unmarshal(raw, &fields)
	for _, key := range []string{"latency_ms", "first_reply_ms"} {
		if _, ok := fields.Cases[0][key]; ok {
			t.Fatalf("replay must not write %s: %s", key, raw)
		}
	}
}

func TestEvalLatencyTimerResetUsesResentText(t *testing.T) {
	clock := newFakeClock()
	timer := newReplyTimer(clock.Now)
	clock.Advance(100 * time.Millisecond)
	timer.Event(ai.StreamEvent{Kind: ai.StreamDelta, Text: "半"})
	clock.Advance(100 * time.Millisecond)
	timer.Event(ai.StreamEvent{Kind: ai.StreamReset})
	clock.Advance(200 * time.Millisecond)
	timer.Event(ai.StreamEvent{Kind: ai.StreamDelta, Text: ""})
	timer.Event(ai.StreamEvent{Kind: ai.StreamTool, Text: "查客户"})
	clock.Advance(200 * time.Millisecond)
	timer.Event(ai.StreamEvent{Kind: ai.StreamDelta, Text: "重发"})
	clock.Advance(100 * time.Millisecond)
	timer.Event(ai.StreamEvent{Kind: ai.StreamDelta, Text: "后面的字"})
	clock.Advance(300 * time.Millisecond)
	total, first := timer.Finish()
	if first != 600 || total != 1000 {
		t.Fatalf("first=%d total=%d, want 600 / 1000", first, total)
	}

	// 重置后没有再收到文字：首个回复等于整次时长。
	timer = newReplyTimer(clock.Now)
	timer.Event(ai.StreamEvent{Kind: ai.StreamDelta, Text: "半"})
	timer.Event(ai.StreamEvent{Kind: ai.StreamReset})
	clock.Advance(800 * time.Millisecond)
	if total, first = timer.Finish(); first != 800 || total != 800 {
		t.Fatalf("first=%d total=%d, want 800 / 800", first, total)
	}
}

func TestEvalPercentiles(t *testing.T) {
	if percentiles(nil) != nil {
		t.Fatal("no values must give no percentiles")
	}
	ten := []int64{9, 3, 1, 10, 5, 7, 2, 8, 4, 6}
	if p := percentiles(ten); p.P50 != 5 || p.P90 != 9 || p.Cases != 10 {
		t.Fatalf("1..10 = %+v", p)
	}
	if ten[0] != 9 {
		t.Fatal("percentiles must not reorder the caller's slice")
	}
	if p := percentiles([]int64{40, 10, 30, 20}); p.P50 != 20 || p.P90 != 40 {
		t.Fatalf("4 values = %+v", p)
	}
	if p := percentiles([]int64{7}); p.P50 != 7 || p.P90 != 7 || p.Cases != 1 {
		t.Fatalf("1 value = %+v", p)
	}
}

func TestEvalCasesLatencyCountsOnlyCasesWithNumbers(t *testing.T) {
	ms := func(v int64) *int64 { return &v }
	results := []CaseResult{
		{ID: "a", FirstReplyMS: ms(100), LatencyMS: ms(1000), ModelCalls: 2},
		{ID: "b", FirstReplyMS: ms(300), LatencyMS: ms(3000), ModelCalls: 4},
		{ID: "c", ModelCalls: 3},
		{ID: "d"},
	}
	latency := casesLatency(results)
	if latency.FirstReplyMS.Cases != 2 || latency.FirstReplyMS.P50 != 100 || latency.FirstReplyMS.P90 != 300 {
		t.Fatalf("first reply = %+v", latency.FirstReplyMS)
	}
	if latency.TotalMS.Cases != 2 || latency.TotalMS.P90 != 3000 {
		t.Fatalf("total = %+v", latency.TotalMS)
	}
	if latency.ModelCalls.Cases != 3 || latency.ModelCalls.P50 != 3 || latency.ModelCalls.P90 != 4 {
		t.Fatalf("calls = %+v", latency.ModelCalls)
	}
	if casesLatency([]CaseResult{{ID: "d"}}) != nil {
		t.Fatal("no numbers must give no latency")
	}
}

func TestEvalOldReportWithoutLatencyStillReadsAndCompares(t *testing.T) {
	old := `{"run":{"case_file_hash":"h"},"cases":[{"id":"a","overall":true,"latency_ms":0,"model_calls":2}],"aggregates":{"overall":{"cases":1,"overall_pass":1,"overall_accuracy":1},"usage":{}},"known_gaps":{}}`
	var report Report
	if err := json.Unmarshal([]byte(old), &report); err != nil {
		t.Fatal(err)
	}
	if report.Aggregates.Latency != nil || report.Cases[0].FirstReplyMS != nil {
		t.Fatalf("old report must read as having no latency: %+v", report)
	}
	if _, err := Compare(report, report, false); err != nil {
		t.Fatal(err)
	}
}

func TestEvalLatencyExcludesScoring(t *testing.T) {
	report := scriptedRunAfter(t, true,
		func(_ context.Context, clock *fakeClock) { clock.Advance(700 * time.Millisecond) },
		func(clock *fakeClock) { clock.Advance(5 * time.Second) })
	result := report.Cases[0]
	if result.LatencyMS == nil || *result.LatencyMS != 700 || result.FirstReplyMS == nil || *result.FirstReplyMS != 700 {
		t.Fatalf("scoring time leaked into latency: total=%v first=%v", result.LatencyMS, result.FirstReplyMS)
	}
}

func TestEvalAggregateLatencySplitsKnownGaps(t *testing.T) {
	ms := func(v int64) *int64 { return &v }
	results := []CaseResult{
		{ID: "a", LatencyMS: ms(1000), FirstReplyMS: ms(100), ModelCalls: 1},
		{ID: "b", LatencyMS: ms(2000), FirstReplyMS: ms(200), ModelCalls: 2},
		{ID: "g", KnownGap: true, LatencyMS: ms(90000), FirstReplyMS: ms(9000), ModelCalls: 6},
	}
	main, gaps := Aggregate(results, false).Latency, Aggregate(results, true).Latency
	if main.TotalMS.Cases != 2 || main.TotalMS.P90 != 2000 || main.ModelCalls.P90 != 2 {
		t.Fatalf("main latency = %+v %+v", main.TotalMS, main.ModelCalls)
	}
	if gaps.TotalMS.Cases != 1 || gaps.TotalMS.P90 != 90000 || gaps.ModelCalls.P50 != 6 {
		t.Fatalf("known gap latency = %+v %+v", gaps.TotalMS, gaps.ModelCalls)
	}
}
