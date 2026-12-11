package storeai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 常驻规则 core.md（#605）：每次运行加载，白天只读，夜间整理把主题页里多天反复出现的规则提升进来、被推翻的降回去。

const (
	quoteTopic = "topics/quote.md"
	quoteRule  = "报价要抹零到十位"
	quoteLine  = "- 报价要抹零到十位（topics/quote.md）"
	voucherRow = "- 券临近撤销时限先交给店长（topics/voucher.md）"
	// 三个不同营业日的有效条目。
	quoteDay1, quoteDay2, quoteDay3 = "- 2026-11-24 报价要抹零到十位", "- 2026-11-25 报价要抹零到十位", "- 2026-11-26 报价要抹零到十位"
	quoteThreeDays                  = "# 报价\n" + quoteDay1 + "\n" + quoteDay2 + "\n" + quoteDay3 + "\n"
)

// seedAuto 以整理写的来源写一个文件（主题页或 core.md），先于夜间整理存在。
func (e *nightlyEnv) seedAuto(t *testing.T, path, content string) {
	t.Helper()
	meta := storeai.MemoryMeta{Source: storeai.SourceAuto, Durable: true}
	if err := writeMemoryMeta(e.shop, e.inbox.ID, path, content, meta, e.day); err != nil {
		t.Fatal(err)
	}
}

// triggerModel 让这一晚有新写入的笔记，夜间整理才会调模型。
func (e *nightlyEnv) triggerModel(t *testing.T) {
	t.Helper()
	e.writeAuto(t, e.inbox.ID, "notes/trigger.md", "今天的新笔记", uuid.New(), e.day)
}

func promoteReply(items ...map[string]any) string {
	return replyWith("promote", items)
}

func replyWith(key string, items []map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"corrections": []any{}, "remove": []string{}, "merge": []any{}, key: items})
	return string(raw)
}

func promotion(rule, topic string, entries ...string) map[string]any {
	return map[string]any{"rule": rule, "topic": topic, "entries": entries}
}

func demotion(line, note string) map[string]any { return map[string]any{"line": line, "note": note} }

func TestCoreMemoryIsLoadedIntoTheRunPrompt(t *testing.T) {
	shop := open(t)
	writeMemory(t, shop, storeInbox(t, shop).ID, "core.md", quoteLine+"\n")
	_, model := runStoreWith(t, shop, at("2026-11-27", 10, 0), finishTurn())
	if prompt := model.systemPrompt(); !strings.Contains(prompt, "\n\ncore.md:\n"+quoteLine+"\n") || strings.Index(prompt, "instructions.md:") > strings.Index(prompt, "core.md:") || strings.Index(prompt, "core.md:") > strings.Index(prompt, "index.md:") {
		t.Fatalf("store run prompt lacks core.md after instructions.md: %s", prompt)
	}
}

func TestAIMemoryWriteAndDeleteRejectCore(t *testing.T) {
	shop := open(t)
	store := storeInbox(t, shop)
	writeMemory(t, shop, store.ID, "core.md", quoteLine+"\n")
	_, model := runStoreWith(t, shop, at("2026-11-27", 10, 0),
		toolTurn("memory_write", map[string]any{"path": "core.md", "content": "AI 想改常驻规则"}),
		toolTurn("memory_delete", map[string]any{"path": "core.md"}),
		toolTurn("memory_read", map[string]any{"path": "core.md"}),
		finishTurn())
	results := strings.Join(lastToolResults(model), "\n")
	if strings.Count(results, "core.md 只由夜间整理维护") != 2 || !strings.Contains(results, "报价要抹零到十位") {
		t.Fatalf("tool results = %s", results)
	}
	if got := readMemory(t, shop, store.ID, "core.md"); got != quoteLine+"\n" {
		t.Fatalf("core.md after rejected AI writes = %q", got)
	}
}

