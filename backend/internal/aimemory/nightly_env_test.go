package aimemory_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

const (
	testPhone             = "13812345678"
	fakeName1, fakePhone1 = "测试顾客甲", "13800000001"
	fakeName2, fakePhone2 = "测试顾客乙", "13800000002"
)

func at(date string, hour, min int) time.Time {
	d, err := time.ParseInLocation("2006-01-02", date, settings.Location)
	if err != nil {
		panic(err)
	}
	return time.Date(d.Year(), d.Month(), d.Day(), hour, min, 0, 0, settings.Location)
}

func timestampOf(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func memoryAdmin(t *testing.T, shop *optest.Shop, token, op string, args map[string]any, want int) optest.Result {
	t.Helper()
	return shop.Call(t, token, op, args, want)
}

func writeMemoryMeta(shop *optest.Shop, inboxID uuid.UUID, path, content string, meta aimemory.MemoryMeta, now time.Time) error {
	return db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		return aimemory.WriteMemory(context.Background(), q, now, inboxID, path, content, meta, testChange)
	})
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

func addFakeCustomer(t *testing.T, shop *optest.Shop, name, phone, note string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := shop.Pool.Exec(context.Background(),
		`INSERT INTO customers (id,tenant_id,store_id,name,phone,note,created_by) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		id, shop.Res.TenantID, shop.Res.StoreID, name, phone, note, shop.Res.OwnerID); err != nil {
		t.Fatal(err)
	}
	return id
}

func requireNoPersonalData(t *testing.T, sent string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(sent, secret) {
			t.Fatalf("the model request contains %q", secret)
		}
	}
}

func expectTenantSQLError(t *testing.T, shop *optest.Shop, code, sql string, args ...any) {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	_, err := tx.Exec(context.Background(), sql, args...)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("SQL error = %v, want SQLSTATE %s", err, code)
	}
}

func memoryVersions(t *testing.T, shop *optest.Shop, token, scope, path string) []map[string]any {
	t.Helper()
	r := memoryAdmin(t, shop, token, "list_ai_memory_versions", map[string]any{"scope": scope, "path": path}, 200)
	var out []map[string]any
	for _, v := range r.Body["versions"].([]any) {
		out = append(out, v.(map[string]any))
	}
	return out
}

func memoryVersionContent(t *testing.T, shop *optest.Shop, token, scope string, version map[string]any) string {
	t.Helper()
	r := memoryAdmin(t, shop, token, "get_ai_memory_version", map[string]any{"scope": scope, "id": version["id"]}, 200)
	return r.Body["content"].(string)
}

func versionWith(t *testing.T, versions []map[string]any, action string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, v := range versions {
		if v["action"] == action {
			found = append(found, v)
		}
	}
	if len(found) != 1 {
		t.Fatalf("versions with action %s = %d in %v", action, len(found), versions)
	}
	return found[0]
}

// memoryClassifier 按系统提示区分夜间整理的分析（nightly）、整理（organize）与编排（nightly_plan）。
type memoryClassifier struct {
	mu          sync.Mutex
	nightly     string
	nightlyErr  error
	organize    string
	organizeErr error
	plan        string
	planErr     error
	nightlyFor  func(user string) (string, error)
	truncated   bool
	jsonMode    map[string][]bool
	calls       map[string]int
	users       map[string][]string
}

func (c *memoryClassifier) Chat(ctx context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	system, user := messages[0].Content, messages[len(messages)-1].Content
	kind := "other"
	switch system {
	case aimemory.NightlyPrompt:
		kind = "nightly"
	case aimemory.NightlyOrganizePrompt:
		kind = "organize"
	case aimemory.NightlyPlanPrompt:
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
	return ai.Message{Role: ai.RoleAssistant, Content: reply, Truncated: c.truncated}, err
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

func hookNightlyClassifier(mc *memoryClassifier, hook func()) ai.Model {
	return aitest.Func(func(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
		if messages[0].Content == aimemory.NightlyPrompt {
			hook()
		}
		return mc.Chat(ctx, messages, tools)
	})
}

type nightlyEnv struct {
	shop    *optest.Shop
	staffID uuid.UUID
	token   string
	inbox   dbgen.AiInbox
	mc      *memoryClassifier
	modelFn func() ai.Model
	limits  aimemory.NightlyLimits
	day     time.Time
	night   time.Time
	logs    *logBuffer
	logger  *slog.Logger
}

func newNightlyEnv(t *testing.T) *nightlyEnv {
	t.Helper()
	shop := optest.OpenShop(t)
	day := at("2026-11-27", 10, 0)
	shop.SetNow(day.AddDate(0, 0, -1))
	shop.Call(t, shop.Owner, "change_setting", map[string]any{"key": "business_day_end", "value": "03:00", "effective_from": "2026-11-27"}, 200)
	shop.SetNow(day)
	staffID, token := shop.Hire("测试发型师", "002", "stylist01", shop.Role("发型师"))
	_ = storeInbox(t, shop)
	inbox := staffInbox(t, shop, staffID)
	mc := &memoryClassifier{}
	logs := &logBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	return &nightlyEnv{
		shop: shop, staffID: staffID, token: token, inbox: inbox, mc: mc,
		modelFn: func() ai.Model { return mc },
		day:     day, night: at("2026-11-28", 3, 30), logs: logs, logger: logger,
	}
}

func (e *nightlyEnv) setLimits(batch, organize, total int) {
	e.limits = aimemory.NightlyLimits{Batch: batch, Organize: organize, Total: total}
}

func (e *nightlyEnv) mustWriteMeta(t *testing.T, path, content string, meta aimemory.MemoryMeta, ts time.Time) {
	t.Helper()
	if err := writeMemoryMeta(e.shop, e.inbox.ID, path, content, meta, ts); err != nil {
		t.Fatal(err)
	}
}

func (e *nightlyEnv) writeAuto(t *testing.T, inboxID uuid.UUID, path, content string, eventID uuid.UUID, ts time.Time) {
	t.Helper()
	meta := aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceAuto, Durable: true}
	err := db.InTenant(t.Context(), e.shop.Pool, e.shop.Res.TenantID, func(q *dbgen.Queries) error {
		return aimemory.WriteMemory(t.Context(), q, ts, inboxID, path, content, meta, aimemory.MemoryChange{Origin: aimemory.OriginAuto, EventID: &eventID})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (e *nightlyEnv) seedPriceNote(t *testing.T, ts time.Time) {
	t.Helper()
	run := uuid.New()
	e.writeAuto(t, e.inbox.ID, "notes/price.md", "洗剪吹 100 元", run, ts)
	e.addTrace(t, e.staffID, run, toolTrace("洗剪吹多少钱", "洗剪吹 80 元"))
}

func (e *nightlyEnv) addTrace(t *testing.T, staffID, runID uuid.UUID, messages []ai.Message) {
	t.Helper()
	e.addTraceAt(t, staffID, runID, messages, e.day)
}

func (e *nightlyEnv) addTraceAt(t *testing.T, staffID, runID uuid.UUID, messages []ai.Message, ts time.Time) {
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
		res.TenantID, res.StoreID, conversation, runID.String(), raw, ts); err != nil {
		t.Fatal(err)
	}
}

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

func (e *nightlyEnv) extendRunSession(t *testing.T, inboxID, session uuid.UUID, messages []ai.Message, ts time.Time) {
	t.Helper()
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	pool, res := e.shop.Pool, e.shop.Res
	if _, err := pool.Exec(t.Context(), `UPDATE ai_sessions SET messages = $1, updated_at = $2 WHERE id = $3`, raw, ts, session); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO ai_run_ends (tenant_id, store_id, inbox_id, session_id, end_reason, ended_at) VALUES ($1,$2,$3,$4,'natural',$5)`,
		res.TenantID, res.StoreID, inboxID, session, ts); err != nil {
		t.Fatal(err)
	}
}

