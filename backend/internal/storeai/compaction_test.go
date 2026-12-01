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

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// isSummaryRequest 认出压缩摘要的请求：它的 system 提示是固定的摘要提示。
func isSummaryRequest(messages []ai.Message) bool {
	return len(messages) > 0 && strings.Contains(messages[0].Content, "压缩成一份结构化摘要")
}

func messageRunes(messages []ai.Message, tools []ops.Tool) int {
	raw, _ := json.Marshal(tools)
	total := len([]rune(string(raw)))
	for _, m := range messages {
		total += len([]rune(m.Content))
		for _, call := range m.ToolCalls {
			total += len([]rune(call.Name)) + len([]rune(call.Arguments))
		}
	}
	return total
}

func sessionMessages(t *testing.T, raw []byte) []ai.Message {
	t.Helper()
	var messages []ai.Message
	if err := json.Unmarshal(raw, &messages); err != nil {
		t.Fatal(err)
	}
	return messages
}

func TestStoreRunCompactsAndKeepsRawMessages(t *testing.T) {
	f := newLimitFixture(t)
	// 先跑一次量出「提示 + 事件 + 工具定义」本身的大小，窗口据此定，测试不随工具变多而失效。
	probe := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, probe).Run)
	base := messageRunes(probe.messages[0], probe.tools[0])

	id := insertCouponRedemption(t, f.shop, f.now)
	emitCouponEventForTest(t, f.shop, f.now, storeai.EventCouponRedeemed, "coupon_redeemed:"+id.String(), id, "{}")
	var mu sync.Mutex
	var summaryCalls int
	var regular [][]ai.Message
	big := func(r string) ai.Message {
		turn := countTurn(`{"key":"` + r + `"}`)
		turn.Content = strings.Repeat(r, 10000)
		return turn
	}
	// 丙轮的用量记的是压缩前的大上下文；压缩后它必须清掉，否则下一次运行又按它触发压缩。
	// 第 4 次调模型（压缩后）接着调工具：第 5 次调用前，旧用量若没清掉，会按它立刻再压缩一次。
	small := countTurn(`{"key":"d"}`)
	small.Content = strings.Repeat("丁", 3000)
	turns := []ai.Message{big("甲"), big("乙"), withUsage(big("丙"), int64(base+30000), 0, 10), small, finalTurn("办完")}
	model := modelFunc(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		mu.Lock()
		defer mu.Unlock()
		if isSummaryRequest(messages) {
			summaryCalls++
			return finalTurn("摘要：甲乙丙"), nil
		}
		regular = append(regular, append([]ai.Message(nil), messages...))
		return turns[len(regular)-1], nil
	})
	runner := newRunner(f.shop, model)
	runner.Compaction = ai.CompactConfig{Window: base + 26000, Reserve: 1000, KeepRecent: 12000}
	runOnce(t, f.shop, f.now, runner.Run)

	if summaryCalls != 1 || len(regular) != 5 {
		t.Fatalf("summary calls = %d, regular calls = %d", summaryCalls, len(regular))
	}
	// 压缩发生在第 4 次调模型前：发出去的是 system + 摘要 + 当前请求原文 + 保留的原文（乙、丙两轮），甲轮和事件消息只在摘要里。
	last := regular[3]
	if len(last) != 7 || last[1].Role != ai.RoleUser || last[1].Content != ai.SummaryPrefix+"摘要：甲乙丙" || last[2].Role != ai.RoleUser || !strings.HasPrefix(last[3].Content, "乙") || last[3].ToolCalls == nil {
		t.Fatalf("request after compaction = %d messages, second = %q", len(last), last[1].Content)
	}
	for _, m := range last {
		if strings.Contains(m.Content, "甲") && !strings.HasPrefix(m.Content, ai.SummaryPrefix) {
			t.Fatal("summarized raw message was sent again")
		}
	}
	for i, m := range last {
		if m.Role == ai.RoleTool && (i == 0 || last[i-1].ToolCalls == nil && last[i-1].Role != ai.RoleTool) {
			t.Fatalf("orphan tool message at %d", i)
		}
	}

	// 会话 JSON：原文一条没少，只多一条压缩记录。
	var stored []ai.Message
	for _, s := range allSessions(t, f.shop, storeInbox(t, f.shop).ID) {
		if s.SubjectID != nil && *s.SubjectID == id {
			stored = sessionMessages(t, s.Messages)
		}
	}
	raw, compactions := 0, 0
	for i, m := range stored {
		if m.Role == ai.RoleCompaction {
			compactions++
			if m.Summary != "摘要：甲乙丙" || m.FirstKept != 3 || !strings.HasPrefix(stored[m.FirstKept].Content, "乙") {
				t.Fatalf("compaction record %d = %+v", i, m)
			}
			continue
		}
		raw++
	}
	if compactions != 1 || raw != 10 {
		t.Fatalf("stored: %d compaction records, %d raw messages: %+v", compactions, raw, stored)
	}

	// 摘要调用照常记账，run_kind 是 compaction，归属同一个收件箱。
	kinds := map[string]int{}
	for _, row := range usageRows(t, f.shop) {
		kinds[row.RunKind]++
		if row.RunKind == "compaction" && (!row.OK || row.InboxID == nil || *row.InboxID != storeInbox(t, f.shop).ID) {
			t.Fatalf("compaction call row = %+v", row)
		}
	}
	if kinds["compaction"] != 1 {
		t.Fatalf("model call kinds = %v", kinds)
	}

	// 同一个会话的下一次运行：发摘要 + 保留的原文，不再带甲轮，也不重新压缩。
	later := f.now.Add(time.Hour)
	emitCouponEventForTest(t, f.shop, later, storeai.EventCouponUnlinked, "coupon_unlinked:"+id.String(), id, "{}")
	next := &scriptedModel{turns: []ai.Message{finalTurn("接上了")}}
	nextRunner := newRunner(f.shop, next)
	// 保留量调小：压缩前的用量若还留在会话里，这一次就会按它再压缩一次。
	nextRunner.Compaction = ai.CompactConfig{Window: runner.Compaction.Window, Reserve: 1000, KeepRecent: 5000}
	runOnce(t, f.shop, later, nextRunner.Run)
	if next.calls != 1 {
		t.Fatalf("next run model calls = %d", next.calls)
	}
	request := next.messages[0]
	if request[1].Content != ai.SummaryPrefix+"摘要：甲乙丙" || request[2].Role != ai.RoleUser || !strings.Contains(request[2].Content, "coupon_redeemed") || !strings.HasPrefix(request[3].Content, "乙") {
		t.Fatalf("next request starts with %q / %q / %q", request[1].Content, request[2].Content, request[3].Content)
	}
	for _, m := range request {
		if strings.HasPrefix(m.Content, "甲") {
			t.Fatal("next run sent a summarized raw message")
		}
	}
	compactions = 0
	for _, s := range allSessions(t, f.shop, storeInbox(t, f.shop).ID) {
		if s.SubjectID != nil && *s.SubjectID == id {
			for _, m := range sessionMessages(t, s.Messages) {
				if m.Role == ai.RoleCompaction {
					compactions++
				}
			}
		}
	}
	if compactions != 1 {
		t.Fatalf("compaction records after the next run = %d", compactions)
	}
}

