package storeai_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// AI 告警检查（#638）二审补的测试：会话复用、不进各种统计和提醒、指标读数的口径（对话调用过程、去重、门店隔离）。

func isAlertCheckEvent(event dbgen.AiInboxEvent) bool {
	return event.Kind == storeai.EventPeriodicDue && len(event.Payload) > 0 && json.Valid(event.Payload) && payloadKey(event.Payload) == storeai.AIAlertCheck
}

func payloadKey(raw json.RawMessage) string {
	var payload struct {
		PeriodicKey string `json:"periodic_key"`
	}
	_ = json.Unmarshal(raw, &payload)
	return payload.PeriodicKey
}

// alertSessions 返回告警检查的会话（按对象类别认）。
func (e *alertEnv) alertSessions(t *testing.T) []dbgen.AiSession {
	t.Helper()
	var out []dbgen.AiSession
	for _, session := range allSessionsWithAlerts(t, e.shop, storeInbox(t, e.shop).ID) {
		if session.SubjectKind != nil && *session.SubjectKind == storeai.SubjectAIAlertCheck {
			out = append(out, session)
		}
	}
	return out
}

func (e *alertEnv) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.shop.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// addTrace 给某店放一行员工对话的调用过程。
func (e *alertEnv) addTrace(t *testing.T, storeID, conversation uuid.UUID, messages []ai.Message, createdAt time.Time) {
	t.Helper()
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `INSERT INTO ai_chat_traces (tenant_id, store_id, conversation_id, run_id, ok, messages, created_at) VALUES ($1,$2,$3,$4,true,$5,$6)`,
		e.shop.Res.TenantID, storeID, conversation, uuid.NewString(), raw, createdAt)
}

func (e *alertEnv) conversation(t *testing.T, storeID uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	e.exec(t, `INSERT INTO ai_conversations (id, tenant_id, store_id, staff_id, title, created_at, updated_at) VALUES ($1,$2,$3,$4,'对话',$5,$5)`,
		id, e.shop.Res.TenantID, storeID, e.owner, at(alertDay1, 8, 0))
	return id
}

// toolMessages 造 n 次调用：编号 prefix-0…，前 failures 个失败。
func alertToolMessages(tool, prefix string, from, n, failures int) []ai.Message {
	var messages []ai.Message
	for i := from; i < from+n; i++ {
		id := fmt.Sprintf("%s-%d", prefix, i)
		messages = append(messages,
			ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: id, Name: tool, Arguments: "{}"}}},
			ai.Message{Role: ai.RoleTool, ToolCallID: id, Content: "结果", Failed: i < failures})
	}
	return messages
}

// 每家门店的检查固定落在同一个会话里：连着三个小时只有一行告警检查会话，三次结果都追加在里面，事件都挂在它上面。
func TestAlertCheckReusesOneSessionPerStore(t *testing.T) {
	env := newAlertEnv(t)
	for _, hour := range []int{11, 12, 13} {
		env.tick(t, alertDay1, hour)
	}
	sessions := env.alertSessions(t)
	if len(sessions) != 1 {
		t.Fatalf("alert sessions = %d, want 1", len(sessions))
	}
	session := sessions[0]
	if session.Status != "active" || session.SubjectID == nil || *session.SubjectID != env.shop.Res.StoreID {
		t.Fatalf("session = %+v, want open and about the store", session)
	}
	var messages []ai.Message
	if err := json.Unmarshal(session.Messages, &messages); err != nil || len(messages) != 3 {
		t.Fatalf("messages = %s (%v), want one result per check", session.Messages, err)
	}
	done := 0
	for _, event := range allEventsWithAlerts(t, env.shop, storeInbox(t, env.shop).ID) {
		if isAlertCheckEvent(event) {
			if event.Status != "done" || event.SessionID == nil || *event.SessionID != session.ID {
				t.Fatalf("event = %+v, want done on the shared session", event)
			}
			done++
		}
	}
	if done != 3 {
		t.Fatalf("done alert events = %d, want 3", done)
	}
}

// 告警检查只追加最近的结果：超过上限的老结果被挤掉，会话不会无限长。
func TestAlertCheckKeepsOnlyRecentResults(t *testing.T) {
	result, err := storeai.AlertCheckResultForTest(nil, "第一条")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 60 {
		result, err = storeai.AlertCheckResultForTest(result.Messages, fmt.Sprintf("第 %d 条", i+2))
		if err != nil {
			t.Fatal(err)
		}
	}
	var messages []ai.Message
	if err := json.Unmarshal(result.Messages, &messages); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 48 || messages[len(messages)-1].Content != "第 61 条" || messages[0].Content != "第 14 条" || result.Status != "active" {
		t.Fatalf("messages = %d first %q last %q status %s", len(messages), messages[0].Content, messages[len(messages)-1].Content, result.Status)
	}
}