// runNight 对门店的全部收件箱（门店收件箱与所有员工收件箱）直接运行 aimemory.RunNightly，
// 零依赖 storeai.Runner，并记下真实的 periodic_due(memory_nightly) 事件行以便测试核对。
func (e *nightlyEnv) runNight(t *testing.T) {
	t.Helper()
	rows, err := e.shop.Pool.Query(t.Context(), `SELECT id, tenant_id, store_id, staff_id FROM ai_inboxes WHERE store_id = $1 ORDER BY staff_id NULLS FIRST, id`, e.shop.Res.StoreID)
	if err != nil {
		t.Fatal(err)
	}
	var inboxes []dbgen.AiInbox
	for rows.Next() {
		var ib dbgen.AiInbox
		if err := rows.Scan(&ib.ID, &ib.TenantID, &ib.StoreID, &ib.StaffID); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		inboxes = append(inboxes, ib)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	tx := func(ctx context.Context, fn func(*dbgen.Queries) error) error {
		return db.InTenant(ctx, e.shop.Pool, e.shop.Res.TenantID, fn)
	}
	for _, inbox := range inboxes {
		eventID := uuid.New()
		payload := json.RawMessage(`{"periodic_key":"memory_nightly"}`)
		if _, err := e.shop.Pool.Exec(t.Context(),
			`INSERT INTO ai_inbox_events (tenant_id, store_id, id, inbox_id, kind, source_key, payload, status, not_before, created_at) VALUES ($1,$2,$3,$4,'periodic_due',$5,$6,'pending',$7,$7)`,
			e.shop.Res.TenantID, e.shop.Res.StoreID, eventID, inbox.ID, "nightly:"+eventID.String(), payload, e.night); err != nil {
			t.Fatal(err)
		}
		ev := dbgen.AiInboxEvent{
			ID: eventID, TenantID: e.shop.Res.TenantID, StoreID: e.shop.Res.StoreID, InboxID: inbox.ID,
			Kind: "periodic_due", Payload: payload, Attempts: 1,
		}
		var model ai.Model
		if e.modelFn != nil {
			model = e.modelFn()
		}
		res, err := aimemory.RunNightly(t.Context(), aimemory.NightlyInput{
			TenantID: e.shop.Res.TenantID, StoreID: e.shop.Res.StoreID, Inbox: inbox,
			Events: []dbgen.AiInboxEvent{ev}, Now: e.night, Tx: tx, Model: model,
			MaxAttempts: 3, Limits: e.limits, Logger: e.logger,
		})
		if err != nil {
			if _, uerr := e.shop.Pool.Exec(t.Context(), `UPDATE ai_inbox_events SET status = 'failed' WHERE id = $1`, eventID); uerr != nil {
				t.Fatal(uerr)
			}
			continue
		}
		sessionID := uuid.New()
		if _, err := e.shop.Pool.Exec(t.Context(),
			`INSERT INTO ai_sessions (tenant_id, store_id, id, inbox_id, status, messages, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$7)`,
			e.shop.Res.TenantID, e.shop.Res.StoreID, sessionID, inbox.ID, res.Status, res.Messages, e.night); err != nil {
			t.Fatal(err)
		}
		if _, err := e.shop.Pool.Exec(t.Context(),
			`UPDATE ai_inbox_events SET status = 'done', session_id = $2, done_at = $3 WHERE id = $1`,
			eventID, sessionID, e.night); err != nil {
			t.Fatal(err)
		}
	}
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

func nightlyEventsOf(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []dbgen.AiInboxEvent {
	t.Helper()
	return inTenant(t, shop, func(q *dbgen.Queries) ([]dbgen.AiInboxEvent, error) {
		rows, err := q.ListInboxEvents(t.Context(), inboxID)
		if err != nil {
			return nil, err
		}
		var out []dbgen.AiInboxEvent
		for _, ev := range rows {
			if ev.Kind == "periodic_due" && strings.Contains(string(ev.Payload), aimemory.MemoryNightly) {
				out = append(out, ev)
			}
		}
		return out, nil
	})
}

func toolTrace(question, result string) []ai.Message {
	return []ai.Message{
		{Role: ai.RoleSystem, Content: "系统提示不该出现在核对用的输入里"},
		{Role: ai.RoleUser, Content: question},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "lookup_price", Arguments: `{"item":"洗剪吹"}`}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: result},
		{Role: ai.RoleAssistant, Content: "好的"},
	}
}

func okRunMessages() []ai.Message {
	return []ai.Message{
		{Role: ai.RoleUser, Content: `[{"kind":"periodic_due","payload":{"periodic_key":"daily_digest"}}]`},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "send_digest", Arguments: `{}`}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: `{"ok":true}`},
		{Role: ai.RoleAssistant, Content: "已发送"},
	}
}

