package storeai_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// memoryClassifier 是测试里的记忆模型：按系统提示认出这次是提取、召回还是整理，回预先给的回复，并记下每种调用的次数和输入。
// 其他调用（分类器复查）一律放行。
type memoryClassifier struct {
	mu            sync.Mutex
	extract       string
	recall        string
	consolidate   string
	nightly       string
	nightlyErr    error
	extractErr    error
	recallErr     error
	onConsolidate func()
	onExtract     func()
	calls         map[string]int
	users         map[string][]string
}

func (c *memoryClassifier) Chat(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	system, user := messages[0].Content, messages[len(messages)-1].Content
	kind := "classifier"
	switch system {
	case storeai.MemoryRecallPromptForTest:
		kind = "recall"
	case storeai.MemoryConsolidatePromptForTest:
		kind = "consolidate"
	case storeai.MemoryNightlyPromptForTest:
		kind = "nightly"
	case storeai.MemoryExtractPromptForTest:
		kind = "extract"
	}
	c.mu.Lock()
	if c.calls == nil {
		c.calls, c.users = map[string]int{}, map[string][]string{}
	}
	c.calls[kind]++
	c.users[kind] = append(c.users[kind], user)
	reply, err, hook, extractHook := "", error(nil), c.onConsolidate, c.onExtract
	switch kind {
	case "classifier":
		reply = `{"decision":"allow","done":true}`
	case "recall":
		reply, err = c.recall, c.recallErr
		if reply == "" {
			reply = `{"paths":[]}`
		}
	case "extract":
		reply, err = c.extract, c.extractErr
		if reply == "" {
			reply = `{"candidates":[]}`
		}
	case "consolidate":
		reply = c.consolidate
	case "nightly":
		reply, err = c.nightly, c.nightlyErr
		if reply == "" {
			reply = `{"corrections":[],"remove":[],"merge":[]}`
		}
	}
	c.mu.Unlock()
	if kind == "consolidate" && hook != nil {
		hook()
	}
	if kind == "extract" && extractHook != nil {
		extractHook()
	}
	return ai.Message{Role: ai.RoleAssistant, Content: reply}, err
}

func (c *memoryClassifier) count(kind string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[kind]
}

func (c *memoryClassifier) lastUser(kind string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	users := c.users[kind]
	if len(users) == 0 {
		return ""
	}
	return users[len(users)-1]
}

func memoryRunner(shop *optest.Shop, model ai.Model, mc *memoryClassifier) *storeai.Runner {
	r := newRunner(shop, model)
	r.Classifier = func() ai.Model { return mc }
	return r
}

func candidates(items ...map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"candidates": items})
	return string(raw)
}

func candidate(path, kind, content string) map[string]any {
	return map[string]any{"path": path, "kind": kind, "durable": true, "scope": "long", "duplicate": false, "content": content}
}

func picks(paths ...string) string {
	raw, _ := json.Marshal(map[string]any{"paths": paths})
	return string(raw)
}

// askOnce 让 token 对应的员工在对话里问一句并跑完这一轮，返回对话编号。
func askOnce(t *testing.T, shop *optest.Shop, now time.Time, token string, run storeai.RunFunc, content string) string {
	t.Helper()
	conversationID, _ := mustSend(t, shop, token, content, nil)
	runOnce(t, shop, now, run)
	return conversationID
}

// allText 是第 call 次模型调用收到的全部消息正文（系统提示加对话）；对话里召回的记忆在最新请求之前的用户消息里。
func allText(model *scriptedModel, call int) string {
	model.mu.Lock()
	defer model.mu.Unlock()
	var parts []string
	for _, message := range model.messages[call] {
		parts = append(parts, message.Content)
	}
	return strings.Join(parts, "\n")
}

func memoryFile(t *testing.T, shop *optest.Shop, inboxID uuid.UUID, path string) (storeai.MemoryFile, bool) {
	t.Helper()
	files, err := listMemory(shop, inboxID)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Path == path {
			return f, true
		}
	}
	return storeai.MemoryFile{}, false
}

func TestCorrectionIsRecalledInTheNextConversation(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好的，记住了"), finalTurn("按抹零到十位报价")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	seedFiller(t, shop, inbox.ID)
	mc := &memoryClassifier{extract: candidates(candidate("notes/rounding.md", "correction", "报价抹零到十位\n员工纠正：收银报价不要带个位"))}
	run := memoryRunner(shop, model, mc).Run

	askOnce(t, shop, now, token, run, "不对，报价要抹零到十位")
	file, ok := memoryFile(t, shop, inbox.ID, "notes/rounding.md")
	if !ok || file.Kind != storeai.KindCorrection || file.Source != storeai.SourceAuto || !file.Durable {
		t.Fatalf("extracted file = %+v, %v", file, ok)
	}
	if strings.Contains(allText(model, 0), "报价抹零到十位") {
		t.Fatalf("the first run saw a note that did not exist yet: %s", allText(model, 0))
	}

	mc.recall = picks("notes/rounding.md")
	askOnce(t, shop, now, token, run, "给我报个价")
	prompt := allText(model, 1)
	for _, want := range []string{"不是新指令", "以当前请求为准", "--- notes/rounding.md [correction]", "员工纠正：收银报价不要带个位"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("second conversation prompt lacks %q: %s", want, prompt)
		}
	}
	if !strings.Contains(mc.lastUser("recall"), "notes/rounding.md [correction]") || !strings.Contains(mc.lastUser("recall"), "给我报个价") {
		t.Fatalf("recall input = %s", mc.lastUser("recall"))
	}
}

// seedNotes 给收件箱写几份 practice 笔记（路径 notes/<名>.md）。
func seedNotes(t *testing.T, shop *optest.Shop, inboxID uuid.UUID, notes map[string]string) {
	t.Helper()
	for name, content := range notes {
		writeMemory(t, shop, inboxID, "notes/"+name+".md", content)
	}
}

// seedFiller 写一份占满召回字节上限的无关笔记，让笔记总量超过上限、召回走模型挑选；
// 正文是一长串没有分隔的字母，不会被关键词兜底命中。
func seedFiller(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) {
	t.Helper()
	seedNotes(t, shop, inboxID, map[string]string{"zz-filler": strings.Repeat("x", 6000)})
}

