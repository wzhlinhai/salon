package storeai_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 夜间整理分成编排、分析、整理三个角色（#646）：一天的记录多到一次放不下就分批全部整理，不再跳过；
// 某一批失败只留下这一批到下一晚，一晚的上限到了停在当前批；主题页份数有上限，已经写进主题页的笔记删掉。

var recordIDPattern = regexp.MustCompile(`=== (R\d+) `)

// batchRecordIDs 返回一次分析输入里的记录编号。
func batchRecordIDs(user string) []string {
	var ids []string
	for _, m := range recordIDPattern.FindAllStringSubmatch(user, -1) {
		ids = append(ids, m[1])
	}
	return ids
}

// addDayRecords 在 11-27 白天每隔一分钟加一轮员工对话，返回每轮员工说的话（第 i 轮就是 R(i+1)）。
// 一轮记一句话，约 size 字节（一行最多 500 字，size 不要超过 1400）。
func (e *nightlyEnv) addDayRecords(t *testing.T, n, size int) []string {
	t.Helper()
	const phrase = "报价抹零到十位。"
	var words []string
	for i := range n {
		w := fmt.Sprintf("第%02d条做法：", i+1) + strings.Repeat(phrase, size/len(phrase))
		words = append(words, w)
		e.addTraceAt(t, e.staffID, uuid.New(), correctionTrace(w, "好的"), e.day.Add(time.Duration(i)*time.Minute))
	}
	return words
}

func (e *nightlyEnv) nightlySkips(t *testing.T) (int, []string) {
	t.Helper()
	var skips int
	var done []string
	if err := e.shop.Pool.QueryRow(t.Context(), `SELECT memory_nightly_skips, memory_consolidated_done FROM ai_inboxes WHERE id = $1`, e.inbox.ID).Scan(&skips, &done); err != nil {
		t.Fatal(err)
	}
	return skips, done
}

var dayRecordPattern = regexp.MustCompile(`第(\d\d)条做法`)

// topicPerBatch 让每一批分析都往 topics/day.md 写一条条目：引用本批第一条记录，写明它是第几条做法（记录编号每晚重排，条目里用做法的序号）。
func topicPerBatch(user string) (string, error) {
	ids := batchRecordIDs(user)
	if len(ids) == 0 {
		return "", nil
	}
	nth := dayRecordPattern.FindStringSubmatch(user)[1]
	return nightlyTopics(topicUpdate("topics/day.md", "当天", topicEntry(ids[0], "第"+nth+"条那一批的做法"))), nil
}

// 一天的记录合计超过每批 64000 字节：分成几批全部整理，每批不超过上限、每条记录恰好在一批里，水位线推到窗口末尾。
// 编排回了空的分批，按时间顺序分批兜底并记日志。
func TestNightlyConsolidatesADayOverTheBatchLimitInBatches(t *testing.T) {
	env := newNightlyEnv(t)
	words := env.addDayRecords(t, 50, 1350)
	total := 0
	for _, w := range words {
		total += len(w)
	}
	if total <= storeai.MaxNightlyBatchBytesForTest {
		t.Fatalf("records add up to %d bytes, want over the batch limit %d", total, storeai.MaxNightlyBatchBytesForTest)
	}
	env.mc.nightlyFor = topicPerBatch
	env.runNight(t)

	if env.mc.count("nightly_plan") != 1 {
		t.Fatalf("plan calls = %d, want 1", env.mc.count("nightly_plan"))
	}
	if !strings.Contains(env.logs.String(), "batching by time") {
		t.Fatalf("the rejected plan is not in the logs: %s", env.logs.String())
	}
	batches := env.mc.users["nightly"]
	if len(batches) < 2 {
		t.Fatalf("nightly batches = %d, want the day split", len(batches))
	}
	seen := map[string]int{}
	for _, user := range batches {
		if len(user) > storeai.MaxNightlyBatchBytesForTest {
			t.Fatalf("a batch is %d bytes, over the limit %d", len(user), storeai.MaxNightlyBatchBytesForTest)
		}
		for _, id := range batchRecordIDs(user) {
			seen[id]++
		}
	}
	for i := range words {
		if id := fmt.Sprintf("R%d", i+1); seen[id] != 1 {
			t.Fatalf("%s is in %d batches, want exactly 1: %v", id, seen[id], seen)
		}
	}
	got := env.file(t, env.inbox.ID, "topics/day.md")
	if n := strings.Count(got.content, "\n- "); n != len(batches) {
		t.Fatalf("topic = %q, want one entry per batch (%d)", got.content, len(batches))
	}
	if env.mc.count("organize") != 1 {
		t.Fatalf("organize calls = %d, want 1 after all batches", env.mc.count("organize"))
	}
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(at("2026-11-28", 3, 0)) {
		t.Fatalf("watermark = %v, want 11-28 03:00", until)
	}
	if skips, done := env.nightlySkips(t); skips != 0 || len(done) != 0 {
		t.Fatalf("skips = %d, done = %v, want a caught-up inbox", skips, done)
	}
}

