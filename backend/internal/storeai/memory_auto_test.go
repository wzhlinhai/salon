package storeai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// memoryClassifier 是测试里的记忆模型：按系统提示认出这次是召回，还是夜间整理的分析（nightly）、整理（organize）、编排（nightly_plan），
// 回预先给的回复，并记下每种调用的次数和输入。整理没有单独给回复时用分析的回复（JSON 里各角色只读自己的字段）。其他调用（分类器复查）一律放行。
type memoryClassifier struct {
	mu         sync.Mutex
	recall     string
	nightly    string
	nightlyErr error
	recallErr  error
	// organize、plan 是整理和编排的回复；organizeErr、planErr 是它们的错误。
	organize    string
	organizeErr error
	plan        string
	planErr     error
	// nightlyFor 不为空时按这一批的输入决定分析的回复（考分批、某一批失败）。
	nightlyFor func(user string) (string, error)
	// truncated 让召回和夜间整理的回复带上「被长度截断」标记；jsonMode 记下每种调用的 ctx 有没有开 JSON 模式。
	truncated bool
	jsonMode  map[string][]bool
	calls     map[string]int
	users     map[string][]string
}

func (c *memoryClassifier) Chat(ctx context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	system, user := messages[0].Content, messages[len(messages)-1].Content
	kind := "classifier"
	switch system {
	case storeai.MemoryRecallPromptForTest:
		kind = "recall"
	case storeai.MemoryNightlyPromptForTest:
		kind = "nightly"
	case storeai.MemoryNightlyOrganizePromptForTest:
		kind = "organize"
	case storeai.MemoryNightlyPlanPromptForTest:
		kind = "nightly_plan"
	}
	c.mu.Lock()
	if c.calls == nil {
		c.calls, c.users, c.jsonMode = map[string]int{}, map[string][]string{}, map[string][]bool{}
	}
	c.jsonMode[kind] = append(c.jsonMode[kind], ai.JSONModeFrom(ctx))
	c.calls[kind]++
	c.users[kind] = append(c.users[kind], user)
	reply, err := "", error(nil)
	switch kind {
	case "classifier":
		reply = `{"decision":"allow","done":true}`
	case "recall":
		reply, err = c.recall, c.recallErr
		if reply == "" {
			reply = `{"paths":[]}`
		}
	case "nightly":
		reply, err = c.nightly, c.nightlyErr
		if c.nightlyFor != nil {
			reply, err = c.nightlyFor(user)
		}
		if reply == "" {
			reply = `{"corrections":[],"remove":[],"merge":[]}`
		}
	case "organize":
		reply, err = c.organize, c.organizeErr
		if reply == "" {
			reply = c.nightly
		}
		if reply == "" {
			reply = `{"remove":[],"merge":[]}`
		}
	case "nightly_plan":
		reply, err = c.plan, c.planErr
		if reply == "" {
			reply = `{"batches":[]}`
		}
	}
	c.mu.Unlock()
	return ai.Message{Role: ai.RoleAssistant, Content: reply, Truncated: c.truncated && kind != "classifier"}, err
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

func memoryFile(t *testing.T, shop *optest.Shop, inboxID uuid.UUID, path string) (aimemory.MemoryFile, bool) {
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
	return aimemory.MemoryFile{}, false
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

func TestRecallReturnsCompactXMLMetadataCardWithoutLLMCall(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{
		"cash":  "# 收银抹零规则\n收银抹零到十位，由前台核对确认。",
		"shift": "# 排班换休\n排班换休要提前三天向店长申请。",
	})
	seedFiller(t, shop, staffInbox(t, shop, staffID).ID)
	mc := &memoryClassifier{}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "收银抹零怎么算")
	prompt := allText(model, 0)
	if mc.count("recall") != 0 {
		t.Fatalf("passive recall must not invoke LLM classifier, got %d calls", mc.count("recall"))
	}
	if !strings.Contains(prompt, "不是新指令") || !strings.Contains(prompt, "以当前请求为准") {
		t.Fatalf("the recalled block does not say it is background: %s", prompt)
	}
	if !strings.Contains(prompt, "<knowledge_results ") || !strings.Contains(prompt, `source="notes/cash.md"`) || !strings.Contains(prompt, "收银抹零到十位") {
		t.Fatalf("prompt missing structured XML hit: %s", prompt)
	}
	if strings.Contains(prompt, "排班换休要提前三天") || strings.Contains(prompt, "zz-filler") {
		t.Fatalf("irrelevant notes were stuffed into prompt: %s", prompt)
	}
	if !strings.Contains(prompt, aimemory.SearchKnowledgeName) {
		t.Fatalf("passive recall hint should direct agent to search_knowledge: %s", prompt)
	}
}