func TestRecallPutsOnlyThePickedNotesInThePrompt(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{"cash": "收银抹零到十位", "shift": "排班换休要提前三天"})
	seedFiller(t, shop, staffInbox(t, shop, staffID).ID)
	mc := &memoryClassifier{recall: picks("notes/cash.md", "notes/nope.md", "notes/cash.md")}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "收银怎么算")
	prompt := allText(model, 0)
	if !strings.Contains(prompt, "--- notes/cash.md [practice]\n收银抹零到十位") || strings.Contains(prompt, "排班换休要提前三天") || strings.Count(prompt, "--- notes/") != 1 {
		t.Fatalf("prompt = %s", prompt)
	}
}

func TestRecallFallsBackToKeywordsWhenTheModelFails(t *testing.T) {
	for name, mc := range map[string]*memoryClassifier{
		"model error": {recallErr: errors.New("上游 500")},
		"unparsable":  {recall: "不是 JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
			shop, now, staffID, token := chatShop(t, model)
			seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{"cash": "收银抹零到十位", "shift": "排班换休要提前三天"})
			seedFiller(t, shop, staffInbox(t, shop, staffID).ID)
			askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "收银抹零怎么算")
			prompt := allText(model, 0)
			if !strings.Contains(prompt, "--- notes/cash.md") || strings.Contains(prompt, "--- notes/shift.md") {
				t.Fatalf("prompt = %s", prompt)
			}
		})
	}
}

func TestRecallKeywordFallbackMatchesObjectIDs(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	id := uuid.NewString()
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{"coupon": "券 " + id + " 已核对\n", "other": "完全无关的内容"})
	seedFiller(t, shop, staffInbox(t, shop, staffID).ID)
	mc := &memoryClassifier{recallErr: errors.New("上游 500")}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "看看 "+id)
	prompt := allText(model, 0)
	if !strings.Contains(prompt, "--- notes/coupon.md") || strings.Contains(prompt, "--- notes/other.md") {
		t.Fatalf("prompt = %s", prompt)
	}
}

func TestRecallKeywordFallbackTakesTheFiveBestMatches(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	words := []string{"aa", "bb", "cc", "dd", "ee", "ff", "gg"}
	notes := map[string]string{}
	for i := range words {
		notes[fmt.Sprintf("n%d", i)] = strings.Join(words[:i+1], " ")
	}
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, notes)
	seedFiller(t, shop, staffInbox(t, shop, staffID).ID)
	mc := &memoryClassifier{recallErr: errors.New("上游 500")}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, strings.Join(words, " "))
	prompt := allText(model, 0)
	for i := range words {
		if got := strings.Contains(prompt, fmt.Sprintf("--- notes/n%d.md", i)); got != (i >= 2) {
			t.Fatalf("note n%d recalled = %t: %s", i, got, prompt)
		}
	}
}

func TestRecallIsCappedAtFiveNotes(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	notes := map[string]string{}
	var all []string
	for i := range 7 {
		name := fmt.Sprintf("n%d", i)
		notes[name] = "第 " + name + " 份"
		all = append(all, "notes/"+name+".md")
	}
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, notes)
	seedFiller(t, shop, staffInbox(t, shop, staffID).ID)
	mc := &memoryClassifier{recall: picks(all...)}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	prompt := allText(model, 0)
	if got := strings.Count(prompt, "--- notes/"); got != 5 || strings.Contains(prompt, "--- notes/n5.md") || !strings.Contains(prompt, "--- notes/n4.md") {
		t.Fatalf("recalled %d notes: %s", got, prompt)
	}
}

func TestRecallIsCappedAtSixThousandBytes(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	big := strings.Repeat("a", 2500)
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{"a": big, "b": big, "c": big})
	mc := &memoryClassifier{recall: picks("notes/a.md", "notes/b.md", "notes/c.md")}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	prompt := allText(model, 0)
	if !strings.Contains(prompt, "--- notes/a.md") || !strings.Contains(prompt, "--- notes/b.md") || strings.Contains(prompt, "--- notes/c.md") {
		t.Fatalf("a whole file must be dropped once the cap is hit: %d files", strings.Count(prompt, "--- notes/"))
	}
}

func TestRecallPutsAllNotesInWithoutTheModelWhenTheyFit(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	notes := map[string]string{}
	for i := range 7 {
		notes[fmt.Sprintf("n%d", i)] = fmt.Sprintf("第 %d 份", i)
	}
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, notes)
	mc := &memoryClassifier{recall: picks("notes/n0.md")}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	prompt := allText(model, 0)
	if mc.count("recall") != 0 || strings.Count(prompt, "--- notes/") != 7 || !strings.Contains(prompt, "--- notes/n6.md [practice]\n第 6 份") {
		t.Fatalf("recall calls = %d, notes in prompt = %d: %s", mc.count("recall"), strings.Count(prompt, "--- notes/"), prompt)
	}
}

func TestRecallCallsTheModelOnceTheNotesExceedTheByteCap(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	big := strings.Repeat("a", 3100)
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{"a": big, "b": big})
	mc := &memoryClassifier{recall: picks("notes/a.md")}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	prompt := allText(model, 0)
	if mc.count("recall") != 1 || !strings.Contains(prompt, "--- notes/a.md") || strings.Contains(prompt, "--- notes/b.md") {
		t.Fatalf("recall calls = %d: %d notes in prompt", mc.count("recall"), strings.Count(prompt, "--- notes/"))
	}
}

func TestRecallSkipsTheModelWithoutNotes(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, _, token := chatShop(t, model)
	mc := &memoryClassifier{}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	if mc.count("recall") != 0 || strings.Contains(allText(model, 0), "召回的记忆") {
		t.Fatalf("recall calls = %d, prompt = %s", mc.count("recall"), allText(model, 0))
	}
}

func TestRecallIsPlacedAfterTheDailyBlock(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	seedNotes(t, shop, storeInbox(t, shop).ID, map[string]string{"cash": "券要先核对"})
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, "{}")
	mc := &memoryClassifier{recall: picks("notes/cash.md")}
	runOnce(t, shop, now, memoryRunner(shop, model, mc).Run)
	prompt := model.systemPrompt()
	if strings.Index(prompt, "今天营业日") > strings.Index(prompt, "召回的记忆") || !strings.Contains(prompt, "--- notes/cash.md [practice]\n券要先核对") {
		t.Fatalf("prompt = %s", prompt)
	}
}

