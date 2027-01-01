package storeai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

// AI 告警检查（#638）的测试：每小时一次、纯代码读指标；用假时钟一小时一小时地走，不 sleep。
// 第一天只在 10:00–20:00 走（避开每天的汇总和回访时刻），第二天营业日换新的在 04:00 走。

const (
	alertDay1 = "2026-11-27"
	alertDay2 = "2026-11-28"
)

type alertEnv struct {
	shop   *optest.Shop
	model  *aitest.Model
	runner *storeai.Runner
	owner  uuid.UUID
}

func newAlertEnv(t *testing.T) *alertEnv {
	t.Helper()
	shop := open(t)
	model := newLimitCountingModel()
	env := &alertEnv{shop: shop, model: model, runner: limitedRunner(t, shop, model, at(alertDay1, 10, 0)), owner: shop.Res.OwnerID}
	// 建出每小时的检查定时器：10:20 这一轮建的，到点是下一个整点 11:00。
	storeai.RunOnce(t.Context(), shop.Pool, func() time.Time { return at(alertDay1, 10, 20) }, env.runner.Run, discardLogger())
	return env
}

// tick 在 day 的 hour 点整跑一轮：到点的告警检查事件被派发和处理。
func (e *alertEnv) tick(t *testing.T, day string, hour int) {
	t.Helper()
	storeai.RunOnce(t.Context(), e.shop.Pool, func() time.Time { return at(day, hour, 0) }, e.runner.Run, discardLogger())
}