func TestManualMemoryEditsRejectCoreButRestoreKeepsItsSource(t *testing.T) {
	shop := open(t)
	store := storeInbox(t, shop)
	auto := storeai.MemoryMeta{Source: storeai.SourceAuto, Durable: true}
	if err := writeMemoryMeta(shop, store.ID, "core.md", quoteLine+"\n", auto, at("2026-11-27", 9, 0)); err != nil {
		t.Fatal(err)
	}
	if err := writeMemoryMeta(shop, store.ID, "core.md", voucherRow+"\n", auto, at("2026-11-27", 10, 0)); err != nil {
		t.Fatal(err)
	}
	edit := memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", map[string]any{
		"scope": "store", "path": "core.md", "kind": "practice", "durable": true, "content": "直接改",
	}, 409)
	if !strings.Contains(edit.Detail(), "人只能写 notes/ 下的记忆文件") {
		t.Fatalf("manual write error = %s", edit.Detail())
	}
	deleted := memoryAdmin(t, shop, shop.Owner, "delete_ai_memory_file", map[string]any{"scope": "store", "path": "core.md"}, 409)
	if !strings.Contains(deleted.Detail(), "core.md 只由夜间整理维护") {
		t.Fatalf("manual delete error = %s", deleted.Detail())
	}
	if got := readMemory(t, shop, store.ID, "core.md"); got != voucherRow+"\n" {
		t.Fatalf("core.md after rejected edits = %q", got)
	}
	shop.SetNow(at("2026-11-27", 11, 0))
	old := memoryVersions(t, shop, shop.Owner, "store", "core.md")[0]
	restored := memoryAdmin(t, shop, shop.Owner, "restore_ai_memory_version", map[string]any{"scope": "store", "id": old["id"]}, 200)
	if restored.Body["content"] != quoteLine+"\n" || restored.Body["source"] != storeai.SourceAuto {
		t.Fatalf("restore result = %v, want the old content with the original source", restored.Body)
	}
	if got := readMemory(t, shop, store.ID, "core.md"); got != quoteLine+"\n" {
		t.Fatalf("core.md after restore = %q", got)
	}
}

func TestNightlyInputCarriesCoreMd(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedAuto(t, "core.md", quoteLine+"\n")
	env.triggerModel(t)
	env.runNight(t)
	// core.md 只给整理（#646）：提升和降级归整理做，分析每批不需要它。
	if sent := env.mc.lastUser("organize"); !strings.Contains(sent, "常驻规则：\n"+quoteLine+"\n") {
		t.Fatalf("organize input lacks core.md: %s", sent)
	}
	if sent := env.mc.lastUser("nightly"); strings.Contains(sent, quoteLine) {
		t.Fatalf("analysis input carries core.md: %s", sent)
	}
}

func TestNightlyPromotesARuleRepeatedOnThreeDays(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedAuto(t, quoteTopic, quoteThreeDays)
	env.seedAuto(t, "core.md", voucherRow+"\n")
	env.triggerModel(t)
	env.mc.nightly = promoteReply(promotion("  "+quoteRule+" ", quoteTopic, quoteDay1, quoteDay2, quoteDay3))
	env.runNight(t)

	got := env.file(t, env.inbox.ID, "core.md")
	if want := voucherRow + "\n" + quoteLine + "\n"; got.content != want || got.source != storeai.SourceAuto {
		t.Fatalf("core.md = %+v, want %q", got, want)
	}
	versions := env.versions(t, env.inbox.ID, "core.md")
	if len(versions) != 1 || versions[0].origin != storeai.OriginConsolidate || versions[0].action != storeai.ActionConsolidate || versions[0].content != voucherRow+"\n" {
		t.Fatalf("core.md versions = %+v", versions)
	}
	if topic := env.file(t, env.inbox.ID, quoteTopic); topic.content != quoteThreeDays {
		t.Fatalf("a promotion must not change the topic: %q", topic.content)
	}
}

