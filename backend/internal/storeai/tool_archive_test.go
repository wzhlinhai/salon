package storeai_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

type bigArgs struct{}

type bigResult struct {
	Text string `json:"text"`
}

func TestStoreRunArchivesLongToolResultAndReadsItBack(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	ops.Register(shop.Registry, ops.Operation[bigArgs, bigResult]{
		Name: "test_big", Summary: "测试超长结果", Kind: ops.Read,
		Permission: perm.GroupBuyRedeem, AI: ops.AIDirect,
		Handle: func(context.Context, ops.Env, *bigArgs) (*bigResult, error) {
			return &bigResult{Text: strings.Repeat("甲", 20000) + "尾巴标记"}, nil
		},
	})
	call := func(id, name, args string) ai.Message {
		return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: id, Name: name, Arguments: args}}}
	}
	_, model := runStoreWith(t, shop, now,
		call("big1", "test_big", `{}`),
		call("read1", "read_tool_result", `{"tool_call_id":"big1","offset":20000}`),
		finishTurn())

	// 第 2 次调模型：长结果只剩预览加说明，原文不在上下文里。
	preview := model.messages[1][len(model.messages[1])-1]
	if preview.Role != ai.RoleTool || strings.Contains(preview.Content, "尾巴标记") || !strings.Contains(preview.Content, "read_tool_result") {
		t.Fatalf("archived result in context = %q", preview.Content)
	}
	// 第 3 次调模型：read_tool_result 从存档读回了末尾。
	last := model.messages[2][len(model.messages[2])-1].Content
	if !strings.Contains(last, "尾巴标记") || !strings.Contains(last, "已读完") {
		t.Fatalf("read_tool_result = %q", last)
	}

	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	var count, length int
	if err := tx.QueryRow(t.Context(), `SELECT count(*), coalesce(max(char_length(content)), 0) FROM ai_tool_results WHERE session_id IS NOT NULL AND conversation_id IS NULL AND tool_call_id = 'big1'`).Scan(&count, &length); err != nil {
		t.Fatal(err)
	}
	if count != 1 || length < 20000 {
		t.Fatalf("archived rows = %d, length = %d", count, length)
	}

	// 读存档同时带归属：本会话读得到，别的会话（和不存在的编号）读不到，错误是给模型看的规则说明。
	var id, sessionID uuid.UUID
	if err := tx.QueryRow(t.Context(), `SELECT id, session_id FROM ai_tool_results WHERE tool_call_id = 'big1'`).Scan(&id, &sessionID); err != nil {
		t.Fatal(err)
	}
	ctx, store := t.Context(), shop.Res.StoreID
	if text, err := storeai.LoadSessionToolResultForTest(ctx, shop.Pool, shop.Res.TenantID, store, sessionID, id); err != nil || !strings.HasSuffix(text, "尾巴标记\"}") {
		t.Fatalf("own session load = %d bytes, %v", len(text), err)
	}
	for _, other := range []struct{ session, id uuid.UUID }{{uuid.New(), id}, {sessionID, uuid.New()}} {
		_, err := storeai.LoadSessionToolResultForTest(ctx, shop.Pool, shop.Res.TenantID, store, other.session, other.id)
		if err == nil || err.Error() != "找不到这条工具结果的存档" {
			t.Fatalf("foreign load error = %v", err)
		}
	}
}

func TestStoreRunToolListsEndWithLoopTools(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	_, model := runStoreWith(t, shop, now, finishTurn())
	names := model.toolNames(0)
	if !sameStrings(names[len(names)-3:], []string{"load_skill", "read_tool_result", "compact"}) {
		t.Fatalf("tool list tail = %v", names)
	}
}

// 员工对话：超长工具结果存进 ai_tool_results（归属是对话），read_tool_result 读得回；别的对话的编号读不到。
func TestConversationArchivesLongToolResultAndReadsItBack(t *testing.T) {
	var mu sync.Mutex
	var requests [][]ai.Message
	call := func(id, name, args string) ai.Message {
		return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: id, Name: name, Arguments: args}}}
	}
	model := modelFunc(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, append([]ai.Message(nil), messages...))
		switch len(requests) {
		case 1:
			return call("big1", "test_big", `{}`), nil
		case 2:
			return call("read1", "read_tool_result", `{"tool_call_id":"big1","offset":20000}`), nil
		}
		return finalTurn("看完了"), nil
	})
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	shop.SetAIModel(model)
	ops.Register(shop.Registry, ops.Operation[bigArgs, bigResult]{
		Name: "test_big", Summary: "测试超长结果", Kind: ops.Read,
		Permission: perm.GroupBuyRedeem, AI: ops.AIDirect,
		Handle: func(context.Context, ops.Env, *bigArgs) (*bigResult, error) {
			return &bigResult{Text: strings.Repeat("甲", 20000) + "尾巴标记"}, nil
		},
	})
	conversationID, _ := mustSend(t, shop, shop.Owner, "查一下", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	if len(requests) != 3 {
		t.Fatalf("model calls = %d", len(requests))
	}
	preview := requests[1][len(requests[1])-1]
	if preview.Role != ai.RoleTool || strings.Contains(preview.Content, "尾巴标记") || !strings.Contains(preview.Content, "read_tool_result") {
		t.Fatalf("archived result in context = %q", preview.Content)
	}
	if last := requests[2][len(requests[2])-1].Content; !strings.Contains(last, "尾巴标记") || !strings.Contains(last, "已读完") {
		t.Fatalf("read_tool_result = %q", last)
	}

	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	var id uuid.UUID
	var owner uuid.UUID
	var sessionSet bool
	if err := tx.QueryRow(t.Context(), `SELECT id, conversation_id, session_id IS NOT NULL FROM ai_tool_results WHERE tool_call_id = 'big1'`).Scan(&id, &owner, &sessionSet); err != nil {
		t.Fatal(err)
	}
	if owner.String() != conversationID || sessionSet {
		t.Fatalf("archive owner = conversation %s, session set %v", owner, sessionSet)
	}
	ctx, store := t.Context(), shop.Res.StoreID
	if text, err := storeai.LoadConversationToolResultForTest(ctx, shop.Pool, shop.Res.TenantID, store, owner, id); err != nil || !strings.Contains(text, "尾巴标记") {
		t.Fatalf("own conversation load = %d bytes, %v", len(text), err)
	}
	if _, err := storeai.LoadConversationToolResultForTest(ctx, shop.Pool, shop.Res.TenantID, store, uuid.New(), id); err == nil || err.Error() != "找不到这条工具结果的存档" {
		t.Fatalf("foreign conversation load error = %v", err)
	}
}