func (e *alertEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.shop.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// alerts 返回老板收到的 AI 告警提醒正文。
func (e *alertEnv) alerts(t *testing.T) []string {
	t.Helper()
	var bodies []string
	for _, row := range outboxRows(t, e.shop, e.owner) {
		if row.SubjectKind == storeobs.SubjectAIAlert {
			if row.Tier != "now" {
				t.Fatalf("alert tier = %s", row.Tier)
			}
			bodies = append(bodies, row.Body)
		}
	}
	return bodies
}

func (e *alertEnv) requireAlerts(t *testing.T, want int) []string {
	t.Helper()
	bodies := e.alerts(t)
	if len(bodies) != want {
		t.Fatalf("alert reminders = %d, want %d: %v", len(bodies), want, bodies)
	}
	return bodies
}

// states 返回某家门店的告警状态：指标名 → 是否在告警中。
func (e *alertEnv) states(t *testing.T, storeID uuid.UUID) map[string]bool {
	t.Helper()
	rows, err := e.shop.Pool.Query(context.Background(), `SELECT metric, active FROM ai_alert_states WHERE store_id = $1`, storeID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var metric string
		var active bool
		if err := rows.Scan(&metric, &active); err != nil {
			t.Fatal(err)
		}
		out[metric] = active
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func (e *alertEnv) inboxID(t *testing.T, storeID uuid.UUID) uuid.UUID {
	t.Helper()
	var inbox dbgen.AiInbox
	err := db.InTenant(context.Background(), e.shop.Pool, e.shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		inbox, err = storeai.EnsureInbox(context.Background(), q, storeID, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return inbox.ID
}

// otherStore 在本租户下加一家门店（带收件箱），返回编号。
func (e *alertEnv) otherStore(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	e.exec(t, `INSERT INTO stores (id,tenant_id,name,created_at) VALUES ($1,$2,'别店',$3)`, id, e.shop.Res.TenantID, at(alertDay1, 8, 0))
	e.inboxID(t, id)
	return id
}

func (e *alertEnv) failedEvents(t *testing.T, storeID uuid.UUID, n int, at time.Time) {
	t.Helper()
	inbox := e.inboxID(t, storeID)
	for range n {
		e.exec(t, `INSERT INTO ai_inbox_events (tenant_id,store_id,inbox_id,kind,source_key,status,attempts,not_before,last_error,created_at)
			VALUES ($1,$2,$3,'follow_up_due',$4,'failed',3,$5,'模型出错 张先生 13800000001',$5)`,
			e.shop.Res.TenantID, storeID, inbox, uuid.NewString(), at)
	}
}

func (e *alertEnv) retryingEvent(t *testing.T, storeID uuid.UUID) {
	t.Helper()
	// not_before 在很远的将来：派发不会认领它，attempts 保持不变。
	e.exec(t, `INSERT INTO ai_inbox_events (tenant_id,store_id,inbox_id,kind,source_key,status,attempts,not_before,created_at)
		VALUES ($1,$2,$3,'follow_up_due',$4,'pending',$5,$6,$7)`,
		e.shop.Res.TenantID, storeID, e.inboxID(t, storeID), uuid.NewString(), storeai.MaxAttempts-1, at("2027-01-01", 0, 0), at(alertDay1, 9, 0))
}

// toolSession 放一个运行会话并同步写入 ai_tool_calls（与真实运行一致）：tool 被调用 calls 次、其中 failures 次失败。
func (e *alertEnv) toolSession(t *testing.T, storeID uuid.UUID, tool string, calls, failures int, calledAt time.Time) uuid.UUID {
	t.Helper()
	var messages []ai.Message
	sessionID := uuid.New()
	for i := range calls {
		id := fmt.Sprintf("call-%d", i)
		ok := i >= failures
		messages = append(messages,
			ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: id, Name: tool, Arguments: "{}"}}},
			ai.Message{Role: ai.RoleTool, ToolCallID: id, Content: "结果", Failed: !ok})
		errorKind, outcome := ai.ToolErrorNone, ai.ToolOutcomeRead
		if !ok {
			errorKind, outcome = ai.ToolErrorRule, ai.ToolOutcomeError
		}
		e.exec(t, `INSERT INTO ai_tool_calls (tenant_id, store_id, called_at, run_kind, session_id, tool_name, channel, ok, error_kind, latency_ms, outcome)
			VALUES ($1,$2,$3,'store',$4,$5,'storeai',$6,$7,12,$8)`,
			e.shop.Res.TenantID, storeID, calledAt, sessionID, tool, ok, errorKind, outcome)
	}
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `INSERT INTO ai_sessions (tenant_id,store_id,id,inbox_id,status,messages,created_at,updated_at) VALUES ($1,$2,$3,$4,'closed',$5,$6,$6)`,
		e.shop.Res.TenantID, storeID, sessionID, e.inboxID(t, storeID), raw, calledAt)
	return sessionID
}

func (e *alertEnv) drafts(t *testing.T, storeID uuid.UUID, total, rejected, rejectedByAI int, createdAt time.Time) {
	t.Helper()
	staffID := e.owner
	for i := range total {
		status, byAI := "pending", false
		switch {
		case i < rejected:
			status = "rejected"
		case i < rejected+rejectedByAI:
			status, byAI = "rejected", true
		}
		e.exec(t, `INSERT INTO ai_drafts (tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at,reject_by_ai)
			VALUES ($1,$2,$3,'record_payment','给张先生 13800000001 记一笔','{}','{}','张先生 13800000001 的账',$4,$5,$6,$6,$7)`,
			e.shop.Res.TenantID, storeID, staffID, status, createdAt.Format("2006-01-02"), createdAt, byAI)
	}
}

func (e *alertEnv) chatTurns(t *testing.T, storeID uuid.UUID, n, totalMS int, startedAt time.Time) {
	t.Helper()
	for range n {
		e.exec(t, `INSERT INTO ai_chat_turns (tenant_id,store_id,conversation_id,started_at,total_ms,model_calls,ok) VALUES ($1,$2,$3,$4,$5,1,true)`,
			e.shop.Res.TenantID, storeID, uuid.New(), startedAt, totalMS)
	}
}

func TestAlertTimerIsHourlyAndRunIsRecorded(t *testing.T) {
	env := newAlertEnv(t)
	inbox := storeInbox(t, env.shop)
	var timer dbgen.AiTimer
	for _, candidate := range rawTimers(t, env.shop, inbox.ID) {
		if candidate.PeriodicKey != nil && *candidate.PeriodicKey == storeobs.AIAlertCheck {
			timer = candidate
		}
	}
	if timer.Repeat == nil || *timer.Repeat != "hourly" || !timer.DueAt.Time.Equal(at(alertDay1, 11, 0)) {
		t.Fatalf("timer = %+v", timer)
	}
	env.tick(t, alertDay1, 11)
	for _, candidate := range rawTimers(t, env.shop, inbox.ID) {
		if candidate.PeriodicKey != nil && *candidate.PeriodicKey == storeobs.AIAlertCheck && !candidate.DueAt.Time.Equal(at(alertDay1, 12, 0)) {
			t.Fatalf("timer after the check due = %v, want 12:00", candidate.DueAt.Time)
		}
	}
	// 检查本身是一次运行：事件做完，会话里留一句话。
	var alertEvents int
	for _, event := range allEventsWithAlerts(t, env.shop, inbox.ID) {
		if event.Kind == storeai.EventPeriodicDue && strings.Contains(string(event.Payload), storeobs.AIAlertCheck) {
			alertEvents++
			if event.Status != "done" {
				t.Fatalf("alert event = %+v", event)
			}
		}
	}
	if alertEvents != 1 {
		t.Fatalf("alert events = %d", alertEvents)
	}
	found := false
	for _, session := range allSessionsWithAlerts(t, env.shop, inbox.ID) {
		if strings.Contains(string(session.Messages), "AI 告警检查：各项指标都正常") {
			found = true
		}
	}
	if !found {
		t.Fatal("run record has no check summary")
	}
	env.requireAlerts(t, 0)
	if env.model.Calls() != 0 {
		t.Fatalf("model calls = %d", env.model.Calls())
	}
}

func TestAlertSchedulePeriodicAcceptsHourly(t *testing.T) {
	shop := open(t)
	inbox := storeInbox(t, shop)
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		timer, err := storeai.SchedulePeriodic(context.Background(), q, inbox, "hourly_probe", at(alertDay1, 11, 0), "hourly")
		if err != nil {
			return err
		}
		if timer.Repeat == nil || *timer.Repeat != "hourly" {
			t.Fatalf("timer = %+v", timer)
		}
		_, err = storeai.SchedulePeriodic(context.Background(), q, inbox, "bad_probe", at(alertDay1, 11, 0), "minutely")
		if err == nil {
			t.Fatal("minutely must be rejected")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAlertSpendWarnsAt80ThenFullThenRecovers(t *testing.T) {
	env := newAlertEnv(t)
	setDailyLimit(t, env.shop, 10)
	spendToday(t, env.shop, at(alertDay1, 10, 0), 7)
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)

	spendToday(t, env.shop, at(alertDay1, 11, 30), 1) // 8 元 = 80%
	env.tick(t, alertDay1, 12)
	bodies := env.requireAlerts(t, 1)
	if !strings.Contains(bodies[0], "80%") || !strings.Contains(bodies[0], "10 元") || !strings.Contains(bodies[0], "AI 用量") {
		t.Fatalf("body = %q", bodies[0])
	}
	env.tick(t, alertDay1, 13)
	env.tick(t, alertDay1, 14)
	env.requireAlerts(t, 1) // 一直在 80% 以上不重复

	spendToday(t, env.shop, at(alertDay1, 14, 30), 2) // 10 元 = 100%
	env.tick(t, alertDay1, 15)
	// 100% 只记状态、不发提醒（到上限那一刻 notifyQuota 已发「额度用完」）。
	env.requireAlerts(t, 1)
	if states := env.states(t, env.shop.Res.StoreID); !states["spend_80"] || !states["spend_100"] {
		t.Fatalf("states = %v, want both active", states)
	}
	env.tick(t, alertDay1, 16)
	env.requireAlerts(t, 1)

	// 新营业日花费清零：两项都恢复；再花到 80% 又提醒一次。
	env.tick(t, alertDay2, 4)
	env.requireAlerts(t, 1)
	if states := env.states(t, env.shop.Res.StoreID); states["spend_80"] || states["spend_100"] {
		t.Fatalf("states = %v, want both recovered", states)
	}
	spendToday(t, env.shop, at(alertDay2, 4, 10), 8)
	env.tick(t, alertDay2, 5)
	env.requireAlerts(t, 2)
	if env.model.Calls() != 0 {
		t.Fatalf("model calls = %d", env.model.Calls())
	}
}

// 一次就越过 100%：80% 和 100% 都只记状态，告警检查不发提醒（额度用完的提醒由 notifyQuota 发）。
func TestAlertSpendFullSendsNoReminderOfItsOwn(t *testing.T) {
	env := newAlertEnv(t)
	setDailyLimit(t, env.shop, 10)
	spendToday(t, env.shop, at(alertDay1, 10, 0), 12)
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)
	if states := env.states(t, env.shop.Res.StoreID); !states["spend_80"] || !states["spend_100"] {
		t.Fatalf("states = %v", states)
	}
}

func TestAlertSpendNotCheckedWithoutALimit(t *testing.T) {
	env := newAlertEnv(t)
	setDailyLimit(t, env.shop, 0)
	spendToday(t, env.shop, at(alertDay1, 10, 0), 500)
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)
	if len(env.states(t, env.shop.Res.StoreID)) != 0 {
		t.Fatal("no limit must leave no alert state")
	}
}