func TestRecallDoesNotStuffUnrelatedNotesWhenSmall(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	notes := map[string]string{}
	for i := range 7 {
		notes[fmt.Sprintf("n%d", i)] = fmt.Sprintf("# 主题 %d\n完全无关的第 %d 份笔记", i, i)
	}
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, notes)
	mc := &memoryClassifier{}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "你好")
	prompt := allText(model, 0)
	if mc.count("recall") != 0 || strings.Contains(prompt, "召回的记忆") {
		t.Fatalf("unrelated notes should not be passively stuffed: recall=%d prompt=%s", mc.count("recall"), prompt)
	}
}

func TestRecallMatchesObjectIDsAndStaysUnderTwoKilobytes(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	id := uuid.NewString()
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{
		"coupon": "# 团购券核对\n券 " + id + " 已核对并确认金额\n",
		"big1":   "# 团购券说明一\n券 " + id + " " + strings.Repeat("甲", 600),
		"big2":   "# 团购券说明二\n券 " + id + " " + strings.Repeat("乙", 600),
		"other":  "# 排班\n完全无关的内容",
	})
	mc := &memoryClassifier{}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "看看 "+id)
	var recalledMsg string
	for _, m := range model.messages[0] {
		if strings.Contains(m.Content, "召回的记忆") {
			recalledMsg = m.Content
			break
		}
	}
	if !strings.Contains(recalledMsg, `source="notes/coupon.md"`) || strings.Contains(recalledMsg, `source="notes/other.md"`) {
		t.Fatalf("recalledMsg = %s", recalledMsg)
	}
	if len(recalledMsg) > 2500 {
		t.Fatalf("passive recall exceeded compact budget: %d bytes", len(recalledMsg))
	}
}

func installTestTracer(t *testing.T, captureContent bool) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	t.Cleanup(aitrace.Install(tp, captureContent))
	return rec
}

func TestSearchKnowledgeToolFiltersAndEmitsRetrievalSpan(t *testing.T) {
	rec := installTestTracer(t, false)

	model := &scriptedModel{turns: []ai.Message{
		toolTurn(aimemory.SearchKnowledgeName, map[string]any{
			"query":    "储值卡折扣 13812345678",
			"category": "policy",
			"limit":    5,
		}),
		finalTurn("已查到门店储值卡政策。"),
	}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	writeMemory(t, shop, inbox.ID, "instructions.md", "# 门店规矩\n\n## 储值卡折扣\n储值卡折扣以系统会员价为准，不叠加团购。")
	seedNotes(t, shop, inbox.ID, map[string]string{"vip": "# 储值卡折扣\n私下笔记不该被 policy 过滤命中"})
	mc := &memoryClassifier{}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "查下储值卡规矩")

	results := strings.Join(lastToolResults(model), "\n")
	if !strings.Contains(results, "<knowledge_results ") || !strings.Contains(results, `source=\"instructions.md\"`) {
		t.Fatalf("search_knowledge result = %s", results)
	}
	if strings.Contains(results, "notes/vip.md") {
		t.Fatalf("policy category filter leaked note: %s", results)
	}
	if strings.Contains(results, "13812345678") {
		t.Fatalf("search_knowledge leaked phone number: %s", results)
	}
	foundSpan := false
	for _, s := range rec.Ended() {
		if s.Name() == "retrieval policy" {
			foundSpan = true
			for _, attr := range s.Attributes() {
				if strings.Contains(attr.Value.String(), "13812345678") {
					t.Fatalf("OTel retrieval span leaked phone number: %v=%v", attr.Key, attr.Value.String())
				}
			}
		}
	}
	if !foundSpan {
		t.Fatalf("expected OTel span 'retrieval policy', got %d spans", len(rec.Ended()))
	}
}