func TestNightlyPromotionCreatesCoreMdAndSkipsRulesAlreadyThere(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedAuto(t, quoteTopic, quoteThreeDays)
	env.triggerModel(t)
	env.mc.nightly = promoteReply(
		promotion(quoteRule, quoteTopic, quoteDay1, quoteDay2, quoteDay3),
		promotion(quoteRule, quoteTopic, quoteDay1, quoteDay2, quoteDay3))
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "core.md"); got.content != quoteLine+"\n" || got.source != storeai.SourceAuto {
		t.Fatalf("core.md = %+v, want one line", got)
	}
	if versions := env.versions(t, env.inbox.ID, "core.md"); len(versions) != 0 {
		t.Fatalf("a new file leaves no version: %+v", versions)
	}
	// 第二晚模型又提升同一条：core.md 里已有就不重复写，也不留版本。
	env.writeAuto(t, env.inbox.ID, "notes/trigger2.md", "又一条新笔记", uuid.New(), at("2026-11-28", 10, 0))
	env.night = at("2026-11-29", 3, 30)
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "core.md"); got.content != quoteLine+"\n" {
		t.Fatalf("core.md after the second night = %q", got.content)
	}
	if versions := env.versions(t, env.inbox.ID, "core.md"); len(versions) != 0 {
		t.Fatalf("a rule already in core.md was written again: %+v", versions)
	}
}

func TestNightlyDropsPromotionsThatAreNotProven(t *testing.T) {
	const replacedDay3 = "- 已替代（2026-11-27）2026-11-26 报价要抹零到十位"
	cases := []struct {
		name   string
		topic  string // 主题页正文
		source string
		reply  map[string]any
	}{
		{"two business days only", "# 报价\n" + quoteDay1 + "\n" + quoteDay2 + "\n", storeai.SourceAuto, promotion(quoteRule, quoteTopic, quoteDay1, quoteDay2)},
		{"one day cited three times", "# 报价\n" + quoteDay1 + "\n" + quoteDay1 + " 再说一次\n", storeai.SourceAuto, promotion(quoteRule, quoteTopic, quoteDay1, quoteDay1+" 再说一次")},
		{"replaced entry does not count", "# 报价\n" + quoteDay1 + "\n" + quoteDay2 + "\n" + replacedDay3 + "\n", storeai.SourceAuto, promotion(quoteRule, quoteTopic, quoteDay1, quoteDay2, replacedDay3)},
		{"entry not quoted verbatim", quoteThreeDays, storeai.SourceAuto, promotion(quoteRule, quoteTopic, quoteDay1, quoteDay2, "- 2026-11-26 报价抹零到十位")},
		{"no entries", quoteThreeDays, storeai.SourceAuto, promotion(quoteRule, quoteTopic)},
		{"hand-written topic", quoteThreeDays, storeai.SourceManual, promotion(quoteRule, quoteTopic, quoteDay1, quoteDay2, quoteDay3)},
		{"topic does not exist", quoteThreeDays, storeai.SourceAuto, promotion(quoteRule, "topics/ghost.md", quoteDay1, quoteDay2, quoteDay3)},
		{"not a topic path", quoteThreeDays, storeai.SourceAuto, promotion(quoteRule, "notes/quote.md", quoteDay1, quoteDay2, quoteDay3)},
		{"rule with a phone number", quoteThreeDays, storeai.SourceAuto, promotion("报价问 13812345678", quoteTopic, quoteDay1, quoteDay2, quoteDay3)},
		{"rule over two lines", quoteThreeDays, storeai.SourceAuto, promotion("报价抹零\n到十位", quoteTopic, quoteDay1, quoteDay2, quoteDay3)},
		{"empty rule", quoteThreeDays, storeai.SourceAuto, promotion("  ", quoteTopic, quoteDay1, quoteDay2, quoteDay3)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newNightlyEnv(t)
			meta := storeai.MemoryMeta{Source: c.source, Durable: true}
			if err := writeMemoryMeta(env.shop, env.inbox.ID, quoteTopic, c.topic, meta, env.day); err != nil {
				t.Fatal(err)
			}
			env.triggerModel(t)
			env.mc.nightly = promoteReply(c.reply)
			env.runNight(t)
			if got := env.file(t, env.inbox.ID, "core.md"); got.exists {
				t.Fatalf("core.md = %+v, want nothing promoted", got)
			}
			if !strings.Contains(env.logs.String(), "memory nightly dropped items") {
				t.Fatalf("the dropped promotion is not in the logs: %s", env.logs.String())
			}
		})
	}
}