func TestAlertToolErrorRate(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	env.toolSession(t, storeID, "list_customers", 19, 19, at(alertDay1, 10, 30)) // 次数不够
	env.toolSession(t, storeID, "get_bill", 40, 19, at(alertDay1, 10, 30))       // 比例不够（47%）
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)

	sessionID := env.toolSession(t, storeID, "create_customer", 20, 10, at(alertDay1, 11, 30)) // 刚好 20 次、50%
	env.tick(t, alertDay1, 12)
	bodies := env.requireAlerts(t, 1)
	if !strings.Contains(bodies[0], "create_customer") || !strings.Contains(bodies[0], "20 次") || !strings.Contains(bodies[0], "AI 运行记录") {
		t.Fatalf("body = %q", bodies[0])
	}
	env.tick(t, alertDay1, 13)
	env.requireAlerts(t, 1)

	// 工具好了（这组调用落在 24 小时窗口之外）后恢复；再坏一次再提醒。
	env.exec(t, `UPDATE ai_tool_calls SET called_at = $2 WHERE session_id = $1`, sessionID, at("2026-11-20", 10, 0))
	env.tick(t, alertDay1, 14)
	if env.states(t, storeID)["tool_errors:create_customer"] {
		t.Fatal("tool alert must recover")
	}
	env.toolSession(t, storeID, "create_customer", 30, 30, at(alertDay1, 14, 30))
	env.tick(t, alertDay1, 15)
	env.requireAlerts(t, 2)
}

