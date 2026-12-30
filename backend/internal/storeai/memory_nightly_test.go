package storeai_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/staff"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 夜间整理（#600）的测试：员工在 11-27 10:00 前后留下自动写的笔记和那一轮的调用过程，11-28 03:30（营业日结束点 03:00 之后）整理。

type nightlyEnv struct {
	shop    *optest.Shop
	staffID uuid.UUID
	token   string
	inbox   dbgen.AiInbox
	mc      *memoryClassifier
	runner  *storeai.Runner
	day     time.Time // 写笔记的时刻
	night   time.Time // 整理的时刻
	logs    *logBuffer
}

func newNightlyEnv(t *testing.T) *nightlyEnv {
	t.Helper()
	mc := &memoryClassifier{}
	shop, day, staffID, token := chatShop(t, nil)
	shop.SetNow(day.AddDate(0, 0, -1))
	shop.Call(t, shop.Owner, "change_setting", map[string]any{"key": settings.KeyBusinessDayEnd, "value": "03:00", "effective_from": "2026-11-27"}, 200)
	shop.SetNow(day)
	inbox := staffInbox(t, shop, staffID)
	logs := &logBuffer{}
	runner := memoryRunner(shop, &scriptedModel{}, mc)
	runner.Logger = slog.New(slog.NewTextHandler(logs, nil))
	env := &nightlyEnv{shop: shop, staffID: staffID, token: token, inbox: inbox, mc: mc, runner: runner, day: day, night: at("2026-11-28", 3, 30), logs: logs}
	// 先跑一轮，让每个收件箱的夜间整理定时器建出来（到点 11-28 03:30）。
	runOnce(t, shop, day, runner.Run)
	return env
}

func (e *nightlyEnv) mustWriteMeta(t *testing.T, path, content string, meta aimemory.MemoryMeta, at time.Time) {
	t.Helper()
	if err := writeMemoryMeta(e.shop, e.inbox.ID, path, content, meta, at); err != nil {
		t.Fatal(err)
	}
}

func (e *nightlyEnv) seedPriceNote(t *testing.T, at time.Time) {
	t.Helper()
	run := uuid.New()
	e.writeAuto(t, e.inbox.ID, "notes/price.md", "洗剪吹 100 元", run, at)
	e.addTrace(t, e.staffID, run, toolTrace("洗剪吹多少钱", "洗剪吹 80 元"))
}

func hookNightlyClassifier(mc *memoryClassifier, hook func()) ai.Model {
	return aitest.Func(func(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
		if messages[0].Content == storeai.MemoryNightlyPromptForTest {
			hook()
		}
		return mc.Chat(ctx, messages, tools)
	})
}

// writeAuto 写一条自动提取写下的笔记，记下写它那一轮的事件编号。
func (e *nightlyEnv) writeAuto(t *testing.T, inboxID uuid.UUID, path, content string, eventID uuid.UUID, at time.Time) {
	t.Helper()
	meta := aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceAuto, Durable: true}
	err := db.InTenant(t.Context(), e.shop.Pool, e.shop.Res.TenantID, func(q *dbgen.Queries) error {
		return aimemory.WriteMemory(t.Context(), q, at, inboxID, path, content, meta, aimemory.MemoryChange{Origin: aimemory.OriginAuto, EventID: &eventID})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// addTrace 给员工的一个对话存一轮调用过程（run_id 是那一轮的第一个事件编号）。
func (e *nightlyEnv) addTrace(t *testing.T, staffID uuid.UUID, runID uuid.UUID, messages []ai.Message) {
	t.Helper()
	e.addTraceAt(t, staffID, runID, messages, e.day)
}

// addTraceAt 同 addTrace，调用过程记在 at 这一刻。
func (e *nightlyEnv) addTraceAt(t *testing.T, staffID uuid.UUID, runID uuid.UUID, messages []ai.Message, at time.Time) {
	t.Helper()
	conversation := uuid.New()
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	pool, res := e.shop.Pool, e.shop.Res
	if _, err := pool.Exec(t.Context(), `INSERT INTO ai_conversations (id, tenant_id, store_id, staff_id, title, created_at, updated_at) VALUES ($1,$2,$3,$4,'对话',$5,$5)`,
		conversation, res.TenantID, res.StoreID, staffID, e.day); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO ai_chat_traces (tenant_id, store_id, conversation_id, run_id, ok, messages, created_at) VALUES ($1,$2,$3,$4,true,$5,$6)`,
		res.TenantID, res.StoreID, conversation, runID.String(), raw, at); err != nil {
		t.Fatal(err)
	}
}

// addRunSession 给一个收件箱存一次运行：事件 eventID 处理完，运行会话里是 messages。
func (e *nightlyEnv) addRunSession(t *testing.T, inboxID, eventID uuid.UUID, messages []ai.Message) uuid.UUID {
	t.Helper()
	session := uuid.New()
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	pool, res := e.shop.Pool, e.shop.Res
	if _, err := pool.Exec(t.Context(), `INSERT INTO ai_sessions (tenant_id, store_id, id, inbox_id, status, messages, created_at, updated_at) VALUES ($1,$2,$3,$4,'closed',$5,$6,$6)`,
		res.TenantID, res.StoreID, session, inboxID, raw, e.day); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO ai_inbox_events (tenant_id, store_id, id, inbox_id, kind, source_key, status, not_before, session_id, created_at, done_at) VALUES ($1,$2,$3,$4,'request',$5,'done',$6,$7,$6,$6)`,
		res.TenantID, res.StoreID, eventID, inboxID, "seed:"+eventID.String(), e.day, session); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO ai_run_ends (tenant_id, store_id, inbox_id, session_id, end_reason, ended_at) VALUES ($1,$2,$3,$4,'natural',$5)`,
		res.TenantID, res.StoreID, inboxID, session, e.day); err != nil {
		t.Fatal(err)
	}
	return session
}

// extendRunSession 把会话接着跑了一次：消息换成 messages（含之前的历史），更新时间和这次运行的结束都记在 at。
func (e *nightlyEnv) extendRunSession(t *testing.T, inboxID, session uuid.UUID, messages []ai.Message, at time.Time) {
	t.Helper()
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	pool, res := e.shop.Pool, e.shop.Res
	if _, err := pool.Exec(t.Context(), `UPDATE ai_sessions SET messages = $1, updated_at = $2 WHERE id = $3`, raw, at, session); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO ai_run_ends (tenant_id, store_id, inbox_id, session_id, end_reason, ended_at) VALUES ($1,$2,$3,$4,'natural',$5)`,
		res.TenantID, res.StoreID, inboxID, session, at); err != nil {
		t.Fatal(err)
	}
}