// 告警检查的运行不是 AI 做事的一次运行：不进每天的结束原因统计（成功和失败都一样），也不接排队输入。
func TestAlertCheckRecordsNoRunEndAndTakesNoFollowUp(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	followUpSeen, calls := false, 0
	run := func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		calls++
		if in.FollowUp != nil {
			followUpSeen = true
		}
		return env.runner.Run(ctx, in)
	}
	storeai.RunOnce(t.Context(), env.shop.Pool, func() time.Time { return at(alertDay1, 11, 0) }, run, discardLogger())
	if calls == 0 || followUpSeen {
		t.Fatalf("calls = %d, follow-up offered = %v: an alert check must not take queued input", calls, followUpSeen)
	}
	if n := env.count(t, `SELECT count(*) FROM ai_run_ends WHERE store_id = $1`, storeID); n != 0 {
		t.Fatalf("run ends after a successful check = %d", n)
	}
	// 失败的检查也不记结束原因。
	failing := func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		return storeai.RunResult{}, errors.New("读指标出错")
	}
	storeai.RunOnce(t.Context(), env.shop.Pool, func() time.Time { return at(alertDay1, 12, 0) }, failing, discardLogger())
	if n := env.count(t, `SELECT count(*) FROM ai_inbox_events WHERE store_id = $1 AND attempts > 0 AND status <> 'done' AND payload ->> 'periodic_key' = 'ai_alert_check'`, storeID); n == 0 {
		t.Fatal("the failing check was not attempted")
	}
	if n := env.count(t, `SELECT count(*) FROM ai_run_ends WHERE store_id = $1`, storeID); n != 0 {
		t.Fatalf("run ends after a failed check = %d", n)
	}
}

// 告警检查自己连着失败到上限：事件置 failed，但不给老板发「AI 没办成」，也不算进「运行失败多」。
func TestAlertCheckFailureDoesNotSendAFailedTaskReminder(t *testing.T) {
	env := newAlertEnv(t)
	failing := func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		return storeai.RunResult{}, errors.New("读指标出错")
	}
	for _, now := range []time.Time{at(alertDay1, 11, 0), at(alertDay1, 11, 2), at(alertDay1, 11, 5)} {
		storeai.RunOnce(t.Context(), env.shop.Pool, func() time.Time { return now }, failing, discardLogger())
	}
	failed := 0
	for _, event := range allEventsWithAlerts(t, env.shop, storeInbox(t, env.shop).ID) {
		if isAlertCheckEvent(event) && event.Status == "failed" {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("failed alert events = %d, want 1", failed)
	}
	if rows := failureRows(t, env.shop, env.owner); len(rows) != 0 {
		t.Fatalf("a failed alert check must not send 'AI 没办成': %v", rows)
	}
}

// 告警检查自己的事件不算进「运行失败多」：它失败了不会自己报自己。
func TestAlertFailedEventsDoNotCountTheCheckItself(t *testing.T) {
	env := newAlertEnv(t)
	inbox := env.inboxID(t, env.shop.Res.StoreID)
	for range 5 {
		env.exec(t, `INSERT INTO ai_inbox_events (tenant_id,store_id,inbox_id,kind,source_key,payload,status,attempts,not_before,created_at)
			VALUES ($1,$2,$3,'periodic_due',$4,'{"periodic_key":"ai_alert_check"}','failed',3,$5,$5)`,
			env.shop.Res.TenantID, env.shop.Res.StoreID, inbox, uuid.NewString(), at(alertDay1, 9, 0))
	}
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)
	if states := env.states(t, env.shop.Res.StoreID); states["failed_events"] {
		t.Fatalf("states = %v", states)
	}
	// 对照：别的事件失败 3 个照常告警。
	env.failedEvents(t, env.shop.Res.StoreID, 3, at(alertDay1, 11, 30))
	env.tick(t, alertDay1, 12)
	env.requireAlerts(t, 1)
}