// 编排给的分批照用：R1 和 R3 一批、R2 一批。
func TestNightlyFollowsTheOrchestratorsBatches(t *testing.T) {
	env := newNightlyEnv(t)
	storeai.SetNightlyLimitsForTest(env.runner, 1000, 50000, 100000)
	env.addDayRecords(t, 3, 300)
	env.mc.plan = `{"batches":[{"items":["R1","R3"],"topics":[]},{"items":["R2"],"topics":[]}]}`
	env.runNight(t)

	var got [][]string
	for _, user := range env.mc.users["nightly"] {
		got = append(got, batchRecordIDs(user))
	}
	want := [][]string{{"R1", "R3"}, {"R2"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("batches = %v, want %v", got, want)
	}
	if !strings.Contains(env.mc.lastUser("nightly_plan"), "R2") || strings.Contains(env.mc.lastUser("nightly_plan"), "报价抹零") {
		t.Fatalf("the plan input should list the items without their text: %s", env.mc.lastUser("nightly_plan"))
	}
}

// 中间一批分析失败：处理完的两批照常落盘，失败那一批的记录不推进水位线；下一晚只重做那一批。
func TestNightlyFailedBatchStaysForTheNextNightAlone(t *testing.T) {
	env := newNightlyEnv(t)
	storeai.SetNightlyLimitsForTest(env.runner, 1000, 50000, 100000)
	env.addDayRecords(t, 3, 300)
	env.mc.plan = `{"batches":[{"items":["R1"],"topics":[]},{"items":["R2"],"topics":[]},{"items":["R3"],"topics":[]}]}`
	env.mc.nightlyFor = func(user string) (string, error) {
		if strings.Contains(user, "第02条做法") {
			return "", errors.New("boom")
		}
		return topicPerBatch(user)
	}
	env.runNight(t)

	events := nightlyEventsOf(t, env.shop, env.inbox.ID)
	if len(events) != 1 || events[0].Status != "done" {
		t.Fatalf("events = %+v, want the night done with one batch left", events)
	}
	if !strings.Contains(env.logs.String(), "its items stay for the next night") {
		t.Fatalf("the failed batch is not in the logs: %s", env.logs.String())
	}
	topic := env.file(t, env.inbox.ID, "topics/day.md").content
	if !strings.Contains(topic, "第01条") || !strings.Contains(topic, "第03条") || strings.Contains(topic, "第02条") {
		t.Fatalf("topic = %q, want the two good batches landed", topic)
	}
	r2 := env.day.Add(time.Minute)
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(r2) {
		t.Fatalf("watermark = %v, want the failed record's time %v", until, r2)
	}
	if skips, done := env.nightlySkips(t); skips != 1 || len(done) != 1 {
		t.Fatalf("skips = %d, done = %v, want R3 done after the watermark and the night counted as not finished", skips, done)
	}

	// 第二晚：没有新记录，只把 R2 那一批再做一遍；R1、R3 不再送。
	env.mc.nightlyFor = topicPerBatch
	before := env.mc.count("nightly")
	env.night = at("2026-11-29", 3, 30)
	env.runNight(t)
	if n := env.mc.count("nightly") - before; n != 1 {
		t.Fatalf("nightly calls on night 2 = %d, want 1", n)
	}
	if ids := batchRecordIDs(env.mc.lastUser("nightly")); fmt.Sprint(ids) != "[R1]" || !strings.Contains(env.mc.lastUser("nightly"), "第02条做法") {
		t.Fatalf("night 2 sent %v: %s, want only the failed record", ids, env.mc.lastUser("nightly"))
	}
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(at("2026-11-29", 3, 0)) {
		t.Fatalf("watermark = %v, want 11-29 03:00", until)
	}
	if skips, done := env.nightlySkips(t); skips != 0 || len(done) != 0 {
		t.Fatalf("skips = %d, done = %v, want caught up", skips, done)
	}
}

// 中间一份笔记那一批失败：水位线停在它，它之后处理过的笔记记在已处理里，下一晚只重做失败的那份，不再送已处理的。
func TestNightlyDoesNotSendAnAlreadyProcessedNoteAgain(t *testing.T) {
	env := newNightlyEnv(t)
	storeai.SetNightlyLimitsForTest(env.runner, 800, 50000, 100000)
	filler := strings.Repeat("细节", 100)
	for i, name := range []string{"甲", "乙", "丙"} {
		env.writeAuto(t, env.inbox.ID, fmt.Sprintf("notes/%d.md", i+1), name+"笔记"+filler, uuid.New(), env.day.Add(time.Duration(i)*time.Minute))
	}
	env.mc.plan = `{"batches":[{"items":["notes/1.md"],"topics":[]},{"items":["notes/2.md"],"topics":[]},{"items":["notes/3.md"],"topics":[]}]}`
	env.mc.nightlyFor = func(user string) (string, error) {
		if strings.Contains(user, "乙笔记") {
			return "", errors.New("boom")
		}
		return "", nil
	}
	env.runNight(t)
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(env.day.Add(time.Minute)) {
		t.Fatalf("watermark = %v, want the failed note's time", until)
	}
	if skips, done := env.nightlySkips(t); skips != 1 || len(done) != 1 || !strings.HasPrefix(done[0], "note:notes/3.md@") {
		t.Fatalf("skips = %d, done = %v, want only the third note done", skips, done)
	}

	before := env.mc.count("nightly")
	env.mc.nightlyFor = nil
	env.night = at("2026-11-29", 3, 30)
	env.runNight(t)
	if n := env.mc.count("nightly") - before; n != 1 {
		t.Fatalf("nightly calls on night 2 = %d, want 1 (only the failed note)", n)
	}
	if user := env.mc.lastUser("nightly"); !strings.Contains(user, "乙笔记") || strings.Contains(user, "丙笔记") || strings.Contains(user, "甲笔记") {
		t.Fatalf("night 2 sent: %s, want only the failed note", user)
	}
}

// 一晚的字节上限只够一批：停在当前批，处理到的落盘，水位线只推到处理到的地方，连续没整理完的晚数加一；
// 之后每晚接着做，做完了计数清零。
func TestNightlyStopsAtTheNightlyCapAndCountsTheNightsBehind(t *testing.T) {
	env := newNightlyEnv(t)
	// 每批只放得下一条记录（编排回空分批，按时间一条一批）；一晚扣掉留给整理的 5000 字节只剩 1300，放得下编排加一批。
	storeai.SetNightlyLimitsForTest(env.runner, 1000, 5000, 6300)
	env.addDayRecords(t, 3, 500)
	env.mc.nightlyFor = topicPerBatch

	wantSkips := []int{1, 2, 0}
	for night, want := range wantSkips {
		env.night = at("2026-11-28", 3, 30).AddDate(0, 0, night)
		before := env.mc.count("nightly")
		env.runNight(t)
		if n := env.mc.count("nightly") - before; n != 1 {
			t.Fatalf("night %d: nightly calls = %d, want 1 under the nightly cap", night+1, n)
		}
		if skips, _ := env.nightlySkips(t); skips != want {
			t.Fatalf("night %d: skips = %d, want %d", night+1, skips, want)
		}
	}
	if !strings.Contains(env.logs.String(), "stopped at the nightly byte limit") || !strings.Contains(env.logs.String(), "behind for consecutive nights") {
		t.Fatalf("logs = %s", env.logs.String())
	}
	topic := env.file(t, env.inbox.ID, "topics/day.md").content
	for _, nth := range []string{"第01条", "第02条", "第03条"} {
		if strings.Count(topic, nth) != 1 {
			t.Fatalf("topic = %q, want each record once", topic)
		}
	}
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(at("2026-11-30", 3, 0)) {
		t.Fatalf("watermark = %v, want 11-30 03:00", until)
	}
}

// seedTopics 预置 n 份主题页。
func (e *nightlyEnv) seedTopics(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		meta := storeai.MemoryMeta{Source: storeai.SourceAuto, Durable: true}
		if err := writeMemoryMeta(e.shop, e.inbox.ID, fmt.Sprintf("topics/t%d.md", i+1), fmt.Sprintf("# 主题%d\n- 2026-11-20 第%d条做法。\n", i+1, i+1), meta, e.day.AddDate(0, 0, -7)); err != nil {
			t.Fatal(err)
		}
	}
}