func (e *nightlyEnv) runNight(t *testing.T) {
	t.Helper()
	runOnce(t, e.shop, e.night, e.runner.Run)
}

// toolTrace 是一轮调用过程：员工问价格，工具结果说价格是 80。
func toolTrace(question, result string) []ai.Message {
	return []ai.Message{
		{Role: ai.RoleSystem, Content: "系统提示不该出现在核对用的输入里"},
		{Role: ai.RoleUser, Content: question},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "lookup_price", Arguments: `{"item":"洗剪吹"}`}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: result},
		{Role: ai.RoleAssistant, Content: "好的"},
	}
}

func nightlyCorrections(items ...map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"corrections": items, "remove": []string{}, "merge": []any{}})
	return string(raw)
}

type fileRow struct {
	exists  bool
	content string
	source  string
	written *uuid.UUID
}

func (e *nightlyEnv) file(t *testing.T, inboxID uuid.UUID, path string) fileRow {
	t.Helper()
	var row fileRow
	rows, err := e.shop.Pool.Query(t.Context(), `SELECT content, source, written_event_id FROM ai_memory_files WHERE inbox_id = $1 AND path = $2`, inboxID, path)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		row.exists = true
		if err := rows.Scan(&row.content, &row.source, &row.written); err != nil {
			t.Fatal(err)
		}
	}
	return row
}

type versionRow struct {
	content string
	action  string
	origin  string
}

