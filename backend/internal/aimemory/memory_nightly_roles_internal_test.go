package aimemory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

// 夜间整理三个角色（#646）里代码校验的单元测试：不碰数据库，直接喂角色的回复看计划。

var rolesDay = time.Date(2026, 11, 27, 2, 0, 0, 0, time.UTC)

// rolesLoad 是一晚的输入：n 条当天记录（R1…，每条约 size 字节、隔一分钟）和 entries 里的记忆。
func rolesLoad(n, size int, entries ...memoryEntry) nightlyLoad {
	load := nightlyLoad{from: rolesDay, to: rolesDay.AddDate(0, 0, 1), entries: entries}
	for i := range n {
		id := fmt.Sprintf("R%d", i+1)
		load.records = append(load.records, nightlyRecord{
			id: id, date: "2026-11-26", kind: recordKindChat, at: rolesDay.Add(time.Duration(i) * time.Minute), key: "record:" + id,
			text: "员工：第" + id + "条" + strings.Repeat("做", size/3) + "\n",
		})
	}
	return load
}

// rolesModel 按系统提示认出角色，回各自的回复，记下每个角色的输入。
type rolesModel struct {
	plan     string
	analyze  func(user string) (string, error)
	organize string
	calls    map[string][]string
}

func (m *rolesModel) ask(_ context.Context, system, user string) (ai.Message, error) {
	if m.calls == nil {
		m.calls = map[string][]string{}
	}
	role := map[string]string{memoryNightlyPlanPrompt: "plan", memoryNightlyPrompt: "analyze", memoryNightlyOrganizePrompt: "organize"}[system]
	m.calls[role] = append(m.calls[role], user)
	reply, err := "{}", error(nil)
	switch role {
	case "plan":
		reply = m.plan
	case "analyze":
		if m.analyze != nil {
			reply, err = m.analyze(user)
		}
	case "organize":
		reply = m.organize
	}
	if reply == "" {
		reply = "{}"
	}
	return ai.Message{Role: ai.RoleAssistant, Content: reply}, err
}

func runRoles(ctx context.Context, load nightlyLoad, limits NightlyLimits, m *rolesModel) nightlyOutcome {
	return consolidateNight(ctx, load, nil, limits, m.ask, slog.New(slog.DiscardHandler))
}

func topicFile(path, content string) memoryEntry {
	return memoryEntry{Path: path, Source: SourceAuto, Durable: true, Content: content, Updated: rolesDay.AddDate(0, 0, -7)}
}

func noteFile(path, content, source string, durable bool) memoryEntry {
	return memoryEntry{Path: path, Kind: KindPractice, Source: source, Durable: durable, Content: content, Updated: rolesDay.AddDate(0, 0, -7)}
}

func jsonOf(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func entriesByPath(entries []memoryEntry) map[string]memoryEntry {
	out := make(map[string]memoryEntry, len(entries))
	for _, e := range entries {
		out[e.Path] = e
	}
	return out
}

func newNightlyPlan() nightlyPlan { return nightlyPlan{touched: map[string]memoryEntry{}} }

func growTopicModel(plan string) *rolesModel {
	long := strings.Repeat("长", 200)
	return &rolesModel{
		plan: plan,
		analyze: func(user string) (string, error) {
			if strings.Contains(user, "第R1条") {
				return `{"topics":[{"path":"topics/a.md","title":"A","entries":[{"note":"R1","text":"` + long + `"}]}]}`, nil
			}
			return "{}", nil
		},
	}
}

// 编排的分批不合规（漏条、重条、不认识的编号或主题页、空批、超上限）一律不用，改按时间顺序分批；合规的照用。
func TestCheckBatchesRejectsAnyPlanThatIsNotExactlyOnce(t *testing.T) {
	load := rolesLoad(3, 30, topicFile("topics/a.md", "# A\n"), noteFile("notes/n.md", "做法", SourceAuto, false))
	pieces := nightlyPieces(load)
	byPath := entriesByPath(load.entries)
	size := func(b nightlyBatch) int { return 100*len(b.items) + 10*len(b.topics) }
	batch := func(items []string, topics ...string) map[string]any {
		return map[string]any{"items": items, "topics": topics}
	}
	cases := []struct {
		name    string
		batches []map[string]any
		ok      bool
	}{
		{"valid", []map[string]any{batch([]string{"R1", "R3"}, "topics/a.md"), batch([]string{"R2"})}, true},
		{"missing item", []map[string]any{batch([]string{"R1", "R3"})}, false},
		{"item twice", []map[string]any{batch([]string{"R1", "R2"}), batch([]string{"R2", "R3"})}, false},
		{"unknown item", []map[string]any{batch([]string{"R1", "R2"}), batch([]string{"R3", "R9"})}, false},
		{"unknown item standing in for a missing one", []map[string]any{batch([]string{"R1", "R2"}), batch([]string{"R9"})}, false},
		{"unknown topic", []map[string]any{batch([]string{"R1", "R2"}, "topics/zz.md"), batch([]string{"R3"})}, false},
		{"note as topic", []map[string]any{batch([]string{"R1", "R2"}, "notes/n.md"), batch([]string{"R3"})}, false},
		{"topic twice", []map[string]any{batch([]string{"R1", "R2"}, "topics/a.md", "topics/a.md"), batch([]string{"R3"})}, false},
		{"empty batch", []map[string]any{batch([]string{"R1", "R2"}), batch(nil), batch([]string{"R3"})}, false},
		{"over the limit", []map[string]any{batch([]string{"R1", "R2", "R3"})}, false},
	}
	for _, c := range cases {
		var reply nightlyPlanReply
		if err := json.Unmarshal([]byte(jsonOf(map[string]any{"batches": c.batches})), &reply); err != nil {
			t.Fatal(err)
		}
		got, err := checkBatches(reply, pieces, []int{0, 1, 2}, byPath, size, 250)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok %v", c.name, err, c.ok)
		}
		if c.ok && len(got) != len(c.batches) {
			t.Errorf("%s: batches = %+v", c.name, got)
		}
	}
}