// 主题页已有 10 份：整理没合并时，这一晚新开的页整页不写并记日志；整理把两份并成一份时腾出位置，新页照写，并掉的页删掉。
func TestNightlyKeepsTopicPagesUnderTheCap(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedTopics(t, storeai.MaxTopicPages)
	env.addDayRecords(t, 1, 100)
	env.mc.nightly = nightlyTopics(topicUpdate("topics/new.md", "新做法", topicEntry("R1", "预约排在下午三点以后")))
	env.mc.organize = `{"remove":[],"merge":[]}`
	env.runNight(t)
	if env.file(t, env.inbox.ID, "topics/new.md").exists {
		t.Fatal("a new topic page was written over the page limit")
	}
	if !strings.Contains(env.logs.String(), "dropped new topic pages, over the page limit") {
		t.Fatalf("logs = %s", env.logs.String())
	}

	env.night = at("2026-11-29", 3, 30)
	env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("以后预约都排在下午三点以后", "好的"), at("2026-11-28", 10, 0))
	env.mc.organize = `{"topic_merges":[{"from":["topics/t1.md","topics/t2.md"],"into":"topics/t1.md","title":"主题一和二"}]}`
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "topics/new.md"); !got.exists || !strings.Contains(got.content, "预约排在下午三点以后") {
		t.Fatalf("new topic = %+v, want it written once there is room", got)
	}
	if env.file(t, env.inbox.ID, "topics/t2.md").exists {
		t.Fatal("the merged-away topic page is still there")
	}
	merged := env.file(t, env.inbox.ID, "topics/t1.md").content
	if !strings.HasPrefix(merged, "# 主题一和二\n") || !strings.Contains(merged, "第1条做法") || !strings.Contains(merged, "第2条做法") {
		t.Fatalf("merged topic = %q", merged)
	}
}

