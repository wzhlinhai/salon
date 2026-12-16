package storeai_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

type traceRow struct {
	conversation uuid.UUID
	ok           bool
	failure      *string
	messages     []ai.Message
}

func readTraces(t *testing.T, shop *optest.Shop) []traceRow {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	rows, err := tx.Query(context.Background(), `SELECT conversation_id, ok, error, messages FROM ai_chat_traces ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []traceRow
	for rows.Next() {
		var r traceRow
		var raw []byte
		if err := rows.Scan(&r.conversation, &r.ok, &r.failure, &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &r.messages); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func failedModelCalls(t *testing.T, shop *optest.Shop, errorText string) int {
	t.Helper()
	return countRows(t, shop, `SELECT count(*) FROM ai_model_calls WHERE NOT ok AND error = $1`, errorText)
}

// 第一次模型回复解析失败、第二次正常：这一轮成功，只记一条失败的模型调用，重试前交出的半截文字作废。
func TestChatRetriesAMalformedModelReply(t *testing.T) {
	model := aitest.NewModel(func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			return ai.Message{}, &ai.ModelError{Err: ai.ErrMalformedResponse}
		}
		return finalTurn("查到了"), nil
	})
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	runner := newRunner(shop, model)
	var waits int
	runner.Sleep = func(context.Context, time.Duration) error { waits++; return nil }
	runOnce(t, shop, now, runner.Run)

	if model.Calls() != 2 || waits != 1 {
		t.Fatalf("model calls = %d, waits = %d, want 2 and 1", model.Calls(), waits)
	}
	if got := messageSummary(getConversation(t, shop, token, conversationID)); !sameStrings(got, []string{"user:查一下", "assistant:查到了"}) {
		t.Fatalf("conversation = %v", got)
	}
	if n := failedModelCalls(t, shop, "malformed_response"); n != 1 {
		t.Fatalf("failed model calls = %d, want 1", n)
	}
}

// 连续解析失败到重试上限：照旧失败，员工看到失败说明，每次尝试都记一条失败的模型调用。
func TestChatGivesUpOnRepeatedMalformedReplies(t *testing.T) {
	model := aitest.Err(&ai.ModelError{Err: ai.ErrMalformedResponse})
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	runner := newRunner(shop, model)
	runner.Sleep = func(context.Context, time.Duration) error { return nil }
	runOnce(t, shop, now, runner.Run)

	if model.Calls() != 1+ai.MaxModelRetries {
		t.Fatalf("model calls = %d, want %d", model.Calls(), 1+ai.MaxModelRetries)
	}
	if got := messageSummary(getConversation(t, shop, token, conversationID)); !sameStrings(got, []string{"user:查一下", "assistant!:AI 暂时不可用，请稍后再试"}) {
		t.Fatalf("conversation = %v", got)
	}
	if n := failedModelCalls(t, shop, "malformed_response"); n != 1+ai.MaxModelRetries {
		t.Fatalf("failed model calls = %d, want %d", n, 1+ai.MaxModelRetries)
	}
}

// 一轮结束后（成功）能按会话查到这轮的工具调用名、参数、工具结果和最终回复。
func TestChatTraceKeepsTheToolCallsOfASuccessfulTurn(t *testing.T) {
	model := &scriptedModel{}
	shop, now, _, token := chatShop(t, model)
	name, _ := firstReadTool(shop, token)
	model.turns = []ai.Message{toolTurn(name, map[string]any{}), finalTurn("查到了")}
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	traces := readTraces(t, shop)
	if len(traces) != 1 || !traces[0].ok || traces[0].failure != nil || traces[0].conversation.String() != conversationID {
		t.Fatalf("traces = %+v", traces)
	}
	var call, result, reply bool
	for _, m := range traces[0].messages {
		switch {
		case m.Role == ai.RoleAssistant && len(m.ToolCalls) == 1 && m.ToolCalls[0].Name == name:
			call = true
		case m.Role == ai.RoleTool && m.ToolCallID == name && m.Content != "":
			result = true
		case m.Role == ai.RoleAssistant && m.Content == "查到了":
			reply = true
		}
	}
	if !call || !result || !reply {
		t.Fatalf("call = %v, result = %v, reply = %v in %+v", call, result, reply, traces[0].messages)
	}
}

// 失败的一轮也保留：停下来之前已经调过的工具和结果在，失败原因只含类型。
func TestChatTraceKeepsTheToolCallsOfAFailedTurn(t *testing.T) {
	model := &scriptedModel{errAt: 2, err: &ai.ModelError{Status: 400}}
	shop, now, _, token := chatShop(t, model)
	name, _ := firstReadTool(shop, token)
	model.turns = []ai.Message{toolTurn(name, map[string]any{})}
	mustSend(t, shop, token, "查一下", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	traces := readTraces(t, shop)
	if len(traces) != 1 || traces[0].ok || traces[0].failure == nil || *traces[0].failure != "model_http_400" {
		t.Fatalf("traces = %+v", traces)
	}
	var call, result bool
	for _, m := range traces[0].messages {
		call = call || (m.Role == ai.RoleAssistant && len(m.ToolCalls) == 1 && m.ToolCalls[0].Name == name)
		result = result || (m.Role == ai.RoleTool && m.ToolCallID == name)
	}
	if !call || !result {
		t.Fatalf("call = %v, result = %v in %+v", call, result, traces[0].messages)
	}
}

// 调用过程只保留 7 天：没到期的留着，过了的被门店轮询清掉（清理只在本轮有待处理收件箱时跑，所以每轮都发一条新消息）。
func TestChatTraceIsPurgedAfterSevenDays(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好"), finalTurn("好"), finalTurn("好")}}
	shop, now, _, token := chatShop(t, model)
	runner := newRunner(shop, model)
	count := func() int { return countRows(t, shop, `SELECT count(*) FROM ai_chat_traces`) }

	mustSend(t, shop, token, "查一下", nil)
	runOnce(t, shop, now, runner.Run)
	if count() != 1 {
		t.Fatalf("traces = %d, want 1", count())
	}
	young := now.Add(storeai.ChatTraceRetention - time.Minute)
	shop.SetNow(young)
	mustSend(t, shop, token, "再查一下", nil)
	runOnce(t, shop, young, runner.Run)
	if count() != 2 {
		t.Fatalf("traces = %d, a trace younger than the retention must stay (want 2)", count())
	}
	old := now.Add(storeai.ChatTraceRetention + time.Minute)
	shop.SetNow(old)
	mustSend(t, shop, token, "又查一下", nil)
	runOnce(t, shop, old, runner.Run)
	if count() != 2 {
		t.Fatalf("traces = %d after the retention, want 2 (the first one purged, the other two kept)", count())
	}
	if n := countRows(t, shop, `SELECT count(*) FROM ai_chat_traces WHERE created_at = $1`, now); n != 0 {
		t.Fatalf("the expired trace is still there")
	}
}

// 回答跑到一半 ctx 已经取消（超时或停止）：调用过程照样写进库。
func TestChatTraceIsWrittenAfterTheContextIsCancelled(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, _, token := chatShop(t, model)
	mustSend(t, shop, token, "查一下", nil)
	runner := newRunner(shop, model)
	run := func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		ctx, cancel := context.WithCancel(ctx)
		runner.Model = func() ai.Model {
			return aitest.Func(func(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
				reply, err := model.Chat(ctx, messages, tools)
				cancel()
				return reply, err
			})
		}
		return runner.Run(ctx, in)
	}
	runOnce(t, shop, now, run)
	if n := countRows(t, shop, `SELECT count(*) FROM ai_chat_traces`); n != 1 {
		t.Fatalf("traces = %d after a cancelled context, want 1", n)
	}
}

// 别的租户看不到这轮的调用过程，也不能往别的租户的对话下写。
func TestChatTraceIsTenantIsolated(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	other, err := staff.Bootstrap(context.Background(), shop.Pool, staff.BootstrapInput{
		TenantName: "第二家", StoreName: "第二家", OwnerName: "李老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen := dbtest.Count(t, shop.Pool, other.TenantID, "ai_chat_traces", ""); seen != 0 {
		t.Fatalf("another tenant sees %d traces, want 0", seen)
	}

	tx := dbtest.AppTx(t, shop.Pool, other.TenantID)
	defer dbtest.Rollback(t, tx)
	_, err = tx.Exec(context.Background(), `INSERT INTO ai_chat_traces (tenant_id, store_id, conversation_id, run_id, ok, messages, created_at) VALUES ($1, $2, $3, 'x', true, '[]', now())`,
		shop.Res.TenantID, shop.Res.StoreID, conversationID)
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("writing into another tenant's conversation: err = %v, want a row-level security violation", err)
	}
}

// 清理失败（注入）只记日志：本店本轮的收件箱照常处理，员工的提问照常得到回答。
func TestChatTracePurgeFailureDoesNotStopTheRound(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, _, token := chatShop(t, model)
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	var purges int
	restore := storeai.SetChatTracePurgeForTest(func(context.Context, *dbgen.Queries, uuid.UUID, time.Time) error {
		purges++
		return errors.New("purge broke")
	})
	defer restore()
	runOnce(t, shop, now, newRunner(shop, model).Run)

	if purges == 0 {
		t.Fatal("the purge was never attempted")
	}
	if got := messageSummary(getConversation(t, shop, token, conversationID)); !sameStrings(got, []string{"user:查一下", "assistant:好"}) {
		t.Fatalf("conversation = %v, a failing purge must not stop the inbox", got)
	}
}

func assertNoChatTracePurge(t *testing.T, run storeai.RunFunc, desc string) {
	t.Helper()
	shop, now, _, _ := chatShop(t, nil)
	var purges int
	defer storeai.SetChatTracePurgeForTest(func(context.Context, *dbgen.Queries, uuid.UUID, time.Time) error {
		purges++
		return nil
	})()
	runOnce(t, shop, now, run)
	if purges != 0 {
		t.Fatalf("purges = %d %s, want 0", purges, desc)
	}
}

// 不处理收件箱的一轮（run 为 nil）不做清理。
func TestChatTracePurgeOnlyWhenProcessingInboxes(t *testing.T) {
	assertNoChatTracePurge(t, nil, "in a round that does not process inboxes")
}

// 有 run 函数、但本轮没有待处理收件箱：不开清理的写事务。
func TestChatTracePurgeSkippedWhenNoInboxIsPending(t *testing.T) {
	assertNoChatTracePurge(t, noRun, "in a round with no pending inbox")
}