func TestAlertToolNamesThatCouldCarryPersonalDataAreNotReported(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	env.toolSession(t, storeID, "13800000001", 30, 30, at(alertDay1, 10, 30))
	env.toolSession(t, storeID, "张先生查询", 30, 30, at(alertDay1, 10, 30))
	env.toolSession(t, storeID, "a13800000001", 30, 30, at(alertDay1, 10, 30))
	// 语法完全合法但不在本次运行工具目录里的模型自选名字，同样不能变成告警状态。
	env.toolSession(t, storeID, "made_up_tool", 30, 30, at(alertDay1, 10, 30))
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)
	if states := env.states(t, storeID); len(states) != 0 {
		t.Fatalf("unknown tool name created alert states: %v", states)
	}
}

func TestAlertFailedEvents(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	env.failedEvents(t, storeID, 2, at(alertDay1, 9, 0))
	env.failedEvents(t, storeID, 5, at("2026-11-25", 9, 0)) // 24 小时之外的不算
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)

	env.failedEvents(t, storeID, 1, at(alertDay1, 11, 30))
	env.tick(t, alertDay1, 12)
	bodies := env.requireAlerts(t, 1)
	if !strings.Contains(bodies[0], "3 个任务失败") {
		t.Fatalf("body = %q", bodies[0])
	}
	env.tick(t, alertDay1, 13)
	env.requireAlerts(t, 1)

	env.exec(t, `UPDATE ai_inbox_events SET status = 'done' WHERE store_id = $1`, storeID)
	env.tick(t, alertDay1, 14)
	env.failedEvents(t, storeID, 3, at(alertDay1, 14, 30))
	env.tick(t, alertDay1, 15)
	env.requireAlerts(t, 2)
}

func TestAlertEventsStuckRetrying(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)
	env.retryingEvent(t, storeID)
	env.tick(t, alertDay1, 12)
	bodies := env.requireAlerts(t, 1)
	if !strings.Contains(bodies[0], "重试") {
		t.Fatalf("body = %q", bodies[0])
	}
	env.tick(t, alertDay1, 13)
	env.requireAlerts(t, 1)
	env.exec(t, `UPDATE ai_inbox_events SET status = 'done' WHERE store_id = $1 AND status = 'pending'`, storeID)
	env.tick(t, alertDay1, 14)
	env.retryingEvent(t, storeID)
	env.tick(t, alertDay1, 15)
	env.requireAlerts(t, 2)
}