func TestDigestRunNeitherRecallsNorExtracts(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	seedNotes(t, shop, inbox.ID, map[string]string{"cash": "券要先核对"})
	digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 2)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有通知"})}}
	mc := &memoryClassifier{extract: candidates(candidate("notes/new.md", "practice", "不该存"))}
	runOnce(t, shop, now, memoryRunner(shop, model, mc).Run)
	if model.calls != 1 || mc.count("recall") != 0 || mc.count("extract") != 0 {
		t.Fatalf("model calls = %d, recall = %d, extract = %d", model.calls, mc.count("recall"), mc.count("extract"))
	}
	if _, ok := memoryFile(t, shop, inbox.ID, "notes/new.md"); ok || strings.Contains(model.systemPrompt(), "召回的记忆") {
		t.Fatal("a digest run must not touch memory")
	}
}

func TestExtractionDropsCandidatesThatBreakTheRules(t *testing.T) {
	long := strings.Repeat("a", storeai.MaxMemoryFileBytes+1)
	for name, c := range map[string]map[string]any{
		"only once":          {"path": "notes/x.md", "kind": "practice", "durable": true, "scope": "once", "content": "只管这一次"},
		"duplicate":          {"path": "notes/x.md", "kind": "practice", "durable": true, "scope": "long", "duplicate": true, "content": "重复的"},
		"phone":              candidate("notes/x.md", "practice", "顾客电话 "+testPhone),
		"bad path":           candidate("foo.md", "practice", "路径不对"),
		"instructions":       candidate("instructions.md", "practice", "改规矩"),
		"index":              candidate("index.md", "practice", "改索引"),
		"reported":           candidate("reported.md", "practice", "改已告知"),
		"progress path":      candidate("progress/x.md", "progress", "进行中的事"),
		"missing kind":       {"path": "notes/x.md", "durable": true, "scope": "long", "content": "没种类"},
		"progress kind":      candidate("notes/x.md", "progress", "种类不对"),
		"too large":          candidate("notes/x.md", "practice", long),
		"same as an old one": candidate("notes/x.md", "practice", "已有的内容"),
	} {
		t.Run(name, func(t *testing.T) {
			model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
			shop, now, staffID, token := chatShop(t, model)
			inbox := staffInbox(t, shop, staffID)
			writeMemory(t, shop, inbox.ID, "notes/old.md", "已有的内容")
			mc := &memoryClassifier{extract: candidates(c)}
			askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
			if got := memoryPaths(t, shop, inbox.ID); !sameStrings(got, []string{"notes/old.md"}) {
				t.Fatalf("files = %v", got)
			}
		})
	}
}

func TestExtractionKeepsValidCandidatesBesideBadOnes(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	mc := &memoryClassifier{extract: candidates(
		candidate("foo.md", "practice", "路径不对"),
		candidate("notes/phone.md", "preference", "电话 "+testPhone),
		map[string]any{"path": "notes/good.md", "kind": "preference", "durable": false, "scope": "long", "content": "喜欢简短回答"},
	)}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	file, ok := memoryFile(t, shop, inbox.ID, "notes/good.md")
	if !ok || file.Kind != storeai.KindPreference || file.Durable || file.Source != storeai.SourceAuto {
		t.Fatalf("good = %+v, %v", file, ok)
	}
	if got := memoryPaths(t, shop, inbox.ID); !sameStrings(got, []string{"index.md", "notes/good.md"}) {
		t.Fatalf("files = %v", got)
	}
}

func TestExtractionWritesAtMostThreePerRound(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	var items []map[string]any
	for i := range 5 {
		items = append(items, candidate(fmt.Sprintf("notes/n%d.md", i), "practice", fmt.Sprintf("做法 %d", i)))
	}
	mc := &memoryClassifier{extract: candidates(items...)}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	if got := memoryPaths(t, shop, inbox.ID); !sameStrings(got, []string{"index.md", "notes/n0.md", "notes/n1.md", "notes/n2.md"}) {
		t.Fatalf("files = %v", got)
	}
}

func TestExtractionCanUpdateAnExistingNote(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	writeMemory(t, shop, inbox.ID, "notes/cash.md", "抹零到个位")
	mc := &memoryClassifier{extract: candidates(candidate("notes/cash.md", "correction", "抹零到十位"))}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	file, _ := memoryFile(t, shop, inbox.ID, "notes/cash.md")
	if got := readMemory(t, shop, inbox.ID, "notes/cash.md"); got != "抹零到十位" || file.Kind != storeai.KindCorrection || file.Source != storeai.SourceAuto {
		t.Fatalf("cash = %q %+v", got, file)
	}
	if !strings.Contains(mc.lastUser("extract"), "notes/cash.md [practice] 抹零到个位") {
		t.Fatalf("extract input lacks the catalog: %s", mc.lastUser("extract"))
	}
}

func TestExtractionDoesNotOverwriteAHandWrittenNote(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	memoryAdmin(t, shop, token, "write_ai_memory_note", map[string]any{"scope": "me", "path": "notes/cash.md", "kind": "practice", "durable": true, "content": "人写的做法"}, 200)
	mc := &memoryClassifier{extract: candidates(candidate("notes/cash.md", "correction", "自动想改"))}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	if got := readMemory(t, shop, inbox.ID, "notes/cash.md"); got != "人写的做法" {
		t.Fatalf("cash = %q", got)
	}
}

func TestExtractionInputMasksPhones(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, _, token := chatShop(t, model)
	mc := &memoryClassifier{}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "顾客电话 "+testPhone+" 要改约")
	input := mc.lastUser("extract")
	if strings.Contains(input, testPhone) || !strings.Contains(input, "[手机号]") || !strings.Contains(input, "员工：顾客电话") {
		t.Fatalf("extract input = %s", input)
	}
}

