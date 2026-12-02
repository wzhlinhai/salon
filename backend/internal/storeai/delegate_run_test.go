package storeai_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func delegateTurn(task string) ai.Message {
	return toolTurn(ai.DelegateName, map[string]any{"task": task})
}

// subRunRow 是 ai_subruns 里的一行，测试用来断言存档。
type subRunRow struct {
	ID             uuid.UUID
	SessionID      *uuid.UUID
	ConversationID *uuid.UUID
	CallID, Task   string
	Status         string
	Conclusion     string
	Messages       int
}

func subRunRows(t *testing.T, shop *optest.Shop) []subRunRow {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	rows, err := tx.Query(context.Background(), `SELECT id, session_id, conversation_id, parent_tool_call_id, task, status, conclusion, jsonb_array_length(messages) FROM ai_subruns ORDER BY created_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []subRunRow
	for rows.Next() {
		var r subRunRow
		if err := rows.Scan(&r.ID, &r.SessionID, &r.ConversationID, &r.CallID, &r.Task, &r.Status, &r.Conclusion, &r.Messages); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// delegateUsage 是一次 delegate 子运行里的模型调用记录。
type delegateUsage struct {
	SubRunID  *uuid.UUID
	InboxID   *uuid.UUID
	SessionID *uuid.UUID
}

func delegateUsageRows(t *testing.T, shop *optest.Shop) []delegateUsage {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	rows, err := tx.Query(context.Background(), `SELECT subrun_id, inbox_id, session_id FROM ai_model_calls WHERE run_kind = 'delegate' ORDER BY called_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []delegateUsage
	for rows.Next() {
		var r delegateUsage
		if err := rows.Scan(&r.SubRunID, &r.InboxID, &r.SessionID); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// subModel 是子运行用的假模型：带工具的调用走脚本；不带工具的（记忆提取、分类器）答一个无害的 JSON，不占脚本。
type subModel struct{ scriptedModel }

func (m *subModel) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	if len(tools) == 0 {
		return ai.Message{Role: ai.RoleAssistant, Content: `{"decision":"allow","done":true}`}, nil
	}
	return m.scriptedModel.Chat(ctx, messages, tools)
}

func newSubModel(turns ...ai.Message) *subModel { return &subModel{scriptedModel{turns: turns}} }

// runnerWithSubModel 返回子运行用 child 模型的运行器（子运行取分类器同款模型）。
func runnerWithSubModel(shop *optest.Shop, parent, child ai.Model) *storeai.Runner {
	runner := newRunner(shop, parent)
	runner.Classifier = func() ai.Model { return child }
	return runner
}

func toolResultsByCall(messages []ai.Message) map[string]string {
	out := map[string]string{}
	for _, message := range messages {
		if message.Role == ai.RoleTool {
			out[message.ToolCallID] = message.Content
		}
	}
	return out
}

func TestStoreRunDelegateKeepsOnlyTheConclusionAndRecordsTheSubRun(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponLinked, "coupon_linked:"+id.String(), id, "{}")
	parent := &scriptedModel{turns: []ai.Message{delegateTurn("查这张核销的情况"), finishTurn()}}
	child := newSubModel(toolTurn("get_redemption", map[string]any{"key": "missing"}), finalTurn("没有这张核销"))
	runOnce(t, shop, now, runnerWithSubModel(shop, parent, child).Run)

	// 子运行的工具只有只读工具、load_skill 和 LoopTools：门店运行的专用工具、记忆工具、delegate 都没有。
	childTools := child.toolNames(0)
	for _, name := range []string{"finish", "schedule_follow_up", "create_request", "hand_over", "cancel_request", "assign_revisit", "memory_write", "memory_read", "plan_update", ai.DelegateName, "compose_draft", "update_draft_params"} {
		if slices.Contains(childTools, name) {
			t.Fatalf("sub run tools = %v, must not contain %s", childTools, name)
		}
	}
	loop := len(ai.LoopTools)
	if !slices.Contains(childTools, "get_redemption") || childTools[len(childTools)-loop-1] != ai.LoadSkillName || childTools[len(childTools)-1] != ai.CompactToolName {
		t.Fatalf("sub run tools = %v", childTools)
	}
	// 父会话里只有 delegate 的结论，没有子运行的工具调用和结果。
	session := allSessions(t, shop, storeInbox(t, shop).ID)[0]
	messages := sessionMessages(t, session.Messages)
	results := toolResultsByCall(messages)
	if results[ai.DelegateName] != "没有这张核销" || results["get_redemption"] != "" {
		t.Fatalf("parent tool results = %v", results)
	}
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			if call.Name == "get_redemption" {
				t.Fatalf("parent history holds a sub run call: %+v", message)
			}
		}
	}
	rows := subRunRows(t, shop)
	if len(rows) != 1 || rows[0].SessionID == nil || *rows[0].SessionID != session.ID || rows[0].ConversationID != nil ||
		rows[0].CallID != ai.DelegateName || rows[0].Task != "查这张核销的情况" || rows[0].Status != "done" || rows[0].Conclusion != "没有这张核销" || rows[0].Messages != 4 {
		t.Fatalf("sub run rows = %+v", rows)
	}
	usage := delegateUsageRows(t, shop)
	if len(usage) != 2 {
		t.Fatalf("delegate usage rows = %+v, want one per sub run model call", usage)
	}
	for _, row := range usage {
		if row.SubRunID == nil || *row.SubRunID != rows[0].ID || row.SessionID == nil || *row.SessionID != session.ID || row.InboxID == nil || *row.InboxID != storeInbox(t, shop).ID {
			t.Fatalf("usage row = %+v, want it under the parent inbox and session and the sub run row", row)
		}
	}
}