// seedLongConversation 写一个有 total 条消息的会话：每条 4000 字（历史里单条的上限），总量远超测试里的窗口，不论工具定义多大都会压缩。
func seedLongConversation(t *testing.T, shop *optest.Shop, staffID uuid.UUID, now time.Time, total int) uuid.UUID {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	q := dbgen.New(tx)
	c, err := q.CreateAIConversation(context.Background(), dbgen.CreateAIConversationParams{
		TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, StaffID: staffID, Title: "很长的对话", CreatedAt: timestampValue(now.Add(-time.Hour)),
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range total {
		role := ai.RoleUser
		if i%2 == 1 {
			role = ai.RoleAssistant
		}
		if _, err := q.AddAIConversationMessage(context.Background(), dbgen.AddAIConversationMessageParams{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, ConversationID: c.ID, Role: role,
			Content: fmt.Sprintf("第%03d条", i) + strings.Repeat("字", 3990), DraftIds: []uuid.UUID{},
			CreatedAt: timestampValue(now.Add(-time.Hour + time.Duration(i)*time.Second)),
		}); err != nil {
			t.Fatal(err)
		}
	}
	dbtest.Commit(t, tx)
	return c.ID
}

func TestChatCompactsAcrossQuestions(t *testing.T) {
	var mu sync.Mutex
	var summaryCalls int
	var asked [][]ai.Message
	model := modelFunc(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		mu.Lock()
		defer mu.Unlock()
		if isSummaryRequest(messages) {
			summaryCalls++
			return finalTurn("摘要：之前聊过很多"), nil
		}
		asked = append(asked, append([]ai.Message(nil), messages...))
		return finalTurn("好的"), nil
	})
	shop, now, staffID, token := chatShop(t, model)
	const total = 100
	c := seedLongConversation(t, shop, staffID, now, total)
	conversationID := c.String()

	runner := newRunner(shop, model)
	runner.Compaction = ai.CompactConfig{Window: 300000, Reserve: 1000, KeepRecent: 100000}
	mustSend(t, shop, token, "继续", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now, runner.Run)

	if summaryCalls != 1 || len(asked) != 1 {
		t.Fatalf("summary calls = %d, chat calls = %d", summaryCalls, len(asked))
	}
	request := asked[0]
	if request[1].Role != ai.RoleUser || request[1].Content != ai.SummaryPrefix+"摘要：之前聊过很多" || request[len(request)-1].Content != "继续" {
		t.Fatalf("request = %d messages, second = %.40q", len(request), request[1].Content)
	}
	if strings.HasPrefix(request[2].Content, "第000条") || len(request) > 40 {
		t.Fatalf("raw messages were not cut: %d messages, first kept %.20q", len(request), request[2].Content)
	}

	// 压缩记录进了会话消息表：一条，first_kept_ordinal 指向请求里第一条保留的原文。
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	var count int
	var firstKept int64
	var summary string
	err := tx.QueryRow(context.Background(), `SELECT count(*), coalesce(max(first_kept_ordinal),0), coalesce(max(content),'') FROM ai_conversation_messages WHERE conversation_id = $1 AND role = 'compaction'`, c).Scan(&count, &firstKept, &summary)
	var keptContent string
	if err == nil {
		err = tx.QueryRow(context.Background(), `SELECT content FROM ai_conversation_messages WHERE conversation_id = $1 AND ordinal = $2`, c, firstKept).Scan(&keptContent)
	}
	dbtest.Rollback(t, tx)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || summary != "摘要：之前聊过很多" || keptContent != request[2].Content {
		t.Fatalf("compaction rows = %d, summary %q, first kept %.20q", count, summary, keptContent)
	}

	// 历史会话页面仍是全部原文（100 条 + 提问 + 回答），看不到压缩记录。
	conversation := getConversation(t, shop, token, conversationID)
	messages := conversation["messages"].([]any)
	if len(messages) != total+2 {
		t.Fatalf("conversation shows %d messages", len(messages))
	}
	for _, m := range messages {
		if m.(map[string]any)["role"] == "compaction" {
			t.Fatal("conversation page shows the compaction row")
		}
	}

	// 摘要调用记进 ai_model_calls，run_kind = compaction。
	kinds := map[string]int{}
	for _, row := range usageRows(t, shop) {
		kinds[row.RunKind]++
	}
	if kinds["compaction"] != 1 {
		t.Fatalf("model call kinds = %v", kinds)
	}

	// 下一次提问：LoadHistory 从压缩记录起，发摘要 + 保留的原文，不再压缩。
	later := now.Add(time.Minute)
	shop.SetNow(later)
	mustSend(t, shop, token, "再问", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, later, runner.Run)
	if summaryCalls != 1 || len(asked) != 2 {
		t.Fatalf("second question: summary calls = %d, chat calls = %d", summaryCalls, len(asked))
	}
	second := asked[1]
	if second[1].Content != ai.SummaryPrefix+"摘要：之前聊过很多" || second[2].Content != request[2].Content || second[len(second)-1].Content != "再问" {
		t.Fatalf("second request = %d messages, third = %.20q", len(second), second[2].Content)
	}
}

// 摘要调用期间员工撤回了被摘要的话：摘要里会留着已撤回的内容，所以不写压缩记录。
func TestChatCompactionSkippedWhenSummarizedMessageIsRewound(t *testing.T) {
	var shop *optest.Shop
	var token, conversationID string
	var summaryCalls int
	model := modelFunc(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if !isSummaryRequest(messages) {
			return finalTurn("好的"), nil
		}
		summaryCalls++
		// 第 41 条（序号 41，user）落在被摘要的部分里；撤回它会连同之后的消息一起删掉。
		tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
		var messageID uuid.UUID
		err := tx.QueryRow(context.Background(), `SELECT id FROM ai_conversation_messages WHERE conversation_id = $1 AND ordinal = 41`, uuid.MustParse(conversationID)).Scan(&messageID)
		dbtest.Rollback(t, tx)
		if err != nil {
			t.Error(err)
			return finalTurn("摘要"), nil
		}
		shop.Call(t, token, "rewind_ai_conversation", map[string]any{"id": conversationID, "message_id": messageID.String()}, 200)
		return finalTurn("摘要：含已撤回的话"), nil
	})
	var now time.Time
	var staffID uuid.UUID
	shop, now, staffID, token = chatShop(t, model)
	conversationID = seedLongConversation(t, shop, staffID, now, 100).String()
	runner := newRunner(shop, model)
	runner.Compaction = ai.CompactConfig{Window: 300000, Reserve: 1000, KeepRecent: 100000}
	mustSend(t, shop, token, "继续", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now, runner.Run)
	if summaryCalls != 1 {
		t.Fatalf("summary calls = %d", summaryCalls)
	}
	if n := countRows(t, shop, `SELECT count(*) FROM ai_conversation_messages WHERE conversation_id = $1 AND role = 'compaction'`, uuid.MustParse(conversationID)); n != 0 {
		t.Fatalf("a summary of rewound messages was saved: %d compaction rows", n)
	}
}

// 员工对话压缩失败（摘要调用失败、历史又超过阈值）：这次提问不发给模型，对话里存压缩失败的中文说明。
func TestChatCompactionFailureStoresFailureText(t *testing.T) {
	var mu sync.Mutex
	asked := 0
	model := modelFunc(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		mu.Lock()
		defer mu.Unlock()
		if isSummaryRequest(messages) {
			return ai.Message{}, &ai.ModelError{Status: 400}
		}
		asked++
		return finalTurn("好的"), nil
	})
	shop, now, staffID, token := chatShop(t, model)
	c := seedLongConversation(t, shop, staffID, now, 100)
	runner := newRunner(shop, model)
	runner.Compaction = ai.CompactConfig{Window: 300000, Reserve: 1000, KeepRecent: 100000}
	mustSend(t, shop, token, "继续", map[string]any{"conversation_id": c.String()})
	runOnce(t, shop, now, runner.Run)

	summary := messageSummary(getConversation(t, shop, token, c.String()))
	tail := summary[len(summary)-1]
	if asked != 0 || !strings.HasPrefix(tail, "assistant!:这个对话太长，整理上下文时失败了") {
		t.Fatalf("main model calls = %d, last message = %q", asked, tail)
	}
}