func (e *nightlyEnv) versions(t *testing.T, inboxID uuid.UUID, path string) []versionRow {
	t.Helper()
	rows, err := e.shop.Pool.Query(t.Context(), `SELECT content, action, origin FROM ai_memory_versions WHERE inbox_id = $1 AND path = $2 ORDER BY created_at, id`, inboxID, path)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []versionRow
	for rows.Next() {
		var v versionRow
		if err := rows.Scan(&v.content, &v.action, &v.origin); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func (e *nightlyEnv) watermark(t *testing.T, inboxID uuid.UUID) *time.Time {
	t.Helper()
	var until *time.Time
	if err := e.shop.Pool.QueryRow(t.Context(), `SELECT memory_consolidated_until FROM ai_inboxes WHERE id = $1`, inboxID).Scan(&until); err != nil {
		t.Fatal(err)
	}
	return until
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

func nightlyEventsOf(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiInboxEvent {
	t.Helper()
	var out []dbgen.AiInboxEvent
	for _, event := range allEvents(t, shop, inboxID) {
		if event.Kind == storeai.EventPeriodicDue && strings.Contains(string(event.Payload), aimemory.MemoryNightly) {
			out = append(out, event)
		}
	}
	return out
}

func TestNightlyTimersExistForEveryInbox(t *testing.T) {
	env := newNightlyEnv(t)
	for name, inboxID := range map[string]uuid.UUID{"store": storeInbox(t, env.shop).ID, "staff": env.inbox.ID} {
		var timer dbgen.AiTimer
		ok := false
		for _, candidate := range rawTimers(t, env.shop, inboxID) {
			if candidate.PeriodicKey != nil && *candidate.PeriodicKey == aimemory.MemoryNightly {
				timer, ok = candidate, true
			}
		}
		if !ok || timer.Status != "scheduled" || !timer.DueAt.Time.Equal(at("2026-11-28", 3, 30)) {
			t.Fatalf("%s inbox nightly timer = %+v", name, timer)
		}
	}
}

// 改了跨日时间，整理跟着走：跨日后半小时；跨日到整理之间和凌晨加班时算出来的都是同一晚，过了才排下一晚。
func TestNightlyTimerFollowsTheBusinessDayEnd(t *testing.T) {
	env := newNightlyEnv(t)
	env.shop.Call(t, env.shop.Owner, "change_setting", map[string]any{"key": settings.KeyBusinessDayEnd, "value": "05:00", "effective_from": "2026-11-28"}, 200)
	for _, tc := range []struct{ now, want time.Time }{
		{at("2026-11-28", 2, 0), at("2026-11-28", 3, 30)}, // 11-27 这天还是 3 点结束
		{at("2026-11-28", 12, 0), at("2026-11-29", 5, 30)},
		{at("2026-11-29", 3, 45), at("2026-11-29", 5, 30)},
		{at("2026-11-29", 5, 10), at("2026-11-29", 5, 30)},
		{at("2026-11-29", 5, 30), at("2026-11-30", 5, 30)},
	} {
		// 过点没跑的会留着先补跑，这里只看算出来的下一次，先挪到还没到点。
		if _, err := env.shop.Pool.Exec(t.Context(), "UPDATE ai_timers SET due_at = $1 WHERE periodic_key = $2", at("2027-01-01", 0, 0), aimemory.MemoryNightly); err != nil {
			t.Fatal(err)
		}
		inTenant(t, env.shop, func(q *dbgen.Queries) (int64, error) {
			return aimemory.AlignNightlyTimers(t.Context(), q, env.shop.Res.StoreID, tc.now)
		})
		for _, timer := range rawTimers(t, env.shop, env.inbox.ID) {
			if timer.PeriodicKey != nil && *timer.PeriodicKey == aimemory.MemoryNightly && !timer.DueAt.Time.Equal(tc.want) {
				t.Fatalf("at %s nightly due = %s, want %s", tc.now, timer.DueAt.Time.In(settings.Location), tc.want)
			}
		}
	}
}

func TestNightlyTimerIsCancelledForADeactivatedStaff(t *testing.T) {
	env := newNightlyEnv(t)
	env.shop.Call(t, env.shop.Owner, "deactivate_staff", map[string]any{"staff_id": env.staffID}, 200)
	runOnce(t, env.shop, env.day, env.runner.Run)
	for _, timer := range rawTimers(t, env.shop, env.inbox.ID) {
		if timer.PeriodicKey != nil && *timer.PeriodicKey == aimemory.MemoryNightly && timer.Status != "cancelled" {
			t.Fatalf("nightly timer after deactivate = %+v", timer)
		}
	}
}

func TestNightlyCorrectsAContradictedAutoNote(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedPriceNote(t, env.day)
	env.mc.nightly = nightlyCorrections(map[string]any{"path": "notes/price.md", "action": "correct", "content": "洗剪吹 80 元"})
	env.runNight(t)

	if got := env.file(t, env.inbox.ID, "notes/price.md"); got.content != "洗剪吹 80 元" || got.written != nil {
		t.Fatalf("note = %+v, want corrected and no longer tied to a run", got)
	}
	versions := env.versions(t, env.inbox.ID, "notes/price.md")
	if len(versions) != 1 || versions[0].content != "洗剪吹 100 元" || versions[0].origin != aimemory.OriginConsolidate || versions[0].action != aimemory.ActionConsolidate {
		t.Fatalf("versions = %+v, want the old content with origin consolidate", versions)
	}
	if n := countRows(t, env.shop, "SELECT count(*) FROM ai_memory_versions WHERE path = 'notes/price.md' AND event_id IS NOT NULL"); n != 1 {
		t.Fatalf("versions that name the nightly event = %d, want 1", n)
	}
	if got := readMemory(t, env.shop, env.inbox.ID, "index.md"); !strings.Contains(got, "notes/price.md") {
		t.Fatalf("index.md = %q", got)
	}
	// 模型看到了笔记和工具结果，没看到系统提示。
	sent := env.mc.lastUser("nightly")
	if !strings.Contains(sent, "洗剪吹 100 元") || !strings.Contains(sent, "工具结果：洗剪吹 80 元") || strings.Contains(sent, "系统提示不该出现") {
		t.Fatalf("nightly input = %q", sent)
	}
	// 下一晚同一条不再核对：没有新写入也没有新记录，不调模型。
	before := env.mc.count("nightly")
	env.night = at("2026-11-29", 3, 30)
	env.runNight(t)
	if env.mc.count("nightly") != before {
		t.Fatalf("nightly calls grew from %d to %d on an idle night", before, env.mc.count("nightly"))
	}
}

func TestNightlyDeletesAContradictedNote(t *testing.T) {
	env := newNightlyEnv(t)
	run := uuid.New()
	env.writeAuto(t, env.inbox.ID, "notes/old.md", "周一不营业", run, env.day)
	env.addTrace(t, env.staffID, run, toolTrace("周一营业吗", "周一正常营业"))
	env.mc.nightly = nightlyCorrections(map[string]any{"path": "notes/old.md", "action": "delete"})
	env.runNight(t)
	if env.file(t, env.inbox.ID, "notes/old.md").exists {
		t.Fatal("contradicted note is still there")
	}
	versions := env.versions(t, env.inbox.ID, "notes/old.md")
	if len(versions) != 1 || versions[0].content != "周一不营业" || versions[0].origin != aimemory.OriginConsolidate {
		t.Fatalf("versions = %+v", versions)
	}
}

func TestNightlyLeavesAHandWrittenNoteAlone(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedPriceNote(t, env.day)
	// 人后来接手了这条笔记：来源改成 manual。
	if _, err := env.shop.Pool.Exec(t.Context(), `UPDATE ai_memory_files SET source = 'manual' WHERE inbox_id = $1 AND path = 'notes/price.md'`, env.inbox.ID); err != nil {
		t.Fatal(err)
	}
	// 另有一条要核对的自动笔记，让这一晚调用模型；模型对两条都给了改正。
	other := uuid.New()
	env.writeAuto(t, env.inbox.ID, "notes/other.md", "用 A 牌子", other, env.day)
	env.addTrace(t, env.staffID, other, toolTrace("用哪个牌子", "用 B 牌子"))
	env.mc.nightly = nightlyCorrections(
		map[string]any{"path": "notes/price.md", "action": "correct", "content": "被改掉了"},
		map[string]any{"path": "notes/other.md", "action": "correct", "content": "用 B 牌子"},
	)
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "notes/price.md"); got.content != "洗剪吹 100 元" || got.source != aimemory.SourceManual {
		t.Fatalf("hand-written note = %+v, want untouched", got)
	}
	if v := env.versions(t, env.inbox.ID, "notes/price.md"); len(v) != 0 {
		t.Fatalf("hand-written note has versions %+v", v)
	}
	if got := env.file(t, env.inbox.ID, "notes/other.md"); got.content != "用 B 牌子" {
		t.Fatalf("auto note = %+v, want corrected", got)
	}
	for _, kind := range []string{"nightly", "organize"} {
		if env.mc.count(kind) == 0 {
			t.Fatalf("the %s step did not run", kind)
		}
		if strings.Contains(env.mc.lastUser(kind), "洗剪吹 100 元") {
			t.Fatalf("a hand-written note was sent to the model in the %s step", kind)
		}
	}
}

func TestNightlyWithoutNewWritesDoesNotCallTheModel(t *testing.T) {
	env := newNightlyEnv(t)
	// 有一条老的非人手写笔记，但当天没有新写入。
	env.mustWriteMeta(t, "notes/old.md", "老做法", aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceAuto, Durable: true}, env.day.AddDate(0, 0, -3))
	// 窗口里有别的运行记录（汇总、回访等周期运行天天有），也不算新写入。
	env.addRunSession(t, env.inbox.ID, uuid.New(), []ai.Message{{Role: ai.RoleAssistant, Content: "今日汇总"}})
	env.runNight(t)
	if n := env.mc.count("nightly"); n != 0 {
		t.Fatalf("nightly model calls = %d, want 0", n)
	}
	events := nightlyEventsOf(t, env.shop, env.inbox.ID)
	if len(events) != 1 || events[0].Status != "done" {
		t.Fatalf("events = %+v", events)
	}
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(at("2026-11-28", 3, 0)) {
		t.Fatalf("watermark = %v, want 11-28 03:00", until)
	}
}

func TestNightlyCatchesUpAMissedDay(t *testing.T) {
	env := newNightlyEnv(t)
	env.runNight(t) // 第一晚：没有内容，只推进处理到的时间
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(at("2026-11-28", 3, 0)) {
		t.Fatalf("watermark after night 1 = %v", until)
	}
	// 11-28 白天写了一条笔记，之后 11-29、11-30 两晚都没有整理（比如服务停着），12-01 凌晨才跑。
	env.seedPriceNote(t, at("2026-11-28", 15, 0))
	env.mc.nightly = nightlyCorrections(map[string]any{"path": "notes/price.md", "action": "correct", "content": "洗剪吹 80 元"})
	env.night = at("2026-12-01", 3, 30)
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "notes/price.md"); got.content != "洗剪吹 80 元" {
		t.Fatalf("note = %+v, want the missed day caught up", got)
	}
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(at("2026-12-01", 3, 0)) {
		t.Fatalf("watermark = %v, want 12-01 03:00", until)
	}
}

func TestNightlyCatchUpStopsAtTheTraceRetention(t *testing.T) {
	env := newNightlyEnv(t)
	run := uuid.New()
	old := at("2026-11-10", 10, 0) // 比整理那晚早 18 天，超出调用过程的保留期
	env.writeAuto(t, env.inbox.ID, "notes/stale.md", "说法一", run, old)
	env.runNight(t)
	if n := env.mc.count("nightly"); n != 0 {
		t.Fatalf("nightly model calls = %d, want 0 for a note older than the retention", n)
	}
}

func TestNightlyIsolatesInboxesAndTenants(t *testing.T) {
	env := newNightlyEnv(t)
	store := storeInbox(t, env.shop)
	otherStaff, _ := env.shop.Hire("小王", "003", "wang01", env.shop.Role("发型师"))
	runOnce(t, env.shop, env.day, env.runner.Run) // 新员工的收件箱和夜间整理定时器在这一轮建出来
	otherInbox := staffInbox(t, env.shop, otherStaff)

	// 同一个事件编号：员工 A 的对话里有调用过程；门店收件箱和员工 B 收件箱各有一条笔记指向它，它们不该读到员工 A 的对话。
	run := uuid.New()
	env.addTrace(t, env.staffID, run, toolTrace("私密问题", "只有员工 A 看得到的结果"))
	env.writeAuto(t, store.ID, "notes/store.md", "门店笔记", run, env.day)
	env.writeAuto(t, otherInbox.ID, "notes/b.md", "员工 B 笔记", run, env.day)
	runB := uuid.New()
	env.addTrace(t, otherStaff, runB, toolTrace("B 的问题", "B 的结果"))
	env.writeAuto(t, otherInbox.ID, "notes/b2.md", "员工 B 另一条", runB, env.day)
	env.runNight(t)

	for _, sent := range env.mc.users["nightly"] {
		if strings.Contains(sent, "只有员工 A 看得到的结果") && (strings.Contains(sent, "notes/store.md") || strings.Contains(sent, "B 的结果")) {
			t.Fatalf("a call carried staff A's conversation with another inbox's notes: %q", sent)
		}
	}
	for _, sent := range env.mc.users["nightly"] {
		if strings.Contains(sent, "notes/store.md") && strings.Contains(sent, "B 的结果") {
			t.Fatalf("a call mixed inboxes: %q", sent)
		}
	}
	if n := env.mc.count("nightly"); n != 3 {
		t.Fatalf("nightly model calls = %d, want one each for the store inbox, staff A (a conversation record) and staff B: %q", n, env.mc.users["nightly"])
	}

	// 别的租户看不到本店的笔记、调用过程。
	other, err := staff.Bootstrap(context.Background(), env.shop.Pool, staff.BootstrapInput{
		TenantName: "第二家", StoreName: "第二家", OwnerName: "李老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.InTenant(t.Context(), env.shop.Pool, other.TenantID, func(q *dbgen.Queries) error {
		rows, err := q.ListNightlyMemoryCandidates(t.Context(), dbgen.ListNightlyMemoryCandidatesParams{
			InboxID: otherInbox.ID, FromAt: timestampOf(env.day.AddDate(0, 0, -1)), ToAt: timestampOf(env.night),
		})
		if err != nil || len(rows) != 0 {
			t.Fatalf("another tenant reads %d candidates, err = %v", len(rows), err)
		}
		if _, err := q.GetStaffChatTraceByRun(t.Context(), dbgen.GetStaffChatTraceByRunParams{StoreID: env.shop.Res.StoreID, StaffID: env.staffID, RunID: run.String()}); err == nil {
			t.Fatal("another tenant reads a chat trace")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNightlyDoesNotReadAnotherInboxsRunSession(t *testing.T) {
	env := newNightlyEnv(t)
	store := storeInbox(t, env.shop)
	// 门店收件箱的一次运行留下了会话；员工收件箱里有一条笔记指向同一个事件编号，它不该读到门店的会话。
	run := uuid.New()
	env.addRunSession(t, store.ID, run, toolTrace("门店内部的问题", "只有门店运行看得到的结果"))
	env.writeAuto(t, env.inbox.ID, "notes/mine.md", "员工自己的笔记", run, env.day)
	env.runNight(t)
	for _, sent := range env.mc.users["nightly"] {
		if strings.Contains(sent, "只有门店运行看得到的结果") {
			t.Fatalf("a staff inbox call carried the store inbox's run session: %q", sent)
		}
	}
}

func TestNightlyStoreInboxUsesItsRunSession(t *testing.T) {
	env := newNightlyEnv(t)
	store := storeInbox(t, env.shop)
	run := uuid.New()
	env.writeAuto(t, store.ID, "notes/rule.md", "团购券可叠加", run, env.day)
	env.addRunSession(t, store.ID, run, toolTrace("核销团购券", "券不可叠加使用"))
	env.mc.nightly = nightlyCorrections(map[string]any{"path": "notes/rule.md", "action": "correct", "content": "团购券不可叠加"})
	env.runNight(t)
	if got := env.file(t, store.ID, "notes/rule.md"); got.content != "团购券不可叠加" {
		t.Fatalf("store note = %+v", got)
	}
	if v := env.versions(t, store.ID, "notes/rule.md"); len(v) != 1 || v[0].origin != aimemory.OriginConsolidate {
		t.Fatalf("versions = %+v", v)
	}
}

func TestNightlySkipsWhenTheDailySpendIsUsedUp(t *testing.T) {
	env := newNightlyEnv(t)
	setDailyLimit(t, env.shop, 10)
	env.mustWriteMeta(t, "progress/ancient.md", "太久以前的事", aimemory.MemoryMeta{Kind: aimemory.KindProgress, Source: aimemory.SourceChat}, env.day.AddDate(0, 0, -20))
	spendToday(t, env.shop, env.night.Add(-10*time.Minute), 10)
	env.seedPriceNote(t, env.day)
	env.mc.nightly = nightlyCorrections(map[string]any{"path": "notes/price.md", "action": "correct", "content": "洗剪吹 80 元"})
	runner := limitedRunner(t, env.shop, &scriptedModel{}, env.night)
	runner.Classifier = func() ai.Model { return namedModel{env.mc} }
	runner.Logger = env.runner.Logger
	runOnce(t, env.shop, env.night, runner.Run)

	if n := env.mc.count("nightly"); n != 0 {
		t.Fatalf("nightly model calls = %d, want 0 over the spend cap", n)
	}
	if got := env.file(t, env.inbox.ID, "notes/price.md"); got.content != "洗剪吹 100 元" {
		t.Fatalf("note = %+v, want untouched", got)
	}
	if !strings.Contains(env.logs.String(), "memory nightly skipped, daily spend limit reached") {
		t.Fatalf("log = %s", env.logs.String())
	}
	events := nightlyEventsOf(t, env.shop, env.inbox.ID)
	if len(events) != 1 || events[0].Status != "done" {
		t.Fatalf("events = %+v, want a skip, not a failure", events)
	}
	if until := env.watermark(t, env.inbox.ID); until != nil {
		t.Fatalf("watermark = %v, want it kept so the next night retries", until)
	}
	if env.file(t, env.inbox.ID, "progress/ancient.md").exists {
		t.Fatal("the expired progress file is still there: a skipped night must still clear it")
	}
}

func TestNightlyCallIsDeidentified(t *testing.T) {
	env := newNightlyEnv(t)
	addFakeCustomer(t, env.shop, fakeName1, fakePhone1, "")
	run := uuid.New()
	env.writeAuto(t, env.inbox.ID, "notes/habit.md", "喜欢短发", run, env.day)
	env.addTrace(t, env.staffID, run, toolTrace("查一下"+fakeName1, fakeName1+" 手机 "+fakePhone1+" 喜欢长发"))
	env.runNight(t)
	if env.mc.count("nightly") != 1 {
		t.Fatalf("nightly model calls = %d, want 1", env.mc.count("nightly"))
	}
	sent := env.mc.lastUser("nightly")
	requireNoPersonalData(t, sent, fakeName1, fakePhone1)
	if !strings.Contains(sent, "喜欢长发") {
		t.Fatalf("the evidence did not reach the model: %q", sent)
	}
}

func TestNightlyFailuresShowInTheRunRecordsWithoutBotheringTheOwner(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedPriceNote(t, env.day)
	env.mc.nightlyErr = errors.New("boom")
	now := env.night
	for range 6 {
		runOnce(t, env.shop, now, env.runner.Run)
		now = now.Add(time.Hour)
	}
	events := nightlyEventsOf(t, env.shop, env.inbox.ID)
	if len(events) != 1 || events[0].Status != "failed" || events[0].LastError == nil || !strings.Contains(*events[0].LastError, "memory nightly") {
		t.Fatalf("events = %+v, want one failed event with its reason", events)
	}
	if events[0].SessionID == nil {
		t.Fatal("the failed event is not tied to a run session, so run records cannot show it")
	}
	if got := env.file(t, env.inbox.ID, "notes/price.md"); got.content != "洗剪吹 100 元" {
		t.Fatalf("note = %+v, want untouched", got)
	}
	for _, row := range outboxRows(t, env.shop, env.shop.Res.OwnerID) {
		if row.SubjectKind == storeai.SubjectAIFailure {
			t.Fatalf("the owner got a failure notice: %+v", row)
		}
	}
	// 最后一次重试仍失败：这一晚算没整理完，水位线停在没处理的那份笔记，连续晚数只加一（三次重试不重复加）。
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(env.day) {
		t.Fatalf("watermark = %v, want it held at the unprocessed note %v", until, env.day)
	}
	if skips, _ := env.nightlySkips(t); skips != 1 {
		t.Fatalf("skips = %d, want the failed night counted once", skips)
	}
}

func TestNightlyCleansProgressAndMergesDuplicates(t *testing.T) {
	env := newNightlyEnv(t)
	progress := aimemory.MemoryMeta{Kind: aimemory.KindProgress, Source: aimemory.SourceChat}
	env.mustWriteMeta(t, "progress/done.md", "做完的事", progress, env.day)
	env.mustWriteMeta(t, "progress/ancient.md", "太久以前的事", progress, env.day.AddDate(0, 0, -20))
	env.mustWriteMeta(t, "progress/manual.md", "人写的进度", aimemory.MemoryMeta{Kind: aimemory.KindProgress, Source: aimemory.SourceManual}, env.day.AddDate(0, 0, -20))
	durable := aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceChat, Durable: true}
	for path, content := range map[string]string{"notes/a.md": "染发前先问过敏", "notes/b.md": "染发前先问过敏史", "notes/c.md": "周末加班"} {
		env.mustWriteMeta(t, path, content, durable, env.day)
	}
	run := uuid.New()
	env.writeAuto(t, env.inbox.ID, "notes/x.md", "新写的", run, env.day)
	env.addTrace(t, env.staffID, run, toolTrace("问", "答"))
	merge := func(from []string, into map[string]any) map[string]any {
		return map[string]any{"from": from, "into": into}
	}
	reply, _ := json.Marshal(map[string]any{
		"corrections": []any{},
		"remove":      []string{"progress/done.md", "progress/manual.md", "notes/c.md", "progress/missing.md"},
		"merge": []any{
			// 丢了 durable 内容（只留 a 的）：整条丢弃。
			merge([]string{"notes/a.md", "notes/b.md"}, map[string]any{"path": "notes/allergy.md", "kind": "practice", "durable": true, "content": "染发前先问过敏"}),
		},
	})
	env.mc.nightly = string(reply)
	env.runNight(t)

	if env.file(t, env.inbox.ID, "progress/done.md").exists {
		t.Fatal("the finished progress file is still there")
	}
	if env.file(t, env.inbox.ID, "progress/ancient.md").exists {
		t.Fatal("the expired progress file is still there")
	}
	if !env.file(t, env.inbox.ID, "progress/manual.md").exists {
		t.Fatal("a hand-written progress file was removed")
	}
	if !env.file(t, env.inbox.ID, "notes/c.md").exists {
		t.Fatal("a notes/ file was removed through the progress list")
	}
	if !env.file(t, env.inbox.ID, "notes/a.md").exists || !env.file(t, env.inbox.ID, "notes/b.md").exists || env.file(t, env.inbox.ID, "notes/allergy.md").exists {
		t.Fatal("a merge that loses durable content was applied")
	}
	if v := env.versions(t, env.inbox.ID, "progress/done.md"); len(v) != 1 || v[0].origin != aimemory.OriginConsolidate {
		t.Fatalf("versions = %+v", v)
	}

	// 第二晚：合并保留 durable 的内容原文，合并成功。
	run2 := uuid.New()
	env.writeAuto(t, env.inbox.ID, "notes/y.md", "又新写的", run2, at("2026-11-28", 12, 0))
	env.addTrace(t, env.staffID, run2, toolTrace("问", "答"))
	reply, _ = json.Marshal(map[string]any{
		"corrections": []any{}, "remove": []string{},
		"merge": []any{merge([]string{"notes/a.md", "notes/b.md"}, map[string]any{"path": "notes/allergy.md", "kind": "practice", "durable": true, "content": "染发前先问过敏\n染发前先问过敏史"})},
	})
	env.mc.nightly = string(reply)
	env.night = at("2026-11-29", 3, 30)
	env.runNight(t)
	if env.file(t, env.inbox.ID, "notes/a.md").exists || env.file(t, env.inbox.ID, "notes/b.md").exists || !env.file(t, env.inbox.ID, "notes/allergy.md").exists {
		t.Fatal("the duplicates were not merged")
	}
	if v := env.versions(t, env.inbox.ID, "notes/a.md"); len(v) != 1 || v[0].origin != aimemory.OriginConsolidate {
		t.Fatalf("versions of a merged-away note = %+v", v)
	}
}

func TestNightlyExpiresOldProgressWithoutCallingTheModel(t *testing.T) {
	env := newNightlyEnv(t)
	env.mustWriteMeta(t, "progress/ancient.md", "太久以前的事", aimemory.MemoryMeta{Kind: aimemory.KindProgress, Source: aimemory.SourceChat}, env.day.AddDate(0, 0, -20))
	env.runNight(t)
	if env.file(t, env.inbox.ID, "progress/ancient.md").exists {
		t.Fatal("the expired progress file is still there")
	}
	if n := env.mc.count("nightly"); n != 0 {
		t.Fatalf("nightly model calls = %d, want 0", n)
	}
}

// 没有新写入的一晚不需要模型：模型没配置也照样清过期的 progress/、推水位线，事件算做完。
func TestNightlyWithoutNewWritesNeedsNoModel(t *testing.T) {
	env := newNightlyEnv(t)
	env.mustWriteMeta(t, "progress/ancient.md", "太久以前的事", aimemory.MemoryMeta{Kind: aimemory.KindProgress, Source: aimemory.SourceChat}, env.day.AddDate(0, 0, -20))
	env.runner.Model, env.runner.Classifier = nil, nil
	env.runNight(t)
	if env.file(t, env.inbox.ID, "progress/ancient.md").exists {
		t.Fatal("the expired progress file is still there")
	}
	events := nightlyEventsOf(t, env.shop, env.inbox.ID)
	if len(events) != 1 || events[0].Status != "done" {
		t.Fatalf("events = %+v, want the idle night done without a model", events)
	}
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(at("2026-11-28", 3, 0)) {
		t.Fatalf("watermark = %v, want 11-28 03:00", until)
	}
}

func TestNightlyDropsCorrectionsOutsideTheVerifiedNotes(t *testing.T) {
	env := newNightlyEnv(t)
	env.mustWriteMeta(t, "notes/untouched.md", "没被核对的笔记", aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceChat, Durable: true}, env.day.AddDate(0, 0, -2))
	env.seedPriceNote(t, env.day)
	env.mc.nightly = nightlyCorrections(
		map[string]any{"path": "notes/untouched.md", "action": "delete"},
		map[string]any{"path": "notes/price.md", "action": "correct", "content": "价格 13812345678"},
	)
	env.runNight(t)
	if !env.file(t, env.inbox.ID, "notes/untouched.md").exists {
		t.Fatal("a note that was not under verification was deleted")
	}
	if got := env.file(t, env.inbox.ID, "notes/price.md"); got.content != "洗剪吹 100 元" {
		t.Fatalf("note = %+v, want a correction with a phone number dropped", got)
	}
}

func TestNightlyGivesUpWhenAHumanChangedTheNoteMeanwhile(t *testing.T) {
	env := newNightlyEnv(t)
	env.seedPriceNote(t, env.day)
	env.mc.nightly = nightlyCorrections(map[string]any{"path": "notes/price.md", "action": "correct", "content": "洗剪吹 80 元"})
	mc := env.mc
	// 模型调用期间有人改了这条笔记。
	hook := func() {
		if _, err := env.shop.Pool.Exec(context.Background(), `UPDATE ai_memory_files SET content = '人改过的', source = 'manual' WHERE inbox_id = $1 AND path = 'notes/price.md'`, env.inbox.ID); err != nil {
			panic(err)
		}
	}
	env.runner.Classifier = func() ai.Model { return hookNightlyClassifier(mc, hook) }
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "notes/price.md"); got.content != "人改过的" {
		t.Fatalf("note = %+v, want the human's version kept", got)
	}
	if until := env.watermark(t, env.inbox.ID); until != nil {
		t.Fatalf("watermark = %v, want it kept so the next night looks again", until)
	}
}

func TestAutoWritesRecordTheRoundAndManualWritesDoNot(t *testing.T) {
	env := newNightlyEnv(t)
	run := uuid.New()
	env.writeAuto(t, env.inbox.ID, "notes/a.md", "自动", run, env.day)
	if got := env.file(t, env.inbox.ID, "notes/a.md"); got.written == nil || *got.written != run {
		t.Fatalf("auto note = %+v, want the round recorded", got)
	}
	err := db.InTenant(t.Context(), env.shop.Pool, env.shop.Res.TenantID, func(q *dbgen.Queries) error {
		meta := aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceManual, Durable: true}
		return aimemory.WriteMemory(t.Context(), q, env.day, env.inbox.ID, "notes/a.md", "人改的", meta, aimemory.MemoryChange{Origin: aimemory.OriginManual, ActorID: &env.staffID})
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := env.file(t, env.inbox.ID, "notes/a.md"); got.written != nil {
		t.Fatalf("hand-written note = %+v, want no round recorded", got)
	}
}

func TestNightlyKeepsTheTailOfALongEvidence(t *testing.T) {
	env := newNightlyEnv(t)
	run := uuid.New()
	env.writeAuto(t, env.inbox.ID, "notes/price.md", "洗剪吹 100 元", run, env.day)
	var trace []ai.Message
	for i := range 40 {
		trace = append(trace, ai.Message{Role: ai.RoleUser, Content: strings.Repeat("闲聊", 100) + string(rune('a'+i%26))})
	}
	trace = append(trace, ai.Message{Role: ai.RoleTool, ToolCallID: "c1", Content: "本轮最后的工具结果：洗剪吹 80 元"})
	env.addTrace(t, env.staffID, run, trace)
	env.runNight(t)
	sent := env.mc.lastUser("nightly")
	if !strings.Contains(sent, "本轮最后的工具结果：洗剪吹 80 元") {
		t.Fatalf("the last tool result was cut: %q", sent)
	}
	if !strings.Contains(sent, "…（前面的略）") {
		t.Fatalf("the cut is not marked: %q", sent)
	}
}

func mergeReply(merges ...map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"corrections": []any{}, "remove": []string{}, "merge": merges})
	return string(raw)
}

func mergeOf(from []string, path, content string, durable bool) map[string]any {
	return map[string]any{"from": from, "into": map[string]any{"path": path, "kind": "practice", "durable": durable, "content": content}}
}

// seedNightlyNotes 写四条老的 durable 笔记和一条当天新写的，让夜间整理有东西可调模型。
func seedNightlyNotes(t *testing.T, env *nightlyEnv, durable bool) {
	t.Helper()
	meta := aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceChat, Durable: durable}
	for _, path := range []string{"notes/a.md", "notes/b.md", "notes/c.md", "notes/d.md"} {
		env.mustWriteMeta(t, path, "内容 "+path, meta, env.day)
	}
	env.seedPriceNote(t, env.day)
}