func TestEmployeeRunDelegateUsesTheEmployeesOwnReadTools(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	staff, token := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}})
	parent := &scriptedModel{turns: []ai.Message{delegateTurn("查"), finalTurn("知道了")}}
	child := newSubModel(finalTurn("查完了"))
	runOnce(t, shop, now, runnerWithSubModel(shop, parent, child).Run)

	var want []string
	for _, tool := range shop.Registry.ReadTools(shop.MustCaller(token)) {
		want = append(want, tool.Name)
	}
	want = append(want, ai.LoadSkillName, ai.ReadToolResultName, ai.CompactToolName)
	if got := child.toolNames(0); !slices.Equal(got, want) {
		t.Fatalf("sub run tools = %v, want the employee's ReadTools %v", got, want)
	}
}

// crashedWithDelegateCall 让门店运行在 delegate 调用刚写进会话、还没执行时崩溃；返回收尾所需的夹具和会话。
func crashedWithDelegateCall(t *testing.T) (*resumeFixture, uuid.UUID) {
	t.Helper()
	f := newResumeFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run := crashAfterCheckpoint(1, cancel, newRunner(f.shop, &scriptedModel{turns: []ai.Message{delegateTurn("查本月")}}).Run)
	storeai.RunOnce(ctx, f.shop.Pool, func() time.Time { return f.now }, run, discardLogger())
	messages, _ := f.session(t)
	if last := messages[len(messages)-1]; last.Role != ai.RoleAssistant || len(last.ToolCalls) != 1 || last.ToolCalls[0].Name != ai.DelegateName {
		t.Fatalf("session after the crash ends with %+v, want the unanswered delegate call", last)
	}
	return f, allSessions(t, f.shop, storeInbox(t, f.shop).ID)[0].ID
}