func TestNightlyPromotionCountsEntriesWrittenTheSameNight(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedAuto(t, quoteTopic, "# 报价\n"+quoteDay1+"\n"+quoteDay2+"\n")
	env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("报价要抹零到十位", "好的"), env.day)
	env.mc.nightly = fmt.Sprintf(`{"topics":[{"path":%q,"entries":[{"note":"R1","text":%q}]}],"promote":[{"rule":%q,"topic":%q,"entries":[%q,%q,%q]}]}`,
		quoteTopic, quoteRule, quoteRule, quoteTopic, quoteDay1, quoteDay2, "- 2026-11-27 "+quoteRule)
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "core.md"); got.content != quoteLine+"\n" {
		t.Fatalf("core.md = %+v", got)
	}
}

func TestNightlyDemotesAnOverturnedRuleBackToItsTopic(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedAuto(t, quoteTopic, quoteThreeDays)
	env.seedAuto(t, "core.md", quoteLine+"\n"+voucherRow+"\n")
	env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("报价不用抹零了，按实价报", "好的"), env.day)
	env.mc.nightly = replyWith("demote", []map[string]any{demotion(quoteLine, "R1")})
	env.runNight(t)

	if got := env.file(t, env.inbox.ID, "core.md"); got.content != voucherRow+"\n" || got.source != storeai.SourceAuto {
		t.Fatalf("core.md = %+v, want the overturned line gone", got)
	}
	want := quoteThreeDays + "- 已替代（2026-11-27）" + quoteRule + "（自 core.md 降回）\n"
	topic := env.file(t, env.inbox.ID, quoteTopic)
	if topic.content != want {
		t.Fatalf("topic = %q, want %q", topic.content, want)
	}
	if versions := env.versions(t, env.inbox.ID, "core.md"); len(versions) != 1 || versions[0].origin != storeai.OriginConsolidate {
		t.Fatalf("core.md versions = %+v", versions)
	}
	if recalled := storeai.RecalledMemory([]storeai.MemoryFileContent{{Path: quoteTopic, Content: topic.content}}); strings.Contains(recalled, "自 core.md 降回") {
		t.Fatalf("the demoted rule is still recalled as active: %s", recalled)
	}
}

func TestNightlyDemotionCanBeTheLastRuleAndDeletesCoreMd(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedAuto(t, quoteTopic, quoteThreeDays)
	env.seedAuto(t, "core.md", quoteLine+"\n")
	env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("报价不用抹零了", "好的"), env.day)
	env.mc.nightly = replyWith("demote", []map[string]any{demotion(quoteLine, "R1")})
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "core.md"); got.exists {
		t.Fatalf("core.md = %+v, want it deleted once empty", got)
	}
	if versions := env.versions(t, env.inbox.ID, "core.md"); len(versions) != 1 || versions[0].action != storeai.ActionConsolidate || versions[0].content != quoteLine+"\n" {
		t.Fatalf("core.md versions = %+v", versions)
	}
}