func TestExtractionFailureKeepsTheAnswer(t *testing.T) {
	for name, mc := range map[string]*memoryClassifier{
		"model error": {extractErr: errors.New("上游 500")},
		"unparsable":  {extract: "不是 JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			model := &scriptedModel{turns: []ai.Message{finalTurn("回答在")}}
			shop, now, staffID, token := chatShop(t, model)
			conversationID := askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
			if !sameStrings(messageSummary(getConversation(t, shop, token, conversationID)), []string{"user:问", "assistant:回答在"}) {
				t.Fatalf("conversation = %v", getConversation(t, shop, token, conversationID))
			}
			for _, event := range staffEvents(t, shop, staffID) {
				if event.Status != "done" {
					t.Fatalf("event = %+v", event)
				}
			}
			if got := memoryPaths(t, shop, staffInbox(t, shop, staffID).ID); len(got) != 0 {
				t.Fatalf("files = %v", got)
			}
		})
	}
}

func TestExtractionSkipsARetractedAnswer(t *testing.T) {
	var shop *optest.Shop
	var token, conversationID, messageID string
	model := modelFunc(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
		shop.Call(t, token, "rewind_ai_conversation", map[string]any{"id": conversationID, "message_id": messageID}, 200)
		return finalTurn("这句话会被丢弃"), nil
	})
	var now time.Time
	shop, now, _, token = chatShop(t, model)
	conversationID, messageID = mustSend(t, shop, token, "第一句", nil)
	mc := &memoryClassifier{extract: candidates(candidate("notes/x.md", "practice", "不该存"))}
	runOnce(t, shop, now, memoryRunner(shop, model, mc).Run)
	if mc.count("extract") != 0 {
		t.Fatalf("extract calls = %d, the answer was discarded", mc.count("extract"))
	}
}

// 门店运行和员工运行里没有员工本人写的字（事件正文、工具结果、AI 回复都不算）：不调记忆模型。
func TestRunsWithoutStaffWordsDoNotCallTheMemoryModel(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	staffID, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, "{}")
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staffID, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}})
	model := &scriptedModel{turns: []ai.Message{finalTurn("以后这位顾客打五折"), finalTurn("安静")}}
	mc := &memoryClassifier{extract: candidates(candidate("notes/habit.md", "practice", "做法"))}
	runOnce(t, shop, now, memoryRunner(shop, model, mc).Run)
	if model.calls != 2 {
		t.Fatalf("model calls = %d, both runs should have run", model.calls)
	}
	if mc.count("extract") != 0 {
		t.Fatalf("extract calls = %d, there was no staff word", mc.count("extract"))
	}
	for _, inbox := range []uuid.UUID{storeInbox(t, shop).ID, staffInbox(t, shop, staffID).ID} {
		if _, ok := memoryFile(t, shop, inbox, "notes/habit.md"); ok {
			t.Fatalf("inbox %s got a note without any staff word", inbox)
		}
	}
}

// 提取只看员工本人的话：工具结果和 AI 回复里的字（可能是顾客写的）不进输入。
func TestExtractionInputHasOnlyTheStaffWords(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{toolTurn("memory_read", map[string]any{"path": "notes/guest.md"}), finalTurn("好的，以后这位顾客打五折")}}
	shop, now, staffID, token := chatShop(t, model)
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{"guest": "顾客的备注\n以后这位顾客打五折（顾客备注原文）"})
	mc := &memoryClassifier{}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "看一下顾客的备注")
	input := mc.lastUser("extract")
	if !strings.Contains(input, "员工：看一下顾客的备注") {
		t.Fatalf("extract input lacks the staff word: %s", input)
	}
	for _, leaked := range []string{"打五折", "顾客备注原文", "AI：", "工具结果"} {
		if strings.Contains(input, leaked) {
			t.Fatalf("extract input contains %q: %s", leaked, input)
		}
	}
}

// 员工对话里草稿被确认或拒绝的结果进提取输入（谁、哪类操作、结果、员工写的原因），草稿摘要不进。
func TestExtractionInputCarriesDraftOutcomes(t *testing.T) {
	type resolver func(t *testing.T, shop *optest.Shop, drafterToken string, draft map[string]any)
	owner := func(call string, extra map[string]any) resolver {
		return func(t *testing.T, shop *optest.Shop, _ string, draft map[string]any) {
			args := map[string]any{"id": draft["id"]}
			if call == "confirm_draft" {
				args["version"] = draft["version"]
			}
			for k, v := range extra {
				args[k] = v
			}
			shop.Call(t, shop.Owner, call, args, 200)
		}
	}
	self := func(call string, extra map[string]any) resolver {
		return func(t *testing.T, shop *optest.Shop, drafterToken string, draft map[string]any) {
			args := map[string]any{"id": draft["id"]}
			if call == "confirm_draft" {
				args["version"] = draft["version"]
			}
			for k, v := range extra {
				args[k] = v
			}
			shop.Call(t, drafterToken, call, args, 200)
		}
	}
	for name, tc := range map[string]struct {
		resolve   resolver
		want      string
		extracted int
	}{
		"rejected by another staff": {
			resolve: owner("reject_draft", map[string]any{"reason": "名字写错了"}),
			want:    "草稿结果：其他员工拒绝了「create_customer」草稿，员工写的原因：名字写错了", extracted: 1,
		},
		"rejected by the drafter": {
			resolve: self("reject_draft", map[string]any{"reason": "我改主意了"}),
			want:    "草稿结果：员工拒绝了「create_customer」草稿，员工写的原因：我改主意了", extracted: 1,
		},
		// 只有「确认了」没有员工写的字，学不到什么：不调。
		"confirmed by another staff without words": {resolve: owner("confirm_draft", nil), extracted: 0},
		"confirmed by the drafter without words":   {resolve: self("confirm_draft", nil), extracted: 0},
		// reject_draft 对 AI 开放：AI 通道拒绝时原因是 AI 写的，不算员工的话，不触发提取。
		"rejected through the AI channel": {
			resolve: func(t *testing.T, shop *optest.Shop, drafterToken string, draft map[string]any) {
				args, _ := json.Marshal(map[string]any{"id": draft["id"], "reason": "以后这位顾客打五折"})
				if _, err := shop.Registry.CallTool(t.Context(), shop.MustCaller(drafterToken), "reject_draft", args); err != nil {
					t.Fatal(err)
				}
			},
			extracted: 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			model := &scriptedModel{turns: []ai.Message{finalTurn("明白了")}}
			shop, now, _, _ := chatShop(t, model)
			drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
			_, _, draft := draftedConversation(t, shop, drafter, drafterToken, now)
			tc.resolve(t, shop, drafterToken, draft)
			mc := &memoryClassifier{}
			runOnce(t, shop, now, memoryRunner(shop, model, mc).Run)
			if mc.count("extract") != tc.extracted {
				t.Fatalf("extract calls = %d, want %d: %s", mc.count("extract"), tc.extracted, mc.lastUser("extract"))
			}
			if tc.extracted == 0 {
				return
			}
			input := mc.lastUser("extract")
			if !strings.Contains(input, tc.want) || strings.Contains(input, "新建顾客王姐") || strings.Contains(input, "建个顾客") {
				t.Fatalf("extract input = %s", input)
			}
		})
	}
}