// 全部放得进一批时不调编排；放不下时调一次，编排出错按时间顺序分批，每批不超过上限、每条恰好一次。
func TestConsolidateNightCallsTheOrchestratorOnlyWhenNeeded(t *testing.T) {
	m := &rolesModel{}
	out := runRoles(t.Context(), rolesLoad(3, 30), NightlyLimits{}.orDefault(), m)
	if len(m.calls["plan"]) != 0 || len(m.calls["analyze"]) != 1 || out.batches != 1 {
		t.Fatalf("calls = %v, batches = %d, want one batch without the orchestrator", m.calls, out.batches)
	}

	m = &rolesModel{plan: "not json"}
	limits := NightlyLimits{Batch: 700, Organize: 100000, Total: 200000}
	out = runRoles(t.Context(), rolesLoad(5, 300), limits, m)
	if len(m.calls["plan"]) != 1 || out.batches < 2 || out.analyzed() != 5 {
		t.Fatalf("calls = %d plan, batches = %d, analyzed = %d", len(m.calls["plan"]), out.batches, out.analyzed())
	}
	seen := map[string]int{}
	for _, user := range m.calls["analyze"] {
		if len(user) > limits.Batch {
			t.Fatalf("a batch is %d bytes, over %d", len(user), limits.Batch)
		}
		for i := 1; i <= 5; i++ {
			if strings.Contains(user, fmt.Sprintf("=== R%d ", i)) {
				seen[fmt.Sprintf("R%d", i)]++
			}
		}
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("%s went into %d batches, want exactly one", id, n)
		}
	}
	if len(seen) != 5 {
		t.Fatalf("records per batch = %v, want all five", seen)
	}
	if !strings.Contains(m.calls["plan"][0], "R5") || strings.Contains(m.calls["plan"][0], "做做做") {
		t.Fatalf("the plan input should list items without their text: %s", m.calls["plan"][0])
	}
}

// 分析只能引用本批的编号：引用了别的批的条目整页更新都不收，只引用本批的照收。
func TestAnalysisOnlyActsOnItsOwnBatch(t *testing.T) {
	m := &rolesModel{
		plan: `{"batches":[{"items":["R1"],"topics":[]},{"items":["R2"],"topics":[]}]}`,
		analyze: func(user string) (string, error) {
			if strings.Contains(user, "第R1条") {
				return `{"topics":[{"path":"topics/a.md","title":"A","entries":[{"note":"R1","text":"第一条"},{"note":"R2","text":"第二条"}]}]}`, nil
			}
			return `{"topics":[{"path":"topics/a.md","title":"A","entries":[{"note":"R2","text":"第二条"}]}]}`, nil
		},
	}
	out := runRoles(t.Context(), rolesLoad(2, 300), NightlyLimits{Batch: 500, Organize: 100000, Total: 200000}, m)
	if len(m.calls["analyze"]) != 2 {
		t.Fatalf("analyze calls = %d", len(m.calls["analyze"]))
	}
	if len(out.plan.topics) != 1 || strings.Contains(out.plan.topics[0].content, "第一条") || strings.Count(out.plan.topics[0].content, "第二条") != 1 {
		t.Fatalf("topics = %+v, want only the update that cites its own batch", out.plan.topics)
	}
}

// 模型给新主题页起了中文名：换成合规的名字照写，同名的在别的批、下一晚都落到同一页；不在 topics/ 下的照丢。
func TestTopicNamedInChineseIsKeptUnderAValidPath(t *testing.T) {
	m := &rolesModel{
		plan: `{"batches":[{"items":["R1"],"topics":[]},{"items":["R2"],"topics":[]}]}`,
		analyze: func(user string) (string, error) {
			if strings.Contains(user, "第R1条") {
				return `{"topics":[{"path":"topics/报价规则.md","entries":[{"note":"R1","text":"第一条"}]},{"path":"别处/报价.md","title":"丢","entries":[{"note":"R1","text":"丢"}]},{"path":"topics/.md","title":"丢","entries":[{"note":"R1","text":"丢"}]}]}`, nil
			}
			return `{"topics":[{"path":"topics/报价规则.md","title":"报价","entries":[{"note":"R2","text":"第二条"}]}]}`, nil
		},
	}
	limits := NightlyLimits{Batch: 500, Organize: 100000, Total: 200000}
	out := runRoles(t.Context(), rolesLoad(2, 300), limits, m)
	if len(out.plan.topics) != 1 || len(out.plan.dropped) != 2 {
		t.Fatalf("topics = %+v, dropped = %v, want one page and two drops", out.plan.topics, out.plan.dropped)
	}
	page := out.plan.topics[0]
	if !validMemoryPath(page.path) || !strings.HasPrefix(page.content, "# 报价规则\n") || !strings.Contains(page.content, "第一条") || !strings.Contains(page.content, "第二条") {
		t.Fatalf("page = %+v, want both entries on one valid page titled by its original name", page)
	}
	next := runRoles(t.Context(), rolesLoad(2, 300, topicFile(page.path, "# 报价规则\n- 2026-11-20 前一晚\n")), NightlyLimits{Batch: 100000, Organize: 100000, Total: 400000}, m)
	if len(next.plan.topics) != 1 || next.plan.topics[0].path != page.path || !strings.Contains(next.plan.topics[0].content, "前一晚") {
		t.Fatalf("next night topics = %+v, want the same page appended", next.plan.topics)
	}
	if other := withValidTopicPath(nightlyTopicUpdate{Path: "topics/预约规则.md"}); other.Path == page.path {
		t.Fatalf("two names share the page %s", other.Path)
	}
	if kept := withValidTopicPath(nightlyTopicUpdate{Path: "topics/quote.md"}); kept.Path != "topics/quote.md" || kept.Title != "" {
		t.Fatalf("a valid page was changed: %+v", kept)
	}
}