func TestNightlyDropsASecondMergeIntoTheSameTarget(t *testing.T) {
	env := newNightlyEnv(t)
	seedNightlyNotes(t, env, true)
	env.mc.nightly = mergeReply(
		mergeOf([]string{"notes/a.md", "notes/b.md"}, "notes/m.md", "内容 notes/a.md\n内容 notes/b.md", true),
		mergeOf([]string{"notes/c.md", "notes/d.md"}, "notes/m.md", "内容 notes/c.md\n内容 notes/d.md", true),
	)
	env.runNight(t)
	if !env.file(t, env.inbox.ID, "notes/m.md").exists || env.file(t, env.inbox.ID, "notes/a.md").exists {
		t.Fatal("the first merge was not applied")
	}
	if !env.file(t, env.inbox.ID, "notes/c.md").exists || !env.file(t, env.inbox.ID, "notes/d.md").exists {
		t.Fatal("the second merge into the same target was applied and its sources were lost")
	}
}

func TestNightlyGivesUpWhenAHumanWroteTheMergeTargetMeanwhile(t *testing.T) {
	env := newNightlyEnv(t)
	seedNightlyNotes(t, env, true)
	env.mc.nightly = mergeReply(mergeOf([]string{"notes/a.md", "notes/b.md"}, "notes/m.md", "内容 notes/a.md\n内容 notes/b.md", true))
	mc := env.mc
	hook := func() {
		if err := writeMemoryMeta(env.shop, env.inbox.ID, "notes/m.md", "人写的", aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceManual}, env.night); err != nil {
			panic(err)
		}
	}
	env.runner.Classifier = func() ai.Model { return hookNightlyClassifier(mc, hook) }
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "notes/m.md"); got.content != "人写的" {
		t.Fatalf("target = %+v, want the human's version kept", got)
	}
	if !env.file(t, env.inbox.ID, "notes/a.md").exists || !env.file(t, env.inbox.ID, "notes/b.md").exists {
		t.Fatal("the sources were deleted although the target changed")
	}
	if until := env.watermark(t, env.inbox.ID); until != nil {
		t.Fatalf("watermark = %v, want it kept", until)
	}
}