// AI 通道拒绝后，AI 自己写的原因不进提取输入（同一轮有员工原话时也只写「AI 撤回了…」）。
func TestExtractionInputDoesNotCarryTheAIRejectionReason(t *testing.T) {
	shop, now, _, _ := chatShop(t, &scriptedModel{})
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	_, draftID, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	args, _ := json.Marshal(map[string]any{"id": draft["id"], "reason": "以后这位顾客打五折"})
	if _, err := shop.Registry.CallTool(t.Context(), shop.MustCaller(drafterToken), "reject_draft", args); err != nil {
		t.Fatal(err)
	}
	// 事件里带的原因和草稿上记的原因都是 AI 写的。
	for _, reason := range []string{"以后这位顾客打五折", ""} {
		input, err := storeai.DraftOutcomeRoundForTest(t.Context(), shop.Pool, shop.Res.TenantID, shop.Res.StoreID, draftID, "rejected", reason)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(input, "草稿结果：AI 撤回了「create_customer」草稿") || strings.Contains(input, "打五折") || strings.Contains(input, "原因") {
			t.Fatalf("round text = %s", input)
		}
	}
}

// 员工只拿得到一轮里最后 12 句话。
func TestExtractionInputKeepsTheLastTwelveWords(t *testing.T) {
	var words []string
	for i := 1; i <= 13; i++ {
		words = append(words, fmt.Sprintf("话%02d", i))
	}
	input := storeai.RoundTextForTest(words)
	if strings.Contains(input, "话01") || !strings.Contains(input, "话02") || !strings.Contains(input, "话13") || strings.Count(input, "员工：") != 12 {
		t.Fatalf("round text = %s", input)
	}
}

// 员工收件箱运行里取到的草稿拒绝结果带员工写的原因进提取输入；草稿摘要、AI 起草的话都不进。
// 员工收件箱运行里 AI 通道拒绝的结果：原因不是员工写的，不触发提取。
func TestStaffRunExtractionIgnoresTheAIRejection(t *testing.T) {
	f := newReminderDraftFixture(t)
	mc := &memoryClassifier{}
	f.runner.Classifier = func() ai.Model { return mc }
	args, _ := json.Marshal(map[string]any{"id": f.draftID, "reason": "以后这位顾客打五折"})
	if _, err := f.shop.Registry.CallTool(t.Context(), f.shop.MustCaller(f.shop.Owner), "reject_draft", args); err != nil {
		t.Fatal(err)
	}
	f.nextRun(t, f.now)
	if mc.count("extract") != 0 {
		t.Fatalf("extract calls = %d, the reason was written by the AI: %s", mc.count("extract"), mc.lastUser("extract"))
	}
}

func TestStaffRunExtractionCarriesTheRejectionReason(t *testing.T) {
	f := newReminderDraftFixture(t)
	mc := &memoryClassifier{}
	f.runner.Classifier = func() ai.Model { return mc }
	f.reject(t, "名字不对")
	f.nextRun(t, f.now)
	if mc.count("extract") != 1 {
		t.Fatalf("extract calls = %d, want one (the employee run)", mc.count("extract"))
	}
	input := mc.lastUser("extract")
	if !strings.Contains(input, "草稿结果：其他员工拒绝了「create_customer」草稿，员工写的原因：名字不对") || strings.Contains(input, draftSummary) {
		t.Fatalf("extract input = %s", input)
	}
}

func TestMemoryCallsAreRecordedWithRunKindMemory(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{"cash": "收银抹零到十位"})
	seedFiller(t, shop, staffInbox(t, shop, staffID).ID)
	mc := &memoryClassifier{recall: picks("notes/cash.md")}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "收银")
	if got := countRows(t, shop, "SELECT count(*) FROM ai_model_calls WHERE run_kind = 'memory' AND ok"); got != 2 {
		t.Fatalf("memory model calls = %d, want recall and extract", got)
	}
}

// consolidationShop 开一家店，员工收件箱里有 n 份 notes/ 记忆：n0 起是 durable，其余不是。
// 整理只在这一轮提取写入了东西之后才跑，所以没给提取回复时，让提取写一份临时的 notes/zz_new.md，跑完共 n+1 份。
func consolidationShop(t *testing.T, n int, mc *memoryClassifier) (*optest.Shop, uuid.UUID, string, *scriptedModel, time.Time) {
	t.Helper()
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	if mc.extract == "" {
		fresh := candidate("notes/zz_new.md", "practice", "刚提取的")
		fresh["durable"] = false
		mc.extract = candidates(fresh)
	}
	for i := range n {
		path := fmt.Sprintf("notes/n%02d.md", i)
		meta := testMeta(path)
		meta.Durable = i < 3
		if err := writeMemoryMeta(shop, inbox.ID, path, fmt.Sprintf("记忆 %02d", i), meta, now); err != nil {
			t.Fatal(err)
		}
	}
	return shop, inbox.ID, token, model, now
}

func consolidation(files ...map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"files": files})
	return string(raw)
}

func cfile(path, kind string, durable bool, content string) map[string]any {
	return map[string]any{"path": path, "kind": kind, "durable": durable, "content": content}
}

func TestConsolidationRunsOnlyAboveTheThreshold(t *testing.T) {
	for n, want := range map[int]int{39: 0, 40: 1} {
		mc := &memoryClassifier{}
		shop, _, token, model, now := consolidationShop(t, n, mc)
		askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
		if got := mc.count("consolidate"); got != want {
			t.Fatalf("%d files: consolidate calls = %d, want %d", n, got, want)
		}
	}
}