func TestNightlyDropsDemotionsWithoutAProvenLineOrSource(t *testing.T) {
	cases := []struct {
		name string
		item map[string]any
	}{
		{"note is not in the input", demotion(quoteLine, "R9")},
		{"note is a note outside the window", demotion(quoteLine, "notes/old.md")},
		{"empty note", demotion(quoteLine, "")},
		{"line is not verbatim", demotion("- 报价要抹零到十位", "R1")},
		{"line is not in core.md", demotion("- 别的规则（topics/quote.md）", "R1")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newNightlyEnv(t)
			env.seedAuto(t, quoteTopic, quoteThreeDays)
			env.seedAuto(t, "core.md", quoteLine+"\n")
			writeMemory(t, env.shop, env.inbox.ID, "notes/old.md", "窗口之前的笔记")
			env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("报价不用抹零了", "好的"), env.day)
			env.mc.nightly = replyWith("demote", []map[string]any{c.item})
			env.runNight(t)
			if got := env.file(t, env.inbox.ID, "core.md"); got.content != quoteLine+"\n" {
				t.Fatalf("core.md = %+v, want it untouched", got)
			}
			if topic := env.file(t, env.inbox.ID, quoteTopic); topic.content != quoteThreeDays {
				t.Fatalf("topic = %q, want it untouched", topic.content)
			}
		})
	}
}

func TestNightlyDemotionWithoutAWritableTopicOnlyRemovesTheLine(t *testing.T) {
	for _, source := range []string{"", storeai.SourceManual} {
		t.Run("topic source "+source, func(t *testing.T) {
			env := newNightlyEnv(t)
			env.seedAuto(t, "core.md", quoteLine+"\n"+voucherRow+"\n")
			if source != "" {
				meta := storeai.MemoryMeta{Source: source, Durable: true}
				if err := writeMemoryMeta(env.shop, env.inbox.ID, quoteTopic, quoteThreeDays, meta, env.day); err != nil {
					t.Fatal(err)
				}
			}
			env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("报价不用抹零了", "好的"), env.day)
			env.mc.nightly = replyWith("demote", []map[string]any{demotion(quoteLine, "R1")})
			env.runNight(t)
			if got := env.file(t, env.inbox.ID, "core.md"); got.content != voucherRow+"\n" {
				t.Fatalf("core.md = %+v", got)
			}
			if topic := env.file(t, env.inbox.ID, quoteTopic); source == "" && topic.exists || source != "" && topic.content != quoteThreeDays {
				t.Fatalf("topic = %+v, want no new entry", topic)
			}
			if !strings.Contains(env.logs.String(), "core.md notes") {
				t.Fatalf("the line removed without a topic entry is not in the logs: %s", env.logs.String())
			}
		})
	}
}

// seedNearLimitCore 把 core.md 写到快到上限，返回它的第一行和其余各行（再提升一条长规则就会超过 MaxCoreMemoryBytes）。
func (e *nightlyEnv) seedNearLimitCore(t *testing.T) (first, rest string) {
	t.Helper()
	var core strings.Builder
	for lines := 0; core.Len() < storeai.MaxCoreMemoryBytes-60; lines++ {
		fmt.Fprintf(&core, "- 规则%03d：%s（topics/other.md）\n", lines, strings.Repeat("规", 20))
	}
	parts := strings.SplitN(core.String(), "\n", 2)
	e.seedAuto(t, "core.md", core.String())
	e.seedAuto(t, "topics/other.md", "# 别的\n- 2026-11-20 别的规则\n")
	return parts[0], parts[1]
}