// 笔记的事实已写进主题页（主题页条目引用它）：整理删掉它；durable 的、人手写的、没有主题页引用的不删。
func TestNightlyDeletesNotesAbsorbedIntoTopics(t *testing.T) {
	env := newNightlyEnv(t)
	old := env.day.AddDate(0, 0, -7)
	write := func(path, content string, meta storeai.MemoryMeta) {
		t.Helper()
		if err := writeMemoryMeta(env.shop, env.inbox.ID, path, content, meta, old); err != nil {
			t.Fatal(err)
		}
	}
	auto := storeai.MemoryMeta{Kind: storeai.KindPractice, Source: storeai.SourceAuto}
	// 这一晚分析过的笔记：主题页引用它，整理可以删。
	eventID := uuid.New()
	if err := db.InTenant(t.Context(), env.shop.Pool, env.shop.Res.TenantID, func(q *dbgen.Queries) error {
		return storeai.WriteMemory(t.Context(), q, env.day, env.inbox.ID, "notes/quote-auto.md", "报价抹零到十位", auto,
			storeai.MemoryChange{Origin: storeai.OriginAuto, EventID: &eventID})
	}); err != nil {
		t.Fatal(err)
	}
	write("notes/quote-durable.md", "套餐价不抹零", storeai.MemoryMeta{Kind: storeai.KindPractice, Source: storeai.SourceAuto, Durable: true})
	write("notes/quote-manual.md", "会员价另算", storeai.MemoryMeta{Kind: storeai.KindPractice, Source: storeai.SourceManual})
	write("notes/uncited.md", "周一盘点", auto)
	write("topics/quote.md", "# 报价\n- 2026-11-20 报价要抹零到十位。 [notes/quote-auto.md]\n- 2026-11-20 套餐价不抹零。 [notes/quote-durable.md]\n- 2026-11-20 会员价另算。 [notes/quote-manual.md]\n",
		storeai.MemoryMeta{Source: storeai.SourceAuto, Durable: true})
	env.addDayRecords(t, 1, 100)
	env.mc.organize = `{"absorbed":["notes/quote-auto.md","notes/quote-durable.md","notes/quote-manual.md","notes/uncited.md"]}`
	env.runNight(t)

	if env.file(t, env.inbox.ID, "notes/quote-auto.md").exists {
		t.Fatal("the absorbed note is still there")
	}
	for _, path := range []string{"notes/quote-durable.md", "notes/quote-manual.md", "notes/uncited.md"} {
		if !env.file(t, env.inbox.ID, path).exists {
			t.Fatalf("%s was deleted", path)
		}
	}
	if versions := env.versions(t, env.inbox.ID, "notes/quote-auto.md"); len(versions) != 1 || versions[0].content != "报价抹零到十位" || versions[0].origin != storeai.OriginConsolidate {
		t.Fatalf("versions = %+v, want the deletion kept in the history", versions)
	}
}