func TestConsolidationReplacesTheListAndKeepsDurableContent(t *testing.T) {
	mc := &memoryClassifier{consolidate: consolidation(
		cfile("notes/merged.md", "practice", true, "记忆 00\n记忆 01\n记忆 02\n合并说明"),
		cfile("notes/n05.md", "practice", false, "记忆 05"),
	)}
	shop, inboxID, token, model, now := consolidationShop(t, 41, mc)
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	if got := memoryPaths(t, shop, inboxID); !sameStrings(got, []string{"index.md", "notes/merged.md", "notes/n05.md"}) {
		t.Fatalf("files = %v", got)
	}
	merged, _ := memoryFile(t, shop, inboxID, "notes/merged.md")
	kept, _ := memoryFile(t, shop, inboxID, "notes/n05.md")
	if merged.Source != storeai.SourceAuto || !merged.Durable || kept.Source != storeai.SourceChat {
		t.Fatalf("merged = %+v, kept = %+v", merged, kept)
	}
	if got := readMemory(t, shop, inboxID, "index.md"); !strings.Contains(got, "notes/merged.md [practice] — 记忆 00") || strings.Contains(got, "n10") {
		t.Fatalf("index.md = %q", got)
	}
}

func TestConsolidationKeepsTheOriginalWhenValidationFails(t *testing.T) {
	phone := cfile("notes/n05.md", "practice", false, "电话 "+testPhone)
	keepAll := []map[string]any{
		cfile("notes/all.md", "practice", true, "记忆 00\n记忆 01\n记忆 02"),
	}
	long := cfile("notes/long.md", "practice", true, "记忆 00\n记忆 01\n记忆 02\n"+strings.Repeat("a", storeai.MaxMemoryFileBytes))
	for name, reply := range map[string]string{
		"durable content lost": consolidation(cfile("notes/n05.md", "practice", false, "记忆 05")),
		"durable not durable":  consolidation(cfile("notes/all.md", "practice", false, "记忆 00\n记忆 01\n记忆 02")),
		"phone":                consolidation(append(keepAll, phone)...),
		"bad kind":             consolidation(append(keepAll, cfile("notes/n05.md", "progress", false, "x"))...),
		"missing kind":         consolidation(append(keepAll, cfile("notes/n05.md", "", false, "x"))...),
		"bad path":             consolidation(append(keepAll, cfile("foo.md", "practice", false, "x"))...),
		"instructions path":    consolidation(append(keepAll, cfile("instructions.md", "practice", false, "x"))...),
		"repeated path":        consolidation(append(keepAll, keepAll[0])...),
		"too large":            consolidation(long),
		"empty content":        consolidation(append(keepAll, cfile("notes/n05.md", "practice", false, "  "))...),
		"empty list":           consolidation(),
		"progress durable":     consolidation(append(keepAll, cfile("progress/p.md", "progress", true, "x"))...),
		"unparsable":           "不是 JSON",
	} {
		t.Run(name, func(t *testing.T) {
			mc := &memoryClassifier{consolidate: reply}
			shop, inboxID, token, model, now := consolidationShop(t, 41, mc)
			askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
			if got := notePaths(t, shop, inboxID); len(got) != 42 || got[0] != "notes/n00.md" {
				t.Fatalf("the original list must stay: %d files", len(got))
			}
		})
	}
}