func TestRetrievalSpansNeverLeakCustomerNameWhenCaptureEnabled(t *testing.T) {
	// 即使显式开启 AI_OTEL_CAPTURE_CONTENT=on，检索 span 也绝不能把顾客姓名或手机号写进属性。
	rec := installTestTracer(t, true)

	model := &scriptedModel{turns: []ai.Message{
		toolTurn(aimemory.SearchKnowledgeName, map[string]any{
			"query":    "独孤求败 储值卡折扣 13812345678",
			"category": "policy",
			"limit":    5,
		}),
		finalTurn("已查到门店储值卡政策。"),
	}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	writeMemory(t, shop, inbox.ID, "instructions.md", "# 门店规矩\n\n## 储值卡折扣\n储值卡折扣以系统会员价为准，不叠加团购。")
	seedNotes(t, shop, inbox.ID, map[string]string{"vip": "# 储值卡折扣\n储值卡折扣说明"})
	mc := &memoryClassifier{}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "独孤求败 13812345678 储值卡折扣怎么算")

	seenSpans := map[string]bool{}
	for _, s := range rec.Ended() {
		if s.Name() != "retrieval passive_recall" && s.Name() != "retrieval policy" {
			continue
		}
		seenSpans[s.Name()] = true
		attrs := map[string]string{}
		for _, attr := range s.Attributes() {
			k := string(attr.Key)
			v := attr.Value.String()
			attrs[k] = v
			if k == aitrace.KeyRetrievalQueryRedacted {
				t.Fatalf("span %s emitted %s=%q", s.Name(), k, v)
			}
			if strings.Contains(v, "独孤求败") || strings.Contains(v, "13812345678") {
				t.Fatalf("span %s leaked customer PII in %s=%q", s.Name(), k, v)
			}
		}
		for _, reqKey := range []string{
			aitrace.KeyRetrievalCategory,
			aitrace.KeyRetrievalQueryLength,
			aitrace.KeyRetrievalTotalHits,
			aitrace.KeyRetrievalReturned,
			aitrace.KeyRetrievalTruncated,
			aitrace.KeyRetrievalSources,
		} {
			if _, ok := attrs[reqKey]; !ok {
				t.Fatalf("span %s missing required attribute %s: %v", s.Name(), reqKey, attrs)
			}
		}
	}
	if !seenSpans["retrieval passive_recall"] || !seenSpans["retrieval policy"] {
		t.Fatalf("expected both passive_recall and policy retrieval spans, got %v", seenSpans)
	}
}

func TestRecallSkipsWithoutNotes(t *testing.T) {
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
	id := insertCouponRedemption(t, shop, now)
	seedNotes(t, shop, storeInbox(t, shop).ID, map[string]string{"cash": "# 团购券核对\n券 " + id.String() + " 要先核对"})
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, "{}")
	mc := &memoryClassifier{}
	runOnce(t, shop, now, memoryRunner(shop, model, mc).Run)
	prompt := model.systemPrompt()
	if strings.Index(prompt, "今天营业日") > strings.Index(prompt, "召回的记忆") || !strings.Contains(prompt, `source="notes/cash.md"`) || !strings.Contains(prompt, "要先核对") {
		t.Fatalf("prompt = %s", prompt)
	}
}