// 同一句话记了两天，员工改口后模型逐行引用两行：两行都标已替代、新说法只记一次，不能因为第二行已经标过就丢掉整页。
func TestReplacingARuleRecordedOnSeveralDays(t *testing.T) {
	old := topicFile("topics/quote.md", "# 报价\n- 2026-11-24 抹零到十位\n- 2026-11-25 抹零到十位\n")
	replace := func(lines ...string) nightlyTopicUpdate {
		u := nightlyTopicUpdate{Path: old.Path}
		for _, line := range lines {
			u.Entries = append(u.Entries, nightlyTopicEntry{Note: "R1", Text: "抹零到个位", Replaces: line})
		}
		return u
	}
	sources := map[string]string{"R1": "2026-11-27"}
	got, err := planTopicUpdate(replace("- 2026-11-24 抹零到十位", "- 2026-11-25 抹零到十位"), old, sources)
	want := "# 报价\n- 已替代（2026-11-27）2026-11-24 抹零到十位\n- 已替代（2026-11-27）2026-11-25 抹零到十位\n- 2026-11-27 抹零到个位\n"
	if err != nil || got != want {
		t.Fatalf("got %q, %v, want %q", got, err, want)
	}
	for _, line := range []string{"- 2026-11-26 抹零到十位", "- 已替代（2026-11-20）2026-11-19 别的", "# 报价"} {
		page := old
		page.Content += "- 已替代（2026-11-20）2026-11-19 别的\n"
		if _, err := planTopicUpdate(replace("- 2026-11-24 抹零到十位", line), page, sources); err == nil {
			t.Fatalf("replacing %q was accepted", line)
		}
	}
}

// 一批失败：其余批照常处理，这一批的条目不算处理过；水位线停在它，之后处理过的记下来。
func TestFailedBatchHoldsTheWatermarkAtItsItems(t *testing.T) {
	load := rolesLoad(3, 300)
	m := &rolesModel{
		plan: `{"batches":[{"items":["R1"],"topics":[]},{"items":["R2"],"topics":[]},{"items":["R3"],"topics":[]}]}`,
		analyze: func(user string) (string, error) {
			if strings.Contains(user, "第R2条") {
				return "", fmt.Errorf("boom")
			}
			return "{}", nil
		},
	}
	out := runRoles(t.Context(), load, NightlyLimits{Batch: 500, Organize: 100000, Total: 200000}, m)
	if out.failed != 1 || out.analyzed() != 2 || !out.behind {
		t.Fatalf("failed = %d, analyzed = %d, behind = %v", out.failed, out.analyzed(), out.behind)
	}
	p := out.progress(load)
	if !p.until.Equal(load.records[1].at) || !slices.Equal(p.done, []string{"record:R3"}) || p.skips != 1 {
		t.Fatalf("progress = %+v, want until R2 with R3 done and one skip", p)
	}
}

// 一晚的上限、或离运行期限不到留给整理的时间：停在当前批，算没整理完。
func TestAnalysisStopsAtTheNightlyCapAndNearTheDeadline(t *testing.T) {
	plan := `{"batches":[{"items":["R1"],"topics":[]},{"items":["R2"],"topics":[]}]}`
	m := &rolesModel{plan: plan}
	out := runRoles(t.Context(), rolesLoad(2, 300), NightlyLimits{Batch: 500, Organize: 1000, Total: 1900}, m)
	if len(m.calls["analyze"]) != 1 || !out.behind || out.analyzed() != 1 {
		t.Fatalf("analyze calls = %d, behind = %v, analyzed = %d, want stopped after one batch", len(m.calls["analyze"]), out.behind, out.analyzed())
	}

	m = &rolesModel{plan: plan}
	ctx, cancel := context.WithTimeout(t.Context(), organizeReserve/2)
	defer cancel()
	out = runRoles(ctx, rolesLoad(2, 300), NightlyLimits{Batch: 500, Organize: 100000, Total: 200000}, m)
	if len(m.calls["analyze"]) != 0 || !out.behind {
		t.Fatalf("analyze calls = %d, behind = %v, want stopped near the deadline", len(m.calls["analyze"]), out.behind)
	}
}

// 编排或分析遇到当天花费用完：不再往下调；编排就用完时这一晚什么都不做。
func TestRolesStopWhenTheDailySpendIsUsedUp(t *testing.T) {
	quota := &ai.DailyLimitError{LimitYuan: 10}
	m := &rolesModel{}
	ask := func(ctx context.Context, system, user string) (ai.Message, error) {
		if system == memoryNightlyPlanPrompt {
			return ai.Message{}, quota
		}
		return m.ask(ctx, system, user)
	}
	out := consolidateNight(t.Context(), rolesLoad(3, 300), nil, NightlyLimits{Batch: 500, Organize: 100000, Total: 200000}, ask, slog.New(slog.DiscardHandler))
	if out.quota == nil || len(m.calls["analyze"])+len(m.calls["organize"]) != 0 {
		t.Fatalf("quota = %v, calls = %v", out.quota, m.calls)
	}

	// 分析到第二批才用完：第一批的结果照留，不再调整理（它必然也超额）。
	m = &rolesModel{
		plan: `{"batches":[{"items":["R1"],"topics":[]},{"items":["R2"],"topics":[]}]}`,
		analyze: func(user string) (string, error) {
			if strings.Contains(user, "第R2条") {
				return "", quota
			}
			return "{}", nil
		},
	}
	out = runRoles(t.Context(), rolesLoad(2, 300), NightlyLimits{Batch: 500, Organize: 100000, Total: 200000}, m)
	if out.quota == nil || out.analyzed() != 1 || len(m.calls["organize"]) != 0 {
		t.Fatalf("quota = %v, analyzed = %d, organize calls = %d, want no organize after the spend ran out", out.quota, out.analyzed(), len(m.calls["organize"]))
	}
}