func TestNightlySkipsPromotionsThatWouldPutCoreMdOverTheLimit(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedAuto(t, quoteTopic, quoteThreeDays)
	first, rest := env.seedNearLimitCore(t)
	env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("规则000 不用了", "好的"), env.day)
	env.mc.nightly = fmt.Sprintf(`{"promote":[{"rule":%q,"topic":%q,"entries":[%q,%q,%q]}],"demote":[{"line":%q,"note":"R1"}],"topics":[{"path":"topics/new.md","title":"新主题","entries":[{"note":"R1","text":"新的一条"}]}]}`,
		strings.Repeat("长", 60), quoteTopic, quoteDay1, quoteDay2, quoteDay3, first)
	env.runNight(t)

	if got := env.file(t, env.inbox.ID, "core.md"); got.content != rest {
		t.Fatalf("core.md = %q, want only the demotion applied (%q)", got.content, rest)
	}
	if topic := env.file(t, env.inbox.ID, "topics/new.md"); topic.content != "# 新主题\n- 2026-11-27 新的一条\n" {
		t.Fatalf("the rest of the consolidation must still happen: %+v", topic)
	}
	logs := env.logs.String()
	for _, want := range []string{"core.md would be over the limit", "limit=4096", "inbox_id=" + env.inbox.ID.String(), "bytes="} {
		if !strings.Contains(logs, want) {
			t.Fatalf("logs lack %q: %s", want, logs)
		}
	}
}

func TestNightlyLeavesAManuallyRestoredCoreMdAlone(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedAuto(t, quoteTopic, quoteThreeDays)
	manual := storeai.MemoryMeta{Source: storeai.SourceManual, Durable: true}
	if err := writeMemoryMeta(env.shop, env.inbox.ID, "core.md", quoteLine+"\n"+voucherRow+"\n", manual, env.day); err != nil {
		t.Fatal(err)
	}
	env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("报价不用抹零了", "好的"), env.day)
	env.mc.nightly = fmt.Sprintf(`{"promote":[{"rule":"另一条规则","topic":%q,"entries":[%q,%q,%q]}],"demote":[{"line":%q,"note":"R1"}]}`,
		quoteTopic, quoteDay1, quoteDay2, quoteDay3, quoteLine)
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "core.md"); got.content != quoteLine+"\n"+voucherRow+"\n" || got.source != storeai.SourceManual {
		t.Fatalf("core.md = %+v, want it untouched", got)
	}
	if topic := env.file(t, env.inbox.ID, quoteTopic); topic.content != quoteThreeDays {
		t.Fatalf("topic = %q, a skipped demotion must not touch it", topic.content)
	}
	if !strings.Contains(env.logs.String(), "restored by a person") {
		t.Fatalf("the skipped core.md is not in the logs: %s", env.logs.String())
	}
}

func TestNightlyCoreSkipsWhenItChangesDuringTheModelCall(t *testing.T) {
	cases := []struct {
		name string
		seed bool
		hook func(env *nightlyEnv) error
		want string
	}{
		{"existing core.md edited", true, func(env *nightlyEnv) error {
			_, err := env.shop.Pool.Exec(context.Background(), `UPDATE ai_memory_files SET content = E'- 人改的\n', source = 'manual' WHERE inbox_id = $1 AND path = 'core.md'`, env.inbox.ID)
			return err
		}, "- 人改的\n"},
		{"core.md created", false, func(env *nightlyEnv) error {
			return writeMemoryMeta(env.shop, env.inbox.ID, "core.md", "- 人写的\n", storeai.MemoryMeta{Source: storeai.SourceManual, Durable: true}, env.day)
		}, "- 人写的\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newNightlyEnv(t)
			env.seedAuto(t, quoteTopic, quoteThreeDays)
			if c.seed {
				env.seedAuto(t, "core.md", voucherRow+"\n")
			}
			env.triggerModel(t)
			env.mc.nightly = promoteReply(promotion(quoteRule, quoteTopic, quoteDay1, quoteDay2, quoteDay3))
			env.runner.Classifier = func() ai.Model {
				return hookedClassifier{mc: env.mc, hook: func() {
					if err := c.hook(env); err != nil {
						t.Error(err)
					}
				}}
			}
			env.runNight(t)
			if got := env.file(t, env.inbox.ID, "core.md"); got.content != c.want {
				t.Fatalf("core.md = %q, want the change made meanwhile (%q)", got.content, c.want)
			}
			if env.watermark(t, env.inbox.ID) != nil {
				t.Fatal("a skipped night must not move the watermark")
			}
		})
	}
}