// 夜间整理连着 NightlyBehindAlertNightsForTest 晚没整理完才告警（#635）：一晚没整理完不提醒；整理赶上（计数清零）就恢复。
func TestAlertMemoryNightlyBehind(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	inbox := env.inboxID(t, storeID)
	env.exec(t, `UPDATE ai_inboxes SET memory_nightly_skips = $1 WHERE id = $2`, storeobs.NightlyBehindAlertNights-1, inbox)
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)

	env.exec(t, `UPDATE ai_inboxes SET memory_nightly_skips = $1 WHERE id = $2`, storeobs.NightlyBehindAlertNights, inbox)
	env.tick(t, alertDay1, 12)
	bodies := env.requireAlerts(t, 1)
	if !strings.Contains(bodies[0], fmt.Sprintf("连续 %d 晚", storeobs.NightlyBehindAlertNights)) {
		t.Fatalf("body = %q", bodies[0])
	}
	env.tick(t, alertDay1, 13)
	env.requireAlerts(t, 1)

	env.exec(t, `UPDATE ai_inboxes SET memory_nightly_skips = 0 WHERE id = $1`, inbox)
	env.tick(t, alertDay1, 14)
	if active, ok := env.states(t, storeID)["memory_nightly_behind"]; !ok || active {
		t.Fatalf("memory_nightly_behind state = %v (found %v), want resolved", active, ok)
	}
	env.requireAlerts(t, 1)
}

// 员工离职后夜间定时器撤掉、晚数不会再清零，它的收件箱不再算进「夜间整理落后」的告警。
func TestAlertMemoryNightlyBehindIgnoresDeactivatedStaffInbox(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	var staffInbox dbgen.AiInbox
	err := db.InTenant(t.Context(), env.shop.Pool, env.shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		staffInbox, err = storeai.EnsureInbox(t.Context(), q, storeID, &env.owner)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	env.exec(t, `UPDATE ai_inboxes SET memory_nightly_skips = $1 WHERE id = $2`, storeobs.NightlyBehindAlertNights, staffInbox.ID)
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 1)

	env.exec(t, `UPDATE staff SET active = false, deactivated_at = now() WHERE id = $1`, env.owner)
	env.tick(t, alertDay1, 12)
	if active, ok := env.states(t, storeID)["memory_nightly_behind"]; !ok || active {
		t.Fatalf("memory_nightly_behind state = %v (found %v), want resolved after the staff left", active, ok)
	}
}

func TestAlertDraftRejections(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	created := at("2026-11-24", 10, 0)
	env.drafts(t, storeID, 9, 9, 0, created) // 起草数不够
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)
	env.exec(t, `DELETE FROM ai_drafts WHERE store_id = $1`, storeID)

	// 一半是 AI 自己撤回的：既不算起草也不算被拒，剩 10 张里被拒 4 张。
	env.drafts(t, storeID, 20, 4, 10, created)
	env.tick(t, alertDay1, 12)
	env.requireAlerts(t, 0)
	env.exec(t, `DELETE FROM ai_drafts WHERE store_id = $1`, storeID)

	// 9 张真起草（6 张被拒），另有 3 张是 AI 自己撤回的：撤回的不算起草，所以不到 10 张。
	env.drafts(t, storeID, 12, 6, 3, created)
	env.tick(t, alertDay1, 13)
	env.requireAlerts(t, 0)
	env.exec(t, `DELETE FROM ai_drafts WHERE store_id = $1`, storeID)

	env.drafts(t, storeID, 10, 5, 0, created) // 刚好 10 张、一半被拒
	env.tick(t, alertDay1, 14)
	bodies := env.requireAlerts(t, 1)
	if !strings.Contains(bodies[0], "起草 10 张") || !strings.Contains(bodies[0], "被拒 5 张") || !strings.Contains(bodies[0], "待处理") {
		t.Fatalf("body = %q", bodies[0])
	}
	env.tick(t, alertDay1, 15)
	env.requireAlerts(t, 1)

	env.exec(t, `UPDATE ai_drafts SET status = 'pending' WHERE store_id = $1`, storeID)
	env.tick(t, alertDay1, 16)
	env.exec(t, `UPDATE ai_drafts SET status = 'rejected' WHERE store_id = $1`, storeID)
	env.tick(t, alertDay1, 17)
	env.requireAlerts(t, 2)
}