// 水位线被一批失败拖住时，运行会话已处理过的那次运行不再重复读：第二晚只送新增的那次运行。
func TestNightlyDoesNotReadAnAlreadyProcessedRunAgainWhenTheWatermarkIsHeld(t *testing.T) {
	env := newNightlyEnv(t)
	storeai.SetNightlyLimitsForTest(env.runner, 1700, 50000, 100000)
	// 对话记录 A 最早、那一批失败，水位线停在它；运行会话 S 晚于它，被处理了。
	env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("第01条做法："+strings.Repeat("报价抹零到十位。", 175), "好的"), env.day.Add(-time.Minute))
	batch := `[{"kind":"periodic_due","payload":{"periodic_key":"daily_digest"}}]`
	first := []ai.Message{
		{Role: ai.RoleUser, Content: batch},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: "第一天的旧报错", Failed: true},
		{Role: ai.RoleAssistant, Content: "第一天结束"},
	}
	session := env.addRunSession(t, env.inbox.ID, uuid.New(), first)
	env.mc.plan = `{"batches":[{"items":["R1"]},{"items":["R2"]}]}`
	env.mc.nightlyFor = func(user string) (string, error) {
		if strings.Contains(user, "第01条做法") {
			return "", errors.New("boom")
		}
		return "", nil
	}
	env.runNight(t)
	if !strings.Contains(env.mc.lastUser("nightly"), "第一天的旧报错") {
		t.Fatalf("night 1 did not process the run session: %q", env.mc.lastUser("nightly"))
	}

	night1 := len(env.mc.users["nightly"])
	second := append(slices.Clone(first), ai.Message{Role: ai.RoleUser, Content: batch})
	second = append(second, ai.Message{Role: ai.RoleTool, ToolCallID: "c2", Content: "第二天的新报错", Failed: true}, ai.Message{Role: ai.RoleAssistant, Content: "第二天结束"})
	env.extendRunSession(t, env.inbox.ID, session, second, at("2026-11-28", 15, 0))
	env.mc.nightlyFor = nil
	env.mc.plan = ""
	env.night = at("2026-11-29", 3, 30)
	env.runNight(t)
	var sent strings.Builder
	for _, u := range env.mc.users["nightly"][night1:] {
		sent.WriteString(u)
	}
	if !strings.Contains(sent.String(), "第二天的新报错") || strings.Contains(sent.String(), "第一天的旧报错") {
		t.Fatalf("night 2 sent %q, want the new failure and not the one night 1 already processed", sent.String())
	}
}