func seedSubRun(t *testing.T, f *resumeFixture, session uuid.UUID, status, conclusion, messages string) {
	t.Helper()
	tx := dbtest.AppTx(t, f.shop.Pool, f.shop.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_subruns(tenant_id,store_id,session_id,parent_tool_call_id,task,messages,status,conclusion,created_at,updated_at) VALUES($1,$2,$3,'delegate','查本月',$4::jsonb,$5,$6,$7,$7)`,
		f.shop.Res.TenantID, f.shop.Res.StoreID, session, messages, status, conclusion, f.now)
	dbtest.Commit(t, tx)
}

func (f *resumeFixture) resumeWith(t *testing.T, parent *scriptedModel, child *subModel) {
	t.Helper()
	runOnce(t, f.shop, f.now, runnerWithSubModel(f.shop, parent, child).Run)
}

func TestResumeUsesTheConclusionOfADoneSubRunWithoutCallingTheModel(t *testing.T) {
	f, session := crashedWithDelegateCall(t)
	seedSubRun(t, f, session, "done", "上次查到的结论", `[]`)
	parent, child := &scriptedModel{turns: []ai.Message{finishTurn()}}, newSubModel()
	f.resumeWith(t, parent, child)

	if child.calls != 0 {
		t.Fatalf("sub run model calls = %d, want the stored conclusion used as is", child.calls)
	}
	if got := toolResultsByCall(parent.messages[0])[ai.DelegateName]; got != "上次查到的结论" {
		t.Fatalf("delegate result sent to the parent = %q", got)
	}
	if rows := subRunRows(t, f.shop); len(rows) != 1 {
		t.Fatalf("sub run rows = %+v, want no second row", rows)
	}
}

func TestResumeContinuesARunningSubRunFromItsStoredMessages(t *testing.T) {
	f, session := crashedWithDelegateCall(t)
	stored := `[{"role":"user","content":"查本月"},{"role":"assistant","content":"","tool_calls":[{"id":"x1","name":"get_redemption","arguments":"{\"key\":\"missing\"}"}]}]`
	seedSubRun(t, f, session, "running", "", stored)
	parent, child := &scriptedModel{turns: []ai.Message{finishTurn()}}, newSubModel(finalTurn("接着查完了"))
	f.resumeWith(t, parent, child)

	sent := child.messages[0]
	if len(sent) != 4 || sent[1].Content != "查本月" || sent[3].ToolCallID != "x1" || sent[3].Content != "上次运行在这次调用执行时中断了，不确定是否已经生效；如果是写操作，先查询确认再决定要不要重做" {
		t.Fatalf("resumed sub run request = %+v, want the stored messages and the interrupted note", sent)
	}
	if got := toolResultsByCall(parent.messages[0])[ai.DelegateName]; got != "接着查完了" {
		t.Fatalf("delegate result sent to the parent = %q", got)
	}
	rows := subRunRows(t, f.shop)
	if len(rows) != 1 || rows[0].Status != "done" || rows[0].Conclusion != "接着查完了" {
		t.Fatalf("sub run rows = %+v, want the same row finished", rows)
	}
}

func TestResumeOpensANewSubRunWhenNoneWasStored(t *testing.T) {
	f, _ := crashedWithDelegateCall(t)
	parent, child := &scriptedModel{turns: []ai.Message{finishTurn()}}, newSubModel(finalTurn("新查的"))
	f.resumeWith(t, parent, child)

	if sent := child.messages[0]; len(sent) != 2 || sent[1].Content != "查本月" {
		t.Fatalf("new sub run request = %+v", sent)
	}
	if rows := subRunRows(t, f.shop); len(rows) != 1 || rows[0].Status != "done" || rows[0].Conclusion != "新查的" {
		t.Fatalf("sub run rows = %+v", rows)
	}
}

func TestResumeWithNewEventsAnswersTheDelegateCallBeforeThem(t *testing.T) {
	f, session := crashedWithDelegateCall(t)
	seedSubRun(t, f, session, "done", "上次查到的结论", `[]`)
	emitEvent(t, f.shop, storeInbox(t, f.shop), f.now, storeai.EventCouponRedeemed, source("new"), f.subject, `{"which":"new"}`)
	parent, child := &scriptedModel{turns: []ai.Message{finishTurn()}}, newSubModel()
	f.resumeWith(t, parent, child)

	sent := parent.messages[0]
	answered := map[string]bool{}
	for i, message := range sent {
		if message.Role == ai.RoleTool {
			answered[message.ToolCallID] = true
		}
		for _, call := range message.ToolCalls {
			if !answered[call.ID] && !slices.ContainsFunc(sent[i+1:], func(m ai.Message) bool { return m.Role == ai.RoleTool && m.ToolCallID == call.ID }) {
				t.Fatalf("tool call %s has no result in the request: %+v", call.ID, sent)
			}
		}
	}
	last := sent[len(sent)-1]
	if last.Role != ai.RoleUser || !strings.Contains(last.Content, `"which":"new"`) || toolResultsByCall(sent)[ai.DelegateName] != "上次查到的结论" || child.calls != 0 {
		t.Fatalf("request = %+v, want the stored conclusion before the new event and no sub run model call", sent)
	}
}

func TestConversationDelegateStoresTheSubRunUnderTheConversation(t *testing.T) {
	parent := &scriptedModel{turns: []ai.Message{delegateTurn("比较本月和上月"), finalTurn("少了一成")}}
	shop, now, _, token := chatShop(t, parent)
	child := newSubModel(finalTurn("少了 12%"))
	conversationID, _ := mustSend(t, shop, token, "这个月业绩比上个月掉了多少", nil)
	runOnce(t, shop, now, runnerWithSubModel(shop, parent, child).Run)

	conversation := getConversation(t, shop, token, conversationID)
	if !strings.HasSuffix(strings.Join(messageSummary(conversation), "|"), "assistant:少了一成") {
		t.Fatalf("conversation = %v", messageSummary(conversation))
	}
	rows := subRunRows(t, shop)
	if len(rows) != 1 || rows[0].ConversationID == nil || rows[0].ConversationID.String() != conversationID || rows[0].SessionID != nil ||
		rows[0].Status != "done" || rows[0].Conclusion != "少了 12%" {
		t.Fatalf("sub run rows = %+v, want one done row under the conversation", rows)
	}
	usage := delegateUsageRows(t, shop)
	if len(usage) != 1 || usage[0].SubRunID == nil || *usage[0].SubRunID != rows[0].ID {
		t.Fatalf("delegate usage = %+v", usage)
	}
}