// 整理正常跑完、主题页仍超上限：这一晚新开的页不写，日志和运行摘要里都说清楚。
func TestTopicCapIsReportedWhenOrganizingSucceeds(t *testing.T) {
	var topics []memoryEntry
	for i := range MaxTopicPages {
		path := fmt.Sprintf("topics/t%d.md", i)
		topics = append(topics, topicFile(path, "# T\n"))
	}
	m := &rolesModel{
		analyze: func(string) (string, error) {
			return `{"topics":[{"path":"topics/new.md","title":"新","entries":[{"note":"R1","text":"新做法"}]}]}`, nil
		},
		organize: `{"remove":[]}`,
	}
	var logs strings.Builder
	out := consolidateNight(t.Context(), rolesLoad(1, 30, topics...), nil, NightlyLimits{}.orDefault(), m.ask, slog.New(slog.NewTextHandler(&logs, nil)))
	if len(m.calls["organize"]) != 1 || len(out.plan.topics) != 0 {
		t.Fatalf("organize calls = %d, topics = %+v", len(m.calls["organize"]), out.plan.topics)
	}
	if !slices.ContainsFunc(out.notes, func(n string) bool { return strings.Contains(n, "新开的 1 份没写") }) ||
		!strings.Contains(logs.String(), "dropped new topic pages, over the page limit") {
		t.Fatalf("notes = %v, logs = %s", out.notes, logs.String())
	}
}

// 主题页份数超上限：这一晚新开的页整页不写，已有的照写。
func TestEnforceTopicCapDropsOnlyNewPages(t *testing.T) {
	byPath := map[string]memoryEntry{}
	for i := range MaxTopicPages {
		path := fmt.Sprintf("topics/t%d.md", i)
		byPath[path] = topicFile(path, "# T\n")
	}
	plan := nightlyPlan{touched: map[string]memoryEntry{}}
	plan.writeTopic("topics/t0.md", "# T\n- 新条目\n", byPath)
	if dropped := enforceTopicCap(&plan, byPath); dropped != nil {
		t.Fatalf("dropped %v at the cap", dropped)
	}
	plan.writeTopic("topics/new.md", "# 新\n", byPath)
	if dropped := enforceTopicCap(&plan, byPath); !slices.Equal(dropped, []string{"topics/new.md"}) || len(plan.topics) != 1 || len(plan.absent) != 0 {
		t.Fatalf("dropped = %v, plan = %+v", dropped, plan)
	}
	plan.deleteTopic("topics/t1.md", byPath)
	plan.writeTopic("topics/new.md", "# 新\n", byPath)
	if dropped := enforceTopicCap(&plan, byPath); dropped != nil {
		t.Fatalf("dropped %v with a page merged away", dropped)
	}
}

// 合并主题页：至少两份、into 在其中且整理前就有；人手写的、core.md 引用的不能被并掉；标题只能一行。
func TestPlanTopicMergeRejections(t *testing.T) {
	byPath := map[string]memoryEntry{
		"topics/a.md":      topicFile("topics/a.md", "# A\n- 2026-11-20 甲\n"),
		"topics/b.md":      topicFile("topics/b.md", "# B\n- 2026-11-20 乙\n- 2026-11-20 甲\n"),
		"topics/manual.md": {Path: "topics/manual.md", Source: SourceManual, Content: "# M\n- 丙\n"},
		"topics/core.md":   topicFile("topics/core.md", "# C\n- 丁\n"),
	}
	core := map[string]bool{"topics/core.md": true}
	cases := []struct {
		name string
		m    nightlyTopicMerge
		ok   bool
	}{
		{"valid", nightlyTopicMerge{From: []string{"topics/a.md", "topics/b.md"}, Into: "topics/a.md", Title: "甲乙"}, true},
		{"one page", nightlyTopicMerge{From: []string{"topics/a.md"}, Into: "topics/a.md"}, false},
		{"into not among from", nightlyTopicMerge{From: []string{"topics/a.md", "topics/b.md"}, Into: "topics/core.md"}, false},
		{"page twice", nightlyTopicMerge{From: []string{"topics/a.md", "topics/a.md"}, Into: "topics/a.md"}, false},
		{"unknown page", nightlyTopicMerge{From: []string{"topics/a.md", "topics/zz.md"}, Into: "topics/a.md"}, false},
		{"hand-written page", nightlyTopicMerge{From: []string{"topics/a.md", "topics/manual.md"}, Into: "topics/a.md"}, false},
		{"core.md page merged away", nightlyTopicMerge{From: []string{"topics/a.md", "topics/core.md"}, Into: "topics/a.md"}, false},
		{"core.md page kept as into", nightlyTopicMerge{From: []string{"topics/a.md", "topics/core.md"}, Into: "topics/core.md"}, true},
		{"multi-line title", nightlyTopicMerge{From: []string{"topics/a.md", "topics/b.md"}, Into: "topics/a.md", Title: "甲\n乙"}, false},
	}
	for _, c := range cases {
		plan := nightlyPlan{touched: map[string]memoryEntry{}}
		err := planTopicMerge(c.m, byPath, core, &plan)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok %v", c.name, err, c.ok)
		}
		if !c.ok && (len(plan.topics) != 0 || len(plan.topicDeleted) != 0) {
			t.Errorf("%s: a rejected merge changed the plan: %+v", c.name, plan)
		}
	}
	plan := nightlyPlan{touched: map[string]memoryEntry{}}
	if err := planTopicMerge(cases[0].m, byPath, core, &plan); err != nil {
		t.Fatal(err)
	}
	if want := "# 甲乙\n- 2026-11-20 甲\n- 2026-11-20 乙\n"; len(plan.topics) != 1 || plan.topics[0].content != want || !slices.Equal(plan.topicDeleted, []string{"topics/b.md"}) {
		t.Fatalf("plan = %+v, want b's lines appended to a without duplicates and b deleted", plan)
	}
	newPage := map[string]memoryEntry{"topics/b.md": byPath["topics/b.md"]}
	plan = nightlyPlan{touched: map[string]memoryEntry{}}
	plan.writeTopic("topics/new.md", "# 新\n- 甲\n", newPage)
	if err := planTopicMerge(nightlyTopicMerge{From: []string{"topics/new.md", "topics/b.md"}, Into: "topics/new.md"}, newPage, nil, &plan); err == nil {
		t.Fatal("merged into a page opened tonight")
	}
}