func TestNightlyDoesNotMakeNonDurableNotesDurable(t *testing.T) {
	env := newNightlyEnv(t)
	seedNightlyNotes(t, env, false)
	env.mc.nightly = mergeReply(mergeOf([]string{"notes/a.md", "notes/b.md"}, "notes/m.md", "内容 notes/a.md\n内容 notes/b.md", true))
	env.runNight(t)
	if env.file(t, env.inbox.ID, "notes/m.md").exists || !env.file(t, env.inbox.ID, "notes/a.md").exists {
		t.Fatal("a merge promoted non-durable notes to durable")
	}
}

// 夜间整理开 JSON 模式，回复严格解析：前置解释、代码围栏、被截断的回复都当失败，记忆一份不动。
func TestNightlyStrictJSONReplyOnly(t *testing.T) {
	good := `{"corrections":[{"path":"notes/price.md","action":"correct","content":"洗剪吹 80 元"}]}`
	cases := []struct {
		name      string
		reply     string
		truncated bool
		applied   bool
	}{
		{"strict JSON is applied", good, false, true},
		{"explanation first fails", "我改了一条：\n" + good, false, false},
		{"code fence fails", "```json\n" + good + "\n```", false, false},
		{"truncated fails", good, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newNightlyEnv(t)
			env.seedPriceNote(t, env.day)
			env.mc.nightly, env.mc.truncated = c.reply, c.truncated
			runOnce(t, env.shop, env.night, env.runner.Run)
			if got := env.mc.jsonMode["nightly"]; len(got) == 0 || !got[0] {
				t.Fatalf("nightly json mode = %v", got)
			}
			got := env.file(t, env.inbox.ID, "notes/price.md").content
			if c.applied && got != "洗剪吹 80 元" || !c.applied && got != "洗剪吹 100 元" {
				t.Fatalf("note = %q, applied = %v", got, c.applied)
			}
		})
	}
}

// 整理进度的水位线只往后推：旧一点的时间写进来不会把它拉回去，没有水位线时直接写。
func TestNightlyProgressNeverMovesTheWatermarkBack(t *testing.T) {
	env := newNightlyEnv(t)
	save := func(until time.Time) {
		t.Helper()
		err := db.InTenant(t.Context(), env.shop.Pool, env.shop.Res.TenantID, func(q *dbgen.Queries) error {
			return q.SetMemoryNightlyProgress(t.Context(), dbgen.SetMemoryNightlyProgressParams{
				Until: pgtype.Timestamptz{Time: until, Valid: true}, InboxID: env.inbox.ID, StoreID: env.shop.Res.StoreID,
			})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	first, second := at("2026-11-29", 3, 0), at("2026-11-30", 3, 0)
	save(second)
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(second) {
		t.Fatalf("watermark = %v, want %v", until, second)
	}
	save(first)
	if until := env.watermark(t, env.inbox.ID); until == nil || !until.Equal(second) {
		t.Fatalf("watermark = %v after an older save, want it kept at %v", until, second)
	}
}