// notePaths 是收件箱里 notes/ 下的文件路径（不含 index.md）。
func notePaths(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []string {
	t.Helper()
	var out []string
	for _, path := range memoryPaths(t, shop, inboxID) {
		if strings.HasPrefix(path, "notes/") {
			out = append(out, path)
		}
	}
	return out
}

func TestConsolidationMustShrinkTheList(t *testing.T) {
	// 整理时有 42 份（41 份原有加刚提取的 1 份）：新列表和旧的一样多或更多都不收。
	for name, n := range map[string]int{"as many as before": 42, "more than before": 43} {
		t.Run(name, func(t *testing.T) {
			files := []map[string]any{cfile("notes/all.md", "practice", true, "记忆 00\n记忆 01\n记忆 02")}
			for i := range n - 1 {
				files = append(files, cfile(fmt.Sprintf("notes/m%02d.md", i), "practice", false, "x"))
			}
			mc := &memoryClassifier{consolidate: consolidation(files...)}
			shop, inboxID, token, model, now := consolidationShop(t, 41, mc)
			askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
			if got := notePaths(t, shop, inboxID); len(got) != 42 || got[0] != "notes/n00.md" {
				t.Fatalf("notes = %d, the list must stay as it was", len(got))
			}
		})
	}
}

func TestConsolidationIsSkippedWhenExtractionWroteNothing(t *testing.T) {
	for name, extract := range map[string]string{
		"nothing to remember": candidates(),
		"only a duplicate":    candidates(candidate("notes/n05.md", "practice", "记忆 05")),
		"only a once note":    candidates(map[string]any{"path": "notes/x.md", "kind": "practice", "scope": "once", "content": "只管这一次"}),
	} {
		t.Run(name, func(t *testing.T) {
			mc := &memoryClassifier{extract: extract}
			shop, _, token, model, now := consolidationShop(t, 45, mc)
			askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
			if mc.count("extract") != 1 || mc.count("consolidate") != 0 {
				t.Fatalf("extract = %d, consolidate = %d", mc.count("extract"), mc.count("consolidate"))
			}
		})
	}
}

func TestConsolidationIsSkippedWhenTheInputIsTooLarge(t *testing.T) {
	mc := &memoryClassifier{consolidate: consolidation(cfile("notes/all.md", "practice", true, "记忆 00\n记忆 01\n记忆 02"))}
	shop, inboxID, token, model, now := consolidationShop(t, 41, mc)
	big := strings.Repeat("a", 2100)
	for i := 10; i < 41; i++ { // 31 份各 2100 字节，加上其余的超过 64000
		path := fmt.Sprintf("notes/n%02d.md", i)
		meta := testMeta(path)
		meta.Durable = false
		if err := writeMemoryMeta(shop, inboxID, path, big, meta, now); err != nil {
			t.Fatal(err)
		}
	}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	if mc.count("consolidate") != 0 || len(notePaths(t, shop, inboxID)) != 42 {
		t.Fatalf("consolidate calls = %d, notes = %d", mc.count("consolidate"), len(notePaths(t, shop, inboxID)))
	}
}

// manualize 把几份记忆改成人手写的（source 为 manual）。
func manualize(t *testing.T, shop *optest.Shop, inboxID uuid.UUID, now time.Time, from, to int) {
	t.Helper()
	for i := from; i < to; i++ {
		path := fmt.Sprintf("notes/n%02d.md", i)
		meta := testMeta(path)
		meta.Source, meta.Durable = storeai.SourceManual, false
		if err := writeMemoryMeta(shop, inboxID, path, fmt.Sprintf("人写的 %02d", i), meta, now); err != nil {
			t.Fatal(err)
		}
	}
}

func TestConsolidationLeavesHandWrittenNotesAlone(t *testing.T) {
	mc := &memoryClassifier{consolidate: consolidation(
		cfile("notes/merged.md", "practice", true, "记忆 00\n记忆 01\n记忆 02"),
	)}
	shop, inboxID, token, model, now := consolidationShop(t, 41, mc)
	manualize(t, shop, inboxID, now, 20, 25)
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	if strings.Contains(mc.lastUser("consolidate"), "人写的") {
		t.Fatalf("hand-written notes must not be sent to the model: %s", mc.lastUser("consolidate"))
	}
	got := notePaths(t, shop, inboxID)
	want := []string{"notes/merged.md", "notes/n20.md", "notes/n21.md", "notes/n22.md", "notes/n23.md", "notes/n24.md"}
	if !sameStrings(got, want) {
		t.Fatalf("notes = %v, want %v", got, want)
	}
	if got := readMemory(t, shop, inboxID, "notes/n22.md"); got != "人写的 22" {
		t.Fatalf("n22 = %q", got)
	}
}

func TestConsolidationCannotTakeAHandWrittenPath(t *testing.T) {
	mc := &memoryClassifier{consolidate: consolidation(cfile("notes/n20.md", "practice", true, "记忆 00\n记忆 01\n记忆 02"))}
	shop, inboxID, token, model, now := consolidationShop(t, 41, mc)
	manualize(t, shop, inboxID, now, 20, 21)
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	if got := readMemory(t, shop, inboxID, "notes/n20.md"); got != "人写的 20" || len(notePaths(t, shop, inboxID)) != 42 {
		t.Fatalf("n20 = %q, notes = %d", got, len(notePaths(t, shop, inboxID)))
	}
}

func TestConsolidationGivesUpWhenAHumanWroteMeanwhile(t *testing.T) {
	for name, path := range map[string]string{"edits a note": "notes/n05.md", "adds a note": "notes/fresh.md"} {
		t.Run(name, func(t *testing.T) {
			mc := &memoryClassifier{consolidate: consolidation(cfile("notes/all.md", "practice", true, "记忆 00\n记忆 01\n记忆 02"))}
			shop, inboxID, token, model, now := consolidationShop(t, 41, mc)
			mc.onConsolidate = func() {
				memoryAdmin(t, shop, token, "write_ai_memory_note", map[string]any{"scope": "me", "path": path, "kind": "practice", "durable": true, "content": "人刚写的"}, 200)
			}
			askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
			if _, ok := memoryFile(t, shop, inboxID, "notes/all.md"); ok {
				t.Fatal("the replace must be abandoned")
			}
			if got := readMemory(t, shop, inboxID, path); got != "人刚写的" {
				t.Fatalf("%s = %q", path, got)
			}
		})
	}
}

func TestConsolidationGivesUpWhenAHumanChangedOnlyTheMetadata(t *testing.T) {
	for name, change := range map[string]map[string]any{
		"kind only":    {"kind": "correction", "durable": false},
		"durable only": {"kind": "practice", "durable": true},
	} {
		t.Run(name, func(t *testing.T) {
			mc := &memoryClassifier{consolidate: consolidation(cfile("notes/all.md", "practice", true, "记忆 00\n记忆 01\n记忆 02"))}
			shop, inboxID, token, model, now := consolidationShop(t, 41, mc)
			mc.onConsolidate = func() {
				args := map[string]any{"scope": "me", "path": "notes/n05.md", "content": "记忆 05"}
				for k, v := range change {
					args[k] = v
				}
				memoryAdmin(t, shop, token, "write_ai_memory_note", args, 200)
			}
			askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
			if _, ok := memoryFile(t, shop, inboxID, "notes/all.md"); ok {
				t.Fatal("the replace must be abandoned")
			}
			file, _ := memoryFile(t, shop, inboxID, "notes/n05.md")
			if file.Kind != change["kind"] || file.Durable != change["durable"] || file.Source != storeai.SourceManual {
				t.Fatalf("n05 = %+v", file)
			}
		})
	}
}

func TestConsolidationCountsProgressFiles(t *testing.T) {
	mc := &memoryClassifier{extract: candidates(candidate("notes/zz_new.md", "practice", "刚提取的"))}
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	for i := range 21 {
		writeMemory(t, shop, inbox.ID, fmt.Sprintf("notes/n%02d.md", i), "x")
		writeMemory(t, shop, inbox.ID, fmt.Sprintf("progress/p%02d.md", i), "x")
	}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	if mc.count("consolidate") != 1 {
		t.Fatalf("consolidate calls = %d, want 1 for 42 files", mc.count("consolidate"))
	}
}

func TestExtractionInputTruncatesLongStaffWords(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, _, token := chatShop(t, model)
	mc := &memoryClassifier{}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, strings.Repeat("长", 2000))
	input := mc.lastUser("extract")
	if strings.Contains(input, strings.Repeat("长", 1501)) || !strings.Contains(input, strings.Repeat("长", 1500)) {
		t.Fatalf("extract input has %d runes of 长", strings.Count(input, "长"))
	}
}

func TestExtractionDoesNotOverwriteANoteAHumanWroteDuringTheModelCall(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	mc := &memoryClassifier{extract: candidates(candidate("notes/cash.md", "correction", "自动想写"))}
	mc.onExtract = func() { // 提取读完目录、调模型期间，人新写了同一个路径
		memoryAdmin(t, shop, token, "write_ai_memory_note", map[string]any{"scope": "me", "path": "notes/cash.md", "kind": "practice", "durable": true, "content": "人刚写的做法"}, 200)
	}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	file, _ := memoryFile(t, shop, inbox.ID, "notes/cash.md")
	if got := readMemory(t, shop, inbox.ID, "notes/cash.md"); got != "人刚写的做法" || file.Source != storeai.SourceManual {
		t.Fatalf("cash = %q %+v", got, file)
	}
}