func TestAlertAnswerLatency(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	env.chatTurns(t, storeID, 30, 2000, at("2026-11-23", 10, 0))
	env.chatTurns(t, storeID, 9, 9000, at(alertDay1, 10, 30)) // 近期回答不够 10 次
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)

	env.chatTurns(t, storeID, 1, 9000, at(alertDay1, 11, 30))
	env.tick(t, alertDay1, 12)
	bodies := env.requireAlerts(t, 1)
	if !strings.Contains(bodies[0], "9.0 秒") || !strings.Contains(bodies[0], "2.0 秒") {
		t.Fatalf("body = %q", bodies[0])
	}
	env.tick(t, alertDay1, 13)
	env.requireAlerts(t, 1)

	env.exec(t, `DELETE FROM ai_chat_turns WHERE store_id = $1 AND started_at >= $2`, storeID, at(alertDay1, 0, 0))
	env.tick(t, alertDay1, 14)
	env.chatTurns(t, storeID, 12, 9000, at(alertDay1, 14, 30))
	env.tick(t, alertDay1, 15)
	env.requireAlerts(t, 2)
}

func TestAlertAnswerLatencyIgnoresFastShopsAndSmallBaselines(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	env.chatTurns(t, storeID, 30, 500, at("2026-11-23", 10, 0))
	env.chatTurns(t, storeID, 12, 4000, at(alertDay1, 10, 30)) // 8 倍，但不到 5 秒
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)

	other := env.otherStore(t)
	env.chatTurns(t, other, 29, 1000, at("2026-11-23", 10, 0)) // 对照不到 30 次
	env.chatTurns(t, other, 12, 20000, at(alertDay1, 10, 30))
	third := env.otherStore(t)
	env.chatTurns(t, third, 30, 6000, at("2026-11-23", 10, 0)) // 变慢不到 2 倍：9 秒对 6 秒
	env.chatTurns(t, third, 12, 9000, at(alertDay1, 10, 30))
	env.tick(t, alertDay1, 11) // 别店的定时器这一轮建出来
	env.tick(t, alertDay1, 12)
	for _, store := range []uuid.UUID{other, third} {
		if states := env.states(t, store); len(states) != 0 {
			t.Fatalf("states = %v", states)
		}
	}
}

func TestAlertsOfOneStoreDoNotAffectAnother(t *testing.T) {
	env := newAlertEnv(t)
	mainStore := env.shop.Res.StoreID
	other := env.otherStore(t)
	env.failedEvents(t, other, 6, at(alertDay1, 9, 0))
	env.drafts(t, other, 12, 12, 0, at("2026-11-24", 10, 0))
	env.toolSession(t, other, "create_customer", 40, 40, at(alertDay1, 10, 30))
	env.retryingEvent(t, other)
	env.chatTurns(t, other, 30, 2000, at("2026-11-23", 10, 0))
	env.chatTurns(t, other, 12, 9000, at(alertDay1, 10, 30))
	env.tick(t, alertDay1, 11) // 别店的定时器这一轮才建出来
	env.tick(t, alertDay1, 12)
	env.requireAlerts(t, 0)
	if states := env.states(t, mainStore); len(states) != 0 {
		t.Fatalf("main store states = %v", states)
	}
	otherStates := env.states(t, other)
	for _, metric := range []string{"failed_events", "draft_rejections", "tool_errors:create_customer", "retrying_events", "answer_latency"} {
		if !otherStates[metric] {
			t.Fatalf("other store states = %v, want %s active", otherStates, metric)
		}
	}

	// 本店出问题，别店的告警状态不受影响，提醒只算本店一次。
	env.failedEvents(t, mainStore, 3, at(alertDay1, 12, 30))
	env.tick(t, alertDay1, 13)
	env.requireAlerts(t, 1)
	if states := env.states(t, mainStore); !states["failed_events"] || len(states) != 1 {
		t.Fatalf("main store states = %v", states)
	}
}