// 夜间提炼读的运行记录不含告警检查的会话（会话每小时被更新，窗口里一定在）。
func TestAlertCheckSessionIsNotNightlyConsolidationInput(t *testing.T) {
	env := newAlertEnv(t)
	env.tick(t, alertDay1, 11)
	env.tick(t, alertDay1, 12)
	if len(env.alertSessions(t)) != 1 {
		t.Fatal("no alert session to exclude")
	}
	inbox := storeInbox(t, env.shop)
	var rows []dbgen.ListNightlyRunSessionsRow
	err := db.InTenant(t.Context(), env.shop.Pool, env.shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		rows, err = q.ListNightlyRunSessions(t.Context(), dbgen.ListNightlyRunSessionsParams{
			FromAt: timestampOf(at(alertDay1, 0, 0)), ToAt: timestampOf(at(alertDay1, 23, 0)), StoreID: env.shop.Res.StoreID, InboxID: inbox.ID,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("nightly input rows = %d, want the alert session excluded", len(rows))
	}
}

// 排队输入的查询不取告警检查事件（没有对象的旧事件也一样）；对照：普通的无对象事件照取。
func TestTakeFollowUpEventsSkipsAlertCheckEvents(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	inbox := env.inboxID(t, storeID)
	token := uuid.New()
	env.exec(t, `UPDATE ai_inboxes SET lease_token = $2, lease_until = $3 WHERE id = $1`, inbox, token, at(alertDay1, 23, 0))
	env.exec(t, `INSERT INTO ai_inbox_events (tenant_id,store_id,inbox_id,kind,source_key,payload,status,not_before,created_at)
		VALUES ($1,$2,$3,'periodic_due',$4,'{"periodic_key":"ai_alert_check"}','pending',$5,$5)`, env.shop.Res.TenantID, storeID, inbox, uuid.NewString(), at(alertDay1, 9, 0))
	take := func() []dbgen.TakeFollowUpEventsRow {
		var rows []dbgen.TakeFollowUpEventsRow
		err := db.InTenant(t.Context(), env.shop.Pool, env.shop.Res.TenantID, func(q *dbgen.Queries) error {
			var err error
			rows, err = q.TakeFollowUpEvents(t.Context(), dbgen.TakeFollowUpEventsParams{
				StoreID: storeID, InboxID: inbox, Now: timestampOf(at(alertDay1, 10, 0)), MaxAttempts: storeai.MaxAttempts, LeaseToken: &token,
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if rows := take(); len(rows) != 0 {
		t.Fatalf("took %d alert check events as queued input", len(rows))
	}
	env.exec(t, `INSERT INTO ai_inbox_events (tenant_id,store_id,inbox_id,kind,source_key,status,not_before,created_at)
		VALUES ($1,$2,$3,'follow_up_due',$4,'pending',$5,$5)`, env.shop.Res.TenantID, storeID, inbox, uuid.NewString(), at(alertDay1, 9, 0))
	if rows := take(); len(rows) != 1 || rows[0].Kind != "follow_up_due" {
		t.Fatalf("control: took %+v, want only the ordinary event", rows)
	}
}

// 技能使用统计不数告警检查的会话（它不是模型运行）。
func TestSkillStatsDoNotCountTheAlertCheckSession(t *testing.T) {
	env := newAlertEnv(t)
	env.tick(t, alertDay1, 11)
	env.tick(t, alertDay1, 12)
	if len(env.alertSessions(t)) != 1 {
		t.Fatal("no alert session to exclude")
	}
	env.shop.SetNow(at(alertDay1, 13, 0))
	if stats := skillStats(t, env.shop, 1); stats.TotalRuns != 0 {
		t.Fatalf("total runs = %d, want the alert check session left out", stats.TotalRuns)
	}
}

// 同一个会话里重复的 call_id 只算一次调用。
func TestAlertToolCallsCountEachCallIdOnce(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	var messages []ai.Message
	for range 25 {
		messages = append(messages, alertToolMessages("create_member", "same", 0, 1, 1)...)
	}
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	env.exec(t, `INSERT INTO ai_sessions (tenant_id,store_id,id,inbox_id,status,messages,created_at,updated_at) VALUES ($1,$2,$3,$4,'closed',$5,$6,$6)`,
		env.shop.Res.TenantID, storeID, uuid.New(), env.inboxID(t, storeID), raw, at(alertDay1, 10, 30))
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)
}

// 员工对话的调用过程一行存整段历史加本轮：时间段前就出现过的历史调用，在段内的后几轮里重复出现也不算；
// 只数本轮新增的调用（在这条对话更早的调用过程里没出现过的）。
func TestAlertToolCallsFromConversationTracesCountOnlyNewCalls(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	conversation := env.conversation(t, storeID)
	// 3 天前（时间段外）已有 30 次失败的调用；段内第二轮带着这段历史再加 3 次成功：段内新增只有 3 次，不到线。
	history := alertToolMessages("create_member", "c", 0, 30, 30)
	env.addTrace(t, storeID, conversation, history, at("2026-11-24", 10, 0))
	second := append(append([]ai.Message{}, history...), alertToolMessages("create_member", "c", 30, 3, 0)...)
	env.addTrace(t, storeID, conversation, second, at(alertDay1, 10, 20))
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)

	// 第三轮再新增 20 次失败：段内新增共 23 次、失败 20 次，到线了。
	env.addTrace(t, storeID, conversation, append(second, alertToolMessages("create_member", "c", 33, 20, 100)...), at(alertDay1, 11, 20))
	env.tick(t, alertDay1, 12)
	bodies := env.requireAlerts(t, 1)
	if want := "23 次、失败 20 次"; !strings.Contains(bodies[0], want) {
		t.Fatalf("body = %q, want %q", bodies[0], want)
	}
}

// 别家门店的对话调用过程出错不算进本店。
func TestAlertToolCallsFromConversationTracesAreStoreScoped(t *testing.T) {
	env := newAlertEnv(t)
	other := env.otherStore(t)
	conversation := env.conversation(t, other)
	env.addTrace(t, other, conversation, alertToolMessages("create_member", "o", 0, 40, 40), at(alertDay1, 10, 20))
	env.tick(t, alertDay1, 11) // 别店的定时器这一轮才建出来
	env.tick(t, alertDay1, 12)
	env.requireAlerts(t, 0)
	if states := env.states(t, env.shop.Res.StoreID); len(states) != 0 {
		t.Fatalf("main store states = %v", states)
	}
	if !env.states(t, other)["tool_errors:create_member"] {
		t.Fatalf("other store states = %v, want its own tool alert", env.states(t, other))
	}
}

func timestampOf(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