// 删已吸收的笔记：只删非人手写、非 durable、今晚没动过、处理过、有主题页引用的 notes/。
func TestAbsorbedNotesNeedACitingTopicAndAreNeverProtectedOnes(t *testing.T) {
	cited := "# 报价\n"
	notes := []memoryEntry{
		noteFile("notes/ok.md", "甲", SourceAuto, false),
		noteFile("notes/chat.md", "乙", SourceChat, false),
		noteFile("notes/durable.md", "丙", SourceAuto, true),
		noteFile("notes/manual.md", "丁", SourceManual, false),
		noteFile("notes/uncited.md", "戊", SourceAuto, false),
		noteFile("notes/pending.md", "己", SourceAuto, false),
		noteFile("notes/corrected.md", "庚", SourceAuto, false),
		noteFile("notes/merged.md", "壬", SourceAuto, false),
		noteFile("notes/merged-into.md", "癸", SourceAuto, false),
		noteFile("notes/deleted.md", "子", SourceAuto, false),
		noteFile("notes/old-cited.md", "寅", SourceAuto, false),
		{Path: "progress/p.md", Kind: KindProgress, Source: SourceAuto, Content: "辛", Updated: rolesDay},
	}
	for _, n := range notes {
		if n.Path != "notes/uncited.md" {
			cited += "- 2026-11-20 条目" + topicSourceSuffix(n.Path) + "\n"
		}
	}
	load := nightlyLoad{entries: append(notes, topicFile("topics/quote.md", cited))}
	byPath := entriesByPath(load.entries)
	plan := newNightlyPlan()
	plan.corrected = []nightlyCorrection{{path: "notes/corrected.md", content: "庚二"}}
	plan.merges = []nightlyMerge{{from: []string{"notes/merged.md", "notes/merged-into.md"}, into: consolidatedFile{Path: "notes/merged-into.md"}}}
	plan.deleted = []string{"notes/deleted.md"}
	// chat.md 没分析过、但这一晚在主题页里新增了引用；old-cited.md 只有旧引用、这一晚也没分析；其余都是这一晚分析过的，各自只被自己的规则挡下。
	plan.topics = []nightlyTopicWrite{{path: "topics/quote.md", content: cited + "- 2026-11-27 新条目" + topicSourceSuffix("notes/chat.md") + "\n"}}
	plan.touched["topics/quote.md"] = byPath["topics/quote.md"]
	var reply nightlyOrganizeReply
	reply.Absorbed = []string{"notes/ok.md", "notes/chat.md", "notes/durable.md", "notes/manual.md", "notes/uncited.md", "notes/pending.md", "notes/corrected.md", "notes/merged.md", "notes/merged-into.md", "notes/deleted.md", "progress/p.md", "notes/missing.md", "notes/old-cited.md"}
	var dropped []string
	analyzed := map[string]string{}
	for _, name := range []string{"ok", "durable", "manual", "uncited", "pending", "corrected", "merged", "merged-into", "deleted"} {
		analyzed["notes/"+name+".md"] = "2026-11-26"
	}
	planOrganize(reply, load, byPath, analyzed, map[string]bool{"notes/pending.md": true}, &plan, func(format string, args ...any) {
		dropped = append(dropped, fmt.Sprintf(format, args...))
	})
	if want := []string{"notes/ok.md", "notes/chat.md"}; !slices.Equal(plan.absorbed, want) {
		t.Fatalf("absorbed = %v, want %v (dropped %v)", plan.absorbed, want, dropped)
	}
	if len(dropped) != 11 {
		t.Fatalf("dropped = %v, want the other 11", dropped)
	}
}

// 合并的来源不能是这一晚还没处理完的笔记：它的内容还没核对，合并会把没核对的并进别的文件、删掉原文件。
func TestMergeNeverTakesANoteThatIsNotProcessedYet(t *testing.T) {
	load := nightlyLoad{entries: []memoryEntry{
		noteFile("notes/a.md", "甲", SourceAuto, false), noteFile("notes/b.md", "乙", SourceAuto, false),
		noteFile("notes/c.md", "丙", SourceAuto, false), noteFile("notes/d.md", "丁", SourceAuto, false),
	}}
	byPath := entriesByPath(load.entries)
	merge := func(from []string, into string) struct {
		From []string         `json:"from"`
		Into consolidatedFile `json:"into"`
	} {
		return struct {
			From []string         `json:"from"`
			Into consolidatedFile `json:"into"`
		}{from, consolidatedFile{Path: into, Kind: KindPractice, Content: "合并后"}}
	}
	var reply nightlyOrganizeReply
	reply.Merge = append(reply.Merge, merge([]string{"notes/a.md", "notes/b.md"}, "notes/ab.md"), merge([]string{"notes/c.md", "notes/d.md"}, "notes/cd.md"))
	plan := newNightlyPlan()
	var dropped []string
	planOrganize(reply, load, byPath, nil, map[string]bool{"notes/a.md": true}, &plan, func(format string, args ...any) {
		dropped = append(dropped, fmt.Sprintf(format, args...))
	})
	if len(plan.merges) != 1 || plan.merges[0].into.Path != "notes/cd.md" || len(dropped) != 1 {
		t.Fatalf("merges = %+v, dropped = %v, want only the merge without the unprocessed note", plan.merges, dropped)
	}
}