func TestAlertTextHasNoCustomerNameOrPhone(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	setDailyLimit(t, env.shop, 10)
	spendToday(t, env.shop, at(alertDay1, 10, 0), 11)
	env.failedEvents(t, storeID, 4, at(alertDay1, 9, 0))
	env.retryingEvent(t, storeID)
	env.drafts(t, storeID, 12, 12, 0, at("2026-11-24", 10, 0))
	env.toolSession(t, storeID, "create_customer", 30, 30, at(alertDay1, 10, 30))
	env.chatTurns(t, storeID, 30, 2000, at("2026-11-23", 10, 0))
	env.chatTurns(t, storeID, 12, 9000, at(alertDay1, 10, 30))
	env.tick(t, alertDay1, 11)
	bodies := env.requireAlerts(t, 5)
	phone := regexp.MustCompile(`\d{11}`)
	for _, body := range bodies {
		if strings.Contains(body, "张先生") || phone.MatchString(body) {
			t.Fatalf("alert body carries personal data: %q", body)
		}
	}
	// 运行记录里那句话也一样。
	for _, session := range allSessionsWithAlerts(t, env.shop, storeInbox(t, env.shop).ID) {
		if strings.Contains(string(session.Messages), "张先生") || phone.MatchString(string(session.Messages)) {
			t.Fatalf("run record carries personal data: %s", session.Messages)
		}
	}
}

func TestAlertCheckRunsWithoutAModel(t *testing.T) {
	env := newAlertEnv(t)
	setDailyLimit(t, env.shop, 10)
	spendToday(t, env.shop, at(alertDay1, 10, 0), 9)
	env.runner.Model = nil // 没配模型：检查不碰模型，照常出结果，事件不会因为「模型未配置」失败重试
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 1)
	for _, event := range allEventsWithAlerts(t, env.shop, storeInbox(t, env.shop).ID) {
		if event.Status != "done" {
			t.Fatalf("event = %+v", event)
		}
	}
}

// 验证重写后的 AlertToolCalls 在行级安全事务下走 ai_tool_calls_tenant_store_called 复合索引，不再扫描 JSONB。
func TestAlertToolCallsUsesCompositeIndex(t *testing.T) {
	env := newAlertEnv(t)
	storeID := env.shop.Res.StoreID
	env.toolSession(t, storeID, "list_items", 25, 2, at(alertDay1, 10, 30))
	env.exec(t, `ANALYZE ai_tool_calls`)

	ctx := context.Background()
	tx := dbtest.AppTx(t, env.shop.Pool, env.shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	// 样本只有 25 行时规划器可能偏好 Seq Scan，关闭 seqscan 验证复合索引可直接命中该查询与 RLS 条件。
	dbtest.Exec(t, tx, "SET LOCAL enable_seqscan = off")
	rows, err := tx.Query(ctx, `EXPLAIN (FORMAT TEXT)
		SELECT tool_name::text AS tool, count(*)::bigint AS calls, (count(*) FILTER (WHERE NOT ok))::bigint AS failures
		FROM ai_tool_calls
		WHERE store_id = $1 AND called_at >= $2::timestamptz AND called_at < $3::timestamptz
		GROUP BY tool_name ORDER BY tool_name`,
		storeID, at(alertDay1, 0, 0), at(alertDay1, 12, 0))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line)
		plan.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	planText := plan.String()
	if !strings.Contains(planText, "Index Scan") || (!strings.Contains(planText, "ai_tool_calls_tenant_store_called") && !strings.Contains(planText, "ai_tool_calls_tenant_store_tool_called")) {
		t.Fatalf("expected EXPLAIN plan to use composite index on ai_tool_calls, got:\n%s", planText)
	}
}