func TestNightlyPromotionAfterADemotionNeedsNewDays(t *testing.T) {
	trace := "- 已替代（2026-11-27）" + quoteRule + "（自 core.md 降回）\n"
	later1, later2, later3 := "- 2026-11-28 "+quoteRule, "- 2026-11-29 "+quoteRule, "- 2026-11-30 "+quoteRule
	cases := []struct {
		name    string
		topic   string
		entries []string
		want    string
	}{
		{"only evidence from before the demotion", quoteThreeDays + trace, []string{quoteDay1, quoteDay2, quoteDay3}, ""},
		{"two new days are not enough", quoteThreeDays + trace + later1 + "\n" + later2 + "\n", []string{quoteDay3, later1, later2}, ""},
		{"three new days promote again", quoteThreeDays + trace + later1 + "\n" + later2 + "\n" + later3 + "\n", []string{later1, later2, later3}, quoteLine + "\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newNightlyEnv(t)
			env.seedAuto(t, quoteTopic, c.topic)
			env.triggerModel(t)
			env.mc.nightly = promoteReply(promotion(quoteRule, quoteTopic, c.entries...))
			env.runNight(t)
			got := env.file(t, env.inbox.ID, "core.md")
			if c.want == "" {
				if got.exists {
					t.Fatalf("core.md = %+v, want no promotion on old evidence", got)
				}
				if logs := env.logs.String(); !strings.Contains(logs, "demoted from core.md on 2026-11-27") {
					t.Fatalf("logs lack the reason: %s", logs)
				}
				return
			}
			if got.content != c.want {
				t.Fatalf("core.md = %+v, want %q", got, c.want)
			}
		})
	}
}

func TestNightlyDroppedPromotionDoesNotGuardItsTopic(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedAuto(t, quoteTopic, quoteThreeDays)
	first, rest := env.seedNearLimitCore(t)
	env.addTraceAt(t, env.staffID, uuid.New(), correctionTrace("规则000 不用了", "好的"), env.day)
	env.mc.nightly = fmt.Sprintf(`{"promote":[{"rule":%q,"topic":%q,"entries":[%q,%q,%q]}],"demote":[{"line":%q,"note":"R1"}],"topics":[{"path":"topics/new.md","title":"新主题","entries":[{"note":"R1","text":"新的一条"}]}]}`,
		strings.Repeat("长", 60), quoteTopic, quoteDay1, quoteDay2, quoteDay3, first)
	env.runner.Classifier = func() ai.Model {
		return hookedClassifier{mc: env.mc, hook: func() {
			// 被丢弃的提升引用的主题页在模型调用期间被人改了。
			if _, err := env.shop.Pool.Exec(context.Background(), `UPDATE ai_memory_files SET content = content || E'- 2026-11-28 人加的一条\n' WHERE inbox_id = $1 AND path = $2`, env.inbox.ID, quoteTopic); err != nil {
				t.Error(err)
			}
		}}
	}
	env.runNight(t)

	if got := env.file(t, env.inbox.ID, "core.md"); got.content != rest {
		t.Fatalf("core.md = %q, want the demotion applied (%q)", got.content, rest)
	}
	if topic := env.file(t, env.inbox.ID, "topics/new.md"); topic.content != "# 新主题\n- 2026-11-27 新的一条\n" {
		t.Fatalf("the rest of the consolidation must still happen: %+v", topic)
	}
	if topic := env.file(t, env.inbox.ID, quoteTopic); topic.content != quoteThreeDays+"- 2026-11-28 人加的一条\n" {
		t.Fatalf("the person's edit must stay: %q", topic.content)
	}
	if env.watermark(t, env.inbox.ID) == nil {
		t.Fatal("the night must complete and move the watermark")
	}
}