// 处理进度：全做完推到窗口末尾并清零连续晚数；因上限没做完加一；只是失败不加。
func TestNightlyProgress(t *testing.T) {
	load := rolesLoad(3, 30)
	load.skips = 1
	load.skipped = []nightlyItem{{key: "record:old-before", at: rolesDay.Add(-time.Hour)}, {key: "record:old-after", at: rolesDay.Add(90 * time.Second)}, {key: "record:aaa-after", at: rolesDay.Add(3 * time.Minute)}}
	out := nightlyOutcome{pieces: nightlyPieces(load), processed: map[string]bool{"record:R1": true, "record:R2": true, "record:R3": true}}
	if p := out.progress(load); !p.until.Equal(load.to) || p.skips != 0 || len(p.done) != 0 {
		t.Fatalf("all done: %+v", p)
	}
	out.processed = map[string]bool{"record:R1": true, "record:R3": true}
	out.behind = true
	p := out.progress(load)
	if !p.until.Equal(load.records[1].at) || p.skips != 2 || !slices.Equal(p.done, []string{"record:R3", "record:aaa-after", "record:old-after"}) {
		t.Fatalf("behind: %+v, want the done keys sorted", p)
	}
	// 没处理的有两条：水位线停在其中最早的，它之后处理过的（含中间那条）都记下来。
	out.processed = map[string]bool{"record:R2": true}
	p = out.progress(load)
	if !p.until.Equal(load.records[0].at) || !slices.Equal(p.done, []string{"record:R2", "record:aaa-after", "record:old-after"}) {
		t.Fatalf("two pending: %+v, want until R1 with everything after it done", p)
	}
	out.processed = map[string]bool{"record:R1": true, "record:R3": true}
	out.behind = false
	if p := out.progress(load); p.skips != 1 {
		t.Fatalf("only the spend ran out: skips = %d, want unchanged", p.skips)
	}
}

// 某一批分析失败、整理失败（模型出错、超时、回复解不出）都算这一晚没整理完，连续晚数加一；只是花费用完不算。
func TestAFailedBatchOrAFailedOrganizeCountsTheNightAsNotFinished(t *testing.T) {
	load := rolesLoad(2, 30)
	load.skips = 1
	limits := NightlyLimits{Batch: 5000, Organize: 100000, Total: 400000}
	cases := []struct {
		name   string
		model  *rolesModel
		behind bool
	}{
		{"all good", &rolesModel{}, false},
		{"a batch fails", &rolesModel{analyze: func(string) (string, error) { return "", errors.New("boom") }}, true},
		{"a batch reply is not json", &rolesModel{analyze: func(string) (string, error) { return "not json", nil }}, true},
		{"organizing fails", &rolesModel{organize: "not json"}, true},
	}
	for _, c := range cases {
		out := runRoles(t.Context(), load, limits, c.model)
		if out.behind != c.behind {
			t.Errorf("%s: behind = %v, want %v", c.name, out.behind, c.behind)
		}
		if got := out.progress(load).skips; c.behind && got != 2 {
			t.Errorf("%s: skips = %d, want 2", c.name, got)
		}
	}
	spent := func(context.Context, string, string) (ai.Message, error) {
		return ai.Message{}, &ai.DailyLimitError{LimitYuan: 1}
	}
	if out := consolidateNight(t.Context(), load, nil, limits, spent, slog.New(slog.DiscardHandler)); out.behind {
		t.Fatal("an exhausted daily spend must not count as not finished")
	}
}

// 编排把批倒着排：一晚的上限只够一批时，先分析最早那条所在的批，水位线才推得远。
func TestAnalysisRunsTheBatchWithTheEarliestItemFirst(t *testing.T) {
	m := &rolesModel{plan: `{"batches":[{"items":["R2"],"topics":[]},{"items":["R1"],"topics":[]}]}`}
	out := runRoles(t.Context(), rolesLoad(2, 300), NightlyLimits{Batch: 500, Organize: 1000, Total: 1900}, m)
	if len(m.calls["analyze"]) != 1 || !strings.Contains(m.calls["analyze"][0], "第R1条") || !out.processed["record:R1"] || out.processed["record:R2"] {
		t.Fatalf("analyze calls = %d, processed = %v, want only R1 analyzed under the cap", len(m.calls["analyze"]), out.processed)
	}
}

// 单条自己就超过每批上限：它留到下次、算没整理完，水位线停在它，其余的照常分析。
func TestAnItemOverTheBatchLimitWaitsForTheNextNight(t *testing.T) {
	load := rolesLoad(3, 30)
	load.records[1].text = "员工：第R2条" + strings.Repeat("做", 3000) + "\n"
	m := &rolesModel{}
	out := runRoles(t.Context(), load, NightlyLimits{Batch: 1000, Organize: 100000, Total: 200000}, m)
	for _, user := range m.calls["analyze"] {
		if strings.Contains(user, "第R2条") {
			t.Fatalf("the oversized item was sent: %d bytes", len(user))
		}
	}
	if out.analyzed() != 2 || out.processed["record:R2"] || !out.behind || !strings.Contains(strings.Join(out.notes, ";"), "R2") {
		t.Fatalf("analyzed = %d, behind = %v, notes = %v", out.analyzed(), out.behind, out.notes)
	}
	if p := out.progress(load); !p.until.Equal(load.records[1].at) || p.skips != 1 {
		t.Fatalf("progress = %+v, want the watermark at the oversized item and a night behind", p)
	}
}

// 前一批往主题页追加了条目，后一批带上它的全文就超过每批上限：这一批只给主题页清单，不给全文。
func TestAnalysisDropsTopicTextWhenAnEarlierBatchGrewItOverTheLimit(t *testing.T) {
	m := growTopicModel(`{"batches":[{"items":["R1"],"topics":["topics/a.md"]},{"items":["R2"],"topics":["topics/a.md"]}]}`)
	limits := NightlyLimits{Batch: 700, Organize: 100000, Total: 400000}
	runRoles(t.Context(), rolesLoad(2, 300, topicFile("topics/a.md", "# A\n")), limits, m)
	if len(m.calls["analyze"]) != 2 {
		t.Fatalf("analyze calls = %d, plan calls = %d", len(m.calls["analyze"]), len(m.calls["plan"]))
	}
	first, second := m.calls["analyze"][0], m.calls["analyze"][1]
	if !strings.Contains(first, "=== topics/a.md") {
		t.Fatalf("the first batch should carry the topic text: %s", first)
	}
	if strings.Contains(second, "=== topics/a.md") || !strings.Contains(second, "topics/a.md A") || len(second) > limits.Batch {
		t.Fatalf("the second batch is %d bytes, want the topic listed without its text under %d: %s", len(second), limits.Batch, second)
	}
}