func nightlyCorrections(items ...map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"corrections": items, "remove": []string{}, "merge": []any{}})
	return string(raw)
}

func nightlyTopics(items ...map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"corrections": []any{}, "remove": []string{}, "merge": []any{}, "topics": items})
	return string(raw)
}

func topicUpdate(path, title string, entries ...map[string]any) map[string]any {
	return map[string]any{"path": path, "title": title, "entries": entries}
}

func topicEntry(note, text string) map[string]any { return map[string]any{"note": note, "text": text} }

func correctionTrace(words, answer string) []ai.Message {
	return []ai.Message{
		{Role: ai.RoleSystem, Content: "系统提示"},
		{Role: ai.RoleUser, Content: words},
		{Role: ai.RoleAssistant, Content: answer},
	}
}

func failedToolTrace(words string) []ai.Message {
	return []ai.Message{
		{Role: ai.RoleUser, Content: words},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "lookup_price", Arguments: `{"item":"洗剪吹"}`}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: "查询失败：参数不对", Failed: true},
		{Role: ai.RoleAssistant, Content: "抱歉，没查到"},
	}
}

func mergeReply(merges ...map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"corrections": []any{}, "remove": []string{}, "merge": merges})
	return string(raw)
}

func mergeOf(from []string, path, content string, durable bool) map[string]any {
	return map[string]any{"from": from, "into": map[string]any{"path": path, "kind": "practice", "durable": durable, "content": content}}
}

func seedNightlyNotes(t *testing.T, env *nightlyEnv, durable bool) {
	t.Helper()
	meta := aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceChat, Durable: durable}
	for _, path := range []string{"notes/a.md", "notes/b.md", "notes/c.md", "notes/d.md"} {
		env.mustWriteMeta(t, path, "内容 "+path, meta, env.day)
	}
	env.seedPriceNote(t, env.day)
}

func (e *nightlyEnv) seedTopics(t *testing.T, n int) {
	t.Helper()
	meta := aimemory.MemoryMeta{Source: aimemory.SourceAuto, Durable: true}
	for i := range n {
		e.mustWriteMeta(t, fmt.Sprintf("topics/t%d.md", i+1), fmt.Sprintf("# 主题%d\n- 2026-11-20 第%d条做法。\n", i+1, i+1), meta, e.day.AddDate(0, 0, -7))
	}
}