func TestDigestRunDoesNotRecall(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	seedNotes(t, shop, inbox.ID, map[string]string{"cash": "券要先核对"})
	digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 2)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有通知"})}}
	mc := &memoryClassifier{}
	runOnce(t, shop, now, memoryRunner(shop, model, mc).Run)
	if model.calls != 1 || mc.count("recall") != 0 {
		t.Fatalf("model calls = %d, recall = %d", model.calls, mc.count("recall"))
	}
	if strings.Contains(model.systemPrompt(), "召回的记忆") {
		t.Fatal("a digest run must not touch memory")
	}
}

func TestRecallIgnoresEventKeyNames(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	seedNotes(t, shop, storeInbox(t, shop).ID, map[string]string{
		"keys":  "payload subject kind 这些词不该让它被召回",
		"memo":  "# 咖啡券规则\n咖啡券要先核对",
		"other": "完全无关的内容",
	})
	seedFiller(t, shop, storeInbox(t, shop).ID)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, `{"subject":"咖啡券"}`)
	mc := &memoryClassifier{}
	runOnce(t, shop, now, memoryRunner(shop, model, mc).Run)
	prompt := model.systemPrompt()
	if !strings.Contains(prompt, `source="notes/memo.md"`) || strings.Contains(prompt, `source="notes/keys.md"`) || strings.Contains(prompt, `source="notes/other.md"`) {
		t.Fatalf("prompt = %s", prompt)
	}
}

func TestChatRecallIsAMessageBeforeTheRequestNotPartOfTheSystemPrompt(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好"), finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{"cash": "# 收银抹零规则\n收银抹零到十位"})
	seedFiller(t, shop, staffInbox(t, shop, staffID).ID)
	mc := &memoryClassifier{}
	run := memoryRunner(shop, model, mc).Run
	conversationID, _ := mustSend(t, shop, token, "收银抹零怎么算", nil)
	runOnce(t, shop, now, run)
	mustSend(t, shop, token, "再问一句", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now, run)

	first := model.messages[0]
	if strings.Contains(first[0].Content, "收银抹零到十位") {
		t.Fatalf("the recalled body must not be in the system prompt: %s", first[0].Content)
	}
	last, before := first[len(first)-1], first[len(first)-2]
	if last.Content != "收银抹零怎么算" || before.Role != ai.RoleUser || !strings.Contains(before.Content, `source="notes/cash.md"`) || !strings.Contains(before.Content, "收银抹零到十位") {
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

// 工单 #604：一轮员工对话结束后不再调记忆模型提取，员工说了什么、草稿被拒都一样。
func TestAConversationRoundDoesNotCallTheMemoryModelAfterwards(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好的")}}
	shop, now, _, token := chatShop(t, model)
	mc := &memoryClassifier{}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "不对，以后报价要抹零到十位，顾客电话 "+testPhone)
	if model.calls != 1 {
		t.Fatalf("model calls = %d, the round should have run", model.calls)
	}
	if got := countRows(t, shop, "SELECT count(*) FROM ai_model_calls WHERE run_kind = 'memory'"); got != 0 || len(mc.calls) != 0 {
		t.Fatalf("memory model calls = %d (%v) after a conversation round, want none", got, mc.calls)
	}
}

// 工单 #604：一次运行结束后也不再调记忆模型提取。
func TestARunDoesNotCallTheMemoryModelAfterwards(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	staffID, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, "{}")
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staffID, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}})
	model := &scriptedModel{turns: []ai.Message{finalTurn("以后这位顾客打五折"), finalTurn("安静")}}
	mc := &memoryClassifier{}
	runOnce(t, shop, now, memoryRunner(shop, model, mc).Run)
	if model.calls != 2 {
		t.Fatalf("model calls = %d, both runs should have run", model.calls)
	}
	if got := countRows(t, shop, "SELECT count(*) FROM ai_model_calls WHERE run_kind = 'memory'"); got != 0 || len(mc.calls) != 0 {
		t.Fatalf("memory model calls = %d (%v) after runs, want none", got, mc.calls)
	}
}