// 一批相关的主题页放不下：一页一页往里带，放不下的那一页不带、其余照带，按执行到这一批时的实际大小算。
func TestAnalysisKeepsEachRelatedTopicPageThatStillFits(t *testing.T) {
	m := growTopicModel(`{"batches":[{"items":["R1"],"topics":["topics/a.md","topics/b.md","topics/c.md"]},{"items":["R2"],"topics":["topics/a.md","topics/b.md","topics/c.md"]}]}`)
	limits := NightlyLimits{Batch: 760, Organize: 100000, Total: 400000}
	load := rolesLoad(2, 300, topicFile("topics/a.md", "# A\n"), topicFile("topics/b.md", "# B\n- 2026-11-20 小页\n"), topicFile("topics/c.md", "# C\n- 2026-11-20 又一个小页\n"))
	runRoles(t.Context(), load, limits, m)
	if len(m.calls["analyze"]) != 2 {
		t.Fatalf("analyze calls = %d, plan calls = %d", len(m.calls["analyze"]), len(m.calls["plan"]))
	}
	second := m.calls["analyze"][1]
	if strings.Contains(second, "=== topics/a.md") || !strings.Contains(second, "=== topics/b.md") || !strings.Contains(second, "=== topics/c.md") || len(second) > limits.Batch {
		t.Fatalf("the second batch is %d bytes, want the grown page a left out and the small pages b and c kept under %d: %s", len(second), limits.Batch, second)
	}
}

// 整理的输入超过上限：先舍掉最旧的其他记忆，舍光了仍超就今晚不整理、算没整理完。
func TestOrganizeDropsTheOldestMemoriesThenSkipsTheNight(t *testing.T) {
	var others []memoryEntry
	for i, name := range []string{"o1", "o2", "o3"} {
		e := noteFile("notes/"+name+".md", "内容"+name+strings.Repeat("做", 50), SourceAuto, false)
		e.Updated = rolesDay.AddDate(0, 0, -10+i)
		others = append(others, e)
	}
	limits := NightlyLimits{Batch: 5000, Organize: 100000, Total: 400000}
	full := &rolesModel{}
	runRoles(t.Context(), rolesLoad(1, 30, others...), limits, full)
	if len(full.calls["organize"]) != 1 {
		t.Fatalf("organize calls = %d", len(full.calls["organize"]))
	}

	limits.Organize = len(full.calls["organize"][0]) - 1
	m := &rolesModel{}
	out := runRoles(t.Context(), rolesLoad(1, 30, others...), limits, m)
	if len(m.calls["organize"]) != 1 || strings.Contains(m.calls["organize"][0], "内容o1") || !strings.Contains(m.calls["organize"][0], "内容o2") || !strings.Contains(m.calls["organize"][0], "内容o3") {
		t.Fatalf("organize calls = %v, want the oldest memory left out and the rest kept", m.calls["organize"])
	}
	if !out.organized || out.behind || !strings.Contains(strings.Join(out.notes, ";"), "舍掉最旧") {
		t.Fatalf("organized = %v, behind = %v, notes = %v", out.organized, out.behind, out.notes)
	}

	limits.Organize = 100
	m = &rolesModel{}
	out = runRoles(t.Context(), rolesLoad(1, 30, others...), limits, m)
	if len(m.calls["organize"]) != 0 || out.organized || !out.behind || out.analyzed() != 1 {
		t.Fatalf("organize calls = %d, organized = %v, behind = %v, analyzed = %d, want the analysis kept and organizing skipped",
			len(m.calls["organize"]), out.organized, out.behind, out.analyzed())
	}
}

// 分析的改正和删除只落在本批附了调用过程的笔记上：没附调用过程的、不在本批的、同一份改两次的都丢掉。
func TestAnalysisCorrectsOnlyNotesUnderVerification(t *testing.T) {
	byPath := map[string]memoryEntry{}
	for _, path := range []string{"notes/v.md", "notes/u.md", "notes/other.md"} {
		byPath[path] = noteFile(path, "旧", SourceAuto, false)
	}
	batch := []nightlyPiece{{id: "notes/v.md", note: true, verify: true}, {id: "notes/u.md", note: true}}
	var parsed nightlyReply
	reply := map[string]any{"corrections": []map[string]string{
		{"path": "notes/v.md", "action": "correct", "content": "新"},
		{"path": "notes/u.md", "action": "delete"},
		{"path": "notes/other.md", "action": "delete"},
		{"path": "notes/v.md", "action": "delete"},
	}}
	if err := json.Unmarshal([]byte(jsonOf(reply)), &parsed); err != nil {
		t.Fatal(err)
	}
	plan := nightlyPlan{touched: map[string]memoryEntry{}}
	var dropped []string
	planAnalysis(parsed, batch, byPath, &plan, func(format string, args ...any) { dropped = append(dropped, fmt.Sprintf(format, args...)) })
	if len(plan.corrected) != 1 || plan.corrected[0].path != "notes/v.md" || len(plan.deleted) != 0 || len(dropped) != 3 {
		t.Fatalf("plan = %+v, dropped = %v, want only the first correction of the verified note", plan, dropped)
	}
}