// 笔记在旧引用之后白天被重写：主题页里只有旧引用，这一晚没有新引用，整理说它已并入也不删。
func TestNightlyKeepsANoteRewrittenAfterItsOldCitation(t *testing.T) {
	env := newNightlyEnv(t)
	auto := storeai.MemoryMeta{Kind: storeai.KindPractice, Source: storeai.SourceAuto}
	if err := writeMemoryMeta(env.shop, env.inbox.ID, "topics/quote.md", "# 报价\n- 2026-11-20 报价要抹零到十位。 [notes/quote-auto.md]\n",
		storeai.MemoryMeta{Source: storeai.SourceAuto, Durable: true}, env.day.AddDate(0, 0, -7)); err != nil {
		t.Fatal(err)
	}
	// 笔记在窗口之后、运行之前被重写（白天改的内容，这一晚没分析它）。
	if err := writeMemoryMeta(env.shop, env.inbox.ID, "notes/quote-auto.md", "报价改成抹零到百位", auto, at("2026-11-28", 3, 10)); err != nil {
		t.Fatal(err)
	}
	env.addDayRecords(t, 1, 100)
	env.mc.organize = `{"absorbed":["notes/quote-auto.md"]}`
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "notes/quote-auto.md"); !got.exists || got.content != "报价改成抹零到百位" {
		t.Fatalf("note = %+v, want it kept: only the old citation covers it", got)
	}
}

// 整理回了不合格的 JSON：分析写下的主题页照样落盘，整理的结果丢掉并记日志。
func TestNightlyKeepsTheAnalysesWhenOrganizingFails(t *testing.T) {
	env := newNightlyEnv(t)
	env.addDayRecords(t, 1, 100)
	env.mc.nightly = nightlyTopics(topicUpdate("topics/quote.md", "报价", topicEntry("R1", "报价抹零到十位")))
	env.mc.organize = "not json"
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "topics/quote.md"); !got.exists {
		t.Fatal("the analysis was lost with the organizing reply")
	}
	if !strings.Contains(env.logs.String(), "organizing failed, analyses are kept") {
		t.Fatalf("logs = %s", env.logs.String())
	}
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(at("2026-11-28", 3, 0)) {
		t.Fatalf("watermark = %v", until)
	}
}

// 编排、分析、整理三个角色都开 JSON 模式、都只收脱敏后的输入（脱敏另有测试），都在一晚里各调一次。
func TestNightlyRolesAskInJSONMode(t *testing.T) {
	env := newNightlyEnv(t)
	storeai.SetNightlyLimitsForTest(env.runner, 1000, 50000, 100000)
	env.addDayRecords(t, 3, 300)
	env.runNight(t)
	for _, kind := range []string{"nightly_plan", "nightly", "organize"} {
		modes := env.mc.jsonMode[kind]
		if len(modes) == 0 || slices.Contains(modes, false) {
			t.Fatalf("%s json mode = %v", kind, modes)
		}
	}
	raw, _ := json.Marshal(env.mc.calls)
	if env.mc.count("nightly") < 2 {
		t.Fatalf("calls = %s, want the day split", raw)
	}
}