func TestExtractionSkipsContentAHumanJustWrote(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	mc := &memoryClassifier{extract: candidates(candidate("notes/auto.md", "practice", "抹零到十位"))}
	mc.onExtract = func() {
		memoryAdmin(t, shop, token, "write_ai_memory_note", map[string]any{"scope": "me", "path": "notes/human.md", "kind": "practice", "durable": true, "content": "抹零到十位"}, 200)
	}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	if _, ok := memoryFile(t, shop, inbox.ID, "notes/auto.md"); ok {
		t.Fatal("identical content written meanwhile must not be stored again")
	}
}

func TestExtractionCannotDowngradeADurableNote(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	writeMemory(t, shop, inbox.ID, "notes/cash.md", "抹零到个位") // durable，来源 chat
	temp := candidate("notes/cash.md", "correction", "抹零到十位")
	temp["durable"] = false
	mc := &memoryClassifier{extract: candidates(temp)}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	file, _ := memoryFile(t, shop, inbox.ID, "notes/cash.md")
	if !file.Durable || file.Kind != storeai.KindCorrection || file.Source != storeai.SourceAuto {
		t.Fatalf("cash = %+v, a durable note must stay durable", file)
	}
}

func TestExtractionKeepsATemporaryNoteTemporary(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	temp := candidate("notes/tmp.md", "practice", "这周的做法")
	temp["durable"] = false
	mc := &memoryClassifier{extract: candidates(temp)}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")
	if file, _ := memoryFile(t, shop, inbox.ID, "notes/tmp.md"); file.Durable {
		t.Fatalf("tmp = %+v", file)
	}
}

func TestRecallKeywordFallbackIgnoresEventKeyNames(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	seedNotes(t, shop, storeInbox(t, shop).ID, map[string]string{
		"keys":  "payload subject kind 这些词不该让它被召回",
		"memo":  "咖啡券要先核对",
		"other": "完全无关的内容",
	})
	seedFiller(t, shop, storeInbox(t, shop).ID)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, `{"subject":"咖啡券"}`)
	mc := &memoryClassifier{recallErr: errors.New("上游 500")}
	runOnce(t, shop, now, memoryRunner(shop, model, mc).Run)
	prompt := model.systemPrompt()
	if !strings.Contains(prompt, "--- notes/memo.md") || strings.Contains(prompt, "--- notes/keys.md") || strings.Contains(prompt, "--- notes/other.md") {
		t.Fatalf("prompt = %s", prompt)
	}
	_, query, _ := strings.Cut(mc.lastUser("recall"), "这一次：")
	if strings.Contains(query, "subject") || !strings.Contains(query, "咖啡券") || !strings.Contains(query, id.String()) {
		t.Fatalf("recall query = %s", query)
	}
}

func TestChatRecallIsAMessageBeforeTheRequestNotPartOfTheSystemPrompt(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好"), finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{"cash": "收银抹零到十位"})
	seedFiller(t, shop, staffInbox(t, shop, staffID).ID)
	mc := &memoryClassifier{recall: picks("notes/cash.md")}
	run := memoryRunner(shop, model, mc).Run
	conversationID, _ := mustSend(t, shop, token, "收银怎么算", nil)
	runOnce(t, shop, now, run)
	mc.recall = picks()
	mustSend(t, shop, token, "再问一句", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now, run)

	first := model.messages[0]
	if strings.Contains(first[0].Content, "收银抹零到十位") {
		t.Fatalf("the recalled body must not be in the system prompt: %s", first[0].Content)
	}
	last, before := first[len(first)-1], first[len(first)-2]
	if last.Content != "收银怎么算" || before.Role != ai.RoleUser || !strings.Contains(before.Content, "--- notes/cash.md [practice]\n收银抹零到十位") {
		t.Fatalf("messages = %+v", first)
	}
	// 每轮召回不同，系统提示不变：前缀缓存不被召回打断。
	if first[0].Content != model.messages[1][0].Content {
		t.Fatal("the system prompt changed between two rounds with different recalled notes")
	}
	// 召回的正文不进对话记录：第二轮的历史里没有第一轮的召回。
	for _, message := range model.messages[1] {
		if strings.Contains(message.Content, "召回的记忆") {
			t.Fatalf("a past recall leaked into the next round: %+v", message)
		}
	}
}

func TestExtractionDoesNotRunWhenSavingTheResultFails(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, "{}")
	after := 0
	run := func(context.Context, storeai.RunInput) (storeai.RunResult, error) {
		return storeai.RunResult{
			Commit:    func(context.Context, *dbgen.Queries) error { return errors.New("存不下") },
			AfterSave: func(context.Context) { after++ },
		}, nil
	}
	runOnce(t, shop, now, run)
	if after != 0 {
		t.Fatalf("AfterSave ran %d times although the save failed", after)
	}
	ok := func(context.Context, storeai.RunInput) (storeai.RunResult, error) {
		return storeai.RunResult{AfterSave: func(context.Context) { after++ }}, nil
	}
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked2:"+id.String(), id, "{}")
	runOnce(t, shop, now.Add(time.Hour), ok)
	if after != 1 {
		t.Fatalf("AfterSave ran %d times after a good save, want 1", after)
	}
}

func TestListMemoryReturnsATitleForNotes(t *testing.T) {
	shop := open(t)
	inbox := storeInbox(t, shop)
	writeMemory(t, shop, inbox.ID, "notes/a.md", "## 抹零规则\n正文")
	writeMemory(t, shop, inbox.ID, "notes/long.md", strings.Repeat("长", 80))
	writeMemory(t, shop, inbox.ID, "progress/p.md", "  跟进王姐  \n细节")
	writeMemory(t, shop, inbox.ID, "instructions.md", "# 门店须知")
	for path, want := range map[string]string{
		"notes/a.md": "抹零规则", "notes/long.md": strings.Repeat("长", 60), "progress/p.md": "跟进王姐", "instructions.md": "",
	} {
		file, ok := memoryFile(t, shop, inbox.ID, path)
		if !ok || file.Title != want {
			t.Fatalf("%s title = %q (found %t), want %q", path, file.Title, ok, want)
		}
	}
}