// 提升不能引用今晚被并掉的主题页，哪怕它的条目够三个营业日。
func TestPromotionNeverCitesATopicMergedAwayTonight(t *testing.T) {
	const content = "# 报价\n- 2026-11-24 抹零\n- 2026-11-25 抹零\n- 2026-11-26 抹零\n"
	byPath := map[string]memoryEntry{"topics/q.md": topicFile("topics/q.md", content)}
	promote := []nightlyPromotion{{Rule: "报价抹零", Topic: "topics/q.md", Entries: []string{"- 2026-11-24 抹零", "- 2026-11-25 抹零", "- 2026-11-26 抹零"}}}
	run := func(mergedAway bool) (nightlyPlan, int) {
		plan := nightlyPlan{touched: map[string]memoryEntry{}}
		if mergedAway {
			plan.topicDeleted = []string{"topics/q.md"}
		}
		dropped := 0
		planCore(promote, nil, memoryEntry{}, byPath, nil, &plan, func(string, ...any) { dropped++ })
		return plan, dropped
	}
	if plan, dropped := run(false); plan.core == nil || plan.core.Promoted != 1 || dropped != 0 {
		t.Fatalf("control: core = %+v, dropped = %d, want the promotion accepted", plan.core, dropped)
	}
	if plan, dropped := run(true); plan.core != nil || dropped != 1 {
		t.Fatalf("core = %+v, dropped = %d, want the promotion from a merged-away topic dropped", plan.core, dropped)
	}
}

// 两份主题页各自不超过大小上限、合起来超过，或合并后带手机号：整个合并放弃。
func TestPlanTopicMergeRejectsAnUnusableResult(t *testing.T) {
	big := func(title, mark string) string {
		var s strings.Builder
		s.WriteString("# " + title + "\n")
		for i := 0; s.Len() < MaxMemoryFileBytes*6/10; i++ {
			fmt.Fprintf(&s, "- 2026-11-20 %s第%d条%s\n", mark, i, strings.Repeat("做", 30))
		}
		return s.String()
	}
	byPath := map[string]memoryEntry{
		"topics/a.md": topicFile("topics/a.md", big("A", "甲")),
		"topics/b.md": topicFile("topics/b.md", big("B", "乙")),
		"topics/p.md": topicFile("topics/p.md", "# P\n- 2026-11-20 打电话 13812345678\n"),
		"topics/c.md": topicFile("topics/c.md", "# C\n- 2026-11-20 小事\n"),
	}
	for _, m := range []nightlyTopicMerge{
		{From: []string{"topics/a.md", "topics/b.md"}, Into: "topics/a.md"},
		{From: []string{"topics/c.md", "topics/p.md"}, Into: "topics/c.md"},
	} {
		plan := nightlyPlan{touched: map[string]memoryEntry{}}
		if err := planTopicMerge(m, byPath, nil, &plan); err == nil || len(plan.topics) != 0 || len(plan.topicDeleted) != 0 {
			t.Errorf("merge %v: err = %v, plan = %+v, want it rejected without touching the plan", m.From, err, plan)
		}
	}
}

// 整理员的提示词写明主题页份数上限，和代码里的一致；分析员不提：清单满了它会不敢开新页，把不相干的事写进别的页或干脆不写。
func TestPromptsStateTheTopicPageLimit(t *testing.T) {
	want := "主题页最多 10 份" // 产品规定的份数；提示里的数字取自 MaxTopicPages，两边一起核对
	if !strings.Contains(memoryNightlyOrganizePrompt, want) {
		t.Errorf("the organize prompt does not say %q", want)
	}
	if strings.Contains(memoryNightlyPrompt, "主题页最多") {
		t.Error("the analyze prompt mentions the page limit")
	}
}

// 已有主题页超过份数上限、全文又超过整理的输入上限：不能一直因为放不下而跳过整理，改成只给标题和字数，让整理把份数并下来。
func TestOrganizeListsTitlesWhenTheTopicPagesAreTooBigAndMergesThemDown(t *testing.T) {
	var topics []memoryEntry
	for i := 1; i <= MaxTopicPages+2; i++ {
		var body strings.Builder
		fmt.Fprintf(&body, "# 主题%02d\n", i)
		for j := 1; j <= 40+i*8; j++ {
			fmt.Fprintf(&body, "- 2026-11-20 第%d页第%d条做法。\n", i, j)
		}
		topics = append(topics, topicFile(fmt.Sprintf("topics/t%02d.md", i), body.String()))
	}
	limits := NightlyLimits{Batch: 5000, Organize: 100000, Total: 400000}
	full := &rolesModel{}
	runRoles(t.Context(), rolesLoad(1, 30, topics...), limits, full)
	fullSize := len(full.calls["organize"][0])

	limits.Organize = fullSize / 2
	m := &rolesModel{organize: `{"topic_merges":[{"from":["topics/t01.md","topics/t02.md"],"into":"topics/t01.md"},{"from":["topics/t03.md","topics/t04.md"],"into":"topics/t03.md"}]}`}
	out := runRoles(t.Context(), rolesLoad(1, 30, topics...), limits, m)
	if len(m.calls["organize"]) != 1 || len(m.calls["organize"][0]) > limits.Organize {
		t.Fatalf("organize calls = %d, want one call under %d bytes", len(m.calls["organize"]), limits.Organize)
	}
	sent := m.calls["organize"][0]
	for i := 1; i <= MaxTopicPages+2; i++ {
		if !strings.Contains(sent, fmt.Sprintf("主题%02d", i)) {
			t.Fatalf("topic page %d is not even listed: %s", i, sent)
		}
	}
	if !strings.Contains(sent, "=== topics/t12.md（正文略") || !strings.Contains(sent, "第1页第1条做法") {
		t.Fatalf("want the largest page without text and the smallest page with it: %s", sent)
	}
	if !strings.Contains(sent, "正文略") || !strings.Contains(sent, "topic_merges") {
		t.Fatalf("the input does not say which pages come without text and to merge first: %s", sent)
	}
	if !out.organized || out.behind {
		t.Fatalf("organized = %v, behind = %v, want the night finished", out.organized, out.behind)
	}
	if got := len(out.plan.topicPaths(entriesByPath(topics))); got != MaxTopicPages {
		t.Fatalf("topic pages after the night = %d, want %d", got, MaxTopicPages)
	}
}