// 端到端验证：员工对话（只读工具、失败工具、一次起草 fill_order、重名点选 fill_order）写入 ai_tool_calls，
// 聚合查询与 AlertToolCalls 均可直接命中。
func TestAIToolCallsEndToEndChatTelemetry(t *testing.T) {
	shop := open(t)
	now := at(alertDay1, 10, 30)
	shop.SetNow(now)

	// 准备开单所需基础资料：大工岗位、阿峰、剪发、王姐与两位重名的李先生。
	pos := shop.Call(t, shop.Owner, "create_position", map[string]any{"name": "大工"}, 200).Body["id"].(string)
	stylistID, _ := shop.Hire("阿峰", "002", "telemetry-stylist", shop.Role("发型师"))
	shop.Call(t, shop.Owner, "update_staff", map[string]any{"staff_id": stylistID, "name": "阿峰", "number": "002", "position_id": pos}, 200)
	shop.Call(t, shop.Owner, "create_item", map[string]any{
		"name": "剪发", "price": "68.00", "discountable": true,
		"labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions":    []any{map[string]any{"position_id": pos, "required": true}},
		"level_prices": []any{}, "member_prices": []any{},
	}, 200)
	shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "王姐", "phone": "13800000101", "gender": "female"}, 200)
	shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "李先生", "phone": "13800000102", "gender": "male"}, 200)
	shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "李先生", "phone": "13800000103", "gender": "male"}, 200)

	model := &scriptedModel{
		turns: []ai.Message{
			{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
				{ID: "t1", Name: "list_items", Arguments: `{}`},
				{ID: "t2", Name: "fill_order", Arguments: `{"customer":{"text":"王姐"},"items":[{"item":{"text":"剪发"},"staff":[{"who":{"text":"阿峰"}}]}]}`},
				{ID: "t3", Name: "fill_order", Arguments: `{"customer":{"text":"李先生"},"items":[{"item":{"text":"剪发"},"staff":[{"who":{"text":"阿峰"}}]}]}`},
				{ID: "t4", Name: "get_order", Arguments: `{"order_id":"not-a-uuid"}`},
			}},
			{Role: ai.RoleAssistant, Content: "已为您起草王姐的开单草稿，李先生有重名请在卡片上点选。"},
		},
	}
	shop.SetAIModel(model)
	runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return model }, Logger: discardLogger()}
	shop.Call(t, shop.Owner, "send_ai_message", map[string]any{"content": "给王姐和李先生开单"}, 200)
	storeai.RunOnce(t.Context(), shop.Pool, func() time.Time { return now }, runner.Run, discardLogger())

	ctx := context.Background()
	since := pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true}
	until := pgtype.Timestamptz{Time: now.Add(time.Minute), Valid: true}
	err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		slots, err := q.AISlotfillOutcomeSummary(ctx, dbgen.AISlotfillOutcomeSummaryParams{StoreID: shop.Res.StoreID, Since: since, Until: until})
		if err != nil {
			return err
		}
		if len(slots) != 1 || slots[0].ToolName != "fill_order" || slots[0].Calls != 2 || slots[0].DraftCount != 1 || slots[0].ChoiceCount != 1 {
			t.Fatalf("slotfill summary = %+v, want 1 draft + 1 choice", slots)
		}
		byTool, err := q.AIToolCallSummaryByTool(ctx, dbgen.AIToolCallSummaryByToolParams{StoreID: shop.Res.StoreID, Since: since, Until: until})
		if err != nil {
			return err
		}
		got := map[string]dbgen.AIToolCallSummaryByToolRow{}
		for _, row := range byTool {
			got[row.ToolName] = row
		}
		if got["list_items"].OkCalls != 1 {
			t.Fatalf("list_items = %+v", got["list_items"])
		}
		if got["get_order"].ErrorCalls != 1 || got["get_order"].ValidationErrors != 1 {
			t.Fatalf("get_order = %+v", got["get_order"])
		}
		alertRows, err := q.AlertToolCalls(ctx, dbgen.AlertToolCallsParams{StoreID: shop.Res.StoreID, Since: since, Until: until})
		if err != nil {
			return err
		}
		if len(alertRows) != 3 {
			t.Fatalf("alertRows = %+v, want 3 tools", alertRows)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 员工点选卡片后的 submit_fill 不进填槽命中率告警：算进去的话下面是 14/20 = 70%，就不告警了。
func TestAlertSlotfillHitRateIgnoresSubmitFill(t *testing.T) {
	env := newAlertEnv(t)
	insert := func(tool, outcome string, n int) {
		for range n {
			env.exec(t, `INSERT INTO ai_tool_calls (tenant_id, store_id, called_at, run_kind, tool_name, channel, ok, error_kind, latency_ms, outcome)
				VALUES ($1,$2,$3,'chat',$4,'ai_chat',true,'none',25,$5)`,
				env.shop.Res.TenantID, env.shop.Res.StoreID, at(alertDay1, 10, 30), tool, outcome)
		}
	}
	insert("fill_order", ai.ToolOutcomeDraft, 4)
	insert("fill_order", ai.ToolOutcomeChoice, 6)
	insert("submit_fill", ai.ToolOutcomeDraft, 10)

	env.tick(t, alertDay1, 11)
	body := env.requireAlerts(t, 1)[0]
	if want := "填槽调用 10 次、一次命中 4 次（40%，阈值 50%）。具体看「设置」里的「AI 成效」。"; !strings.Contains(body, want) {
		t.Fatalf("alert body = %q, want it to contain %q", body, want)
	}
}
