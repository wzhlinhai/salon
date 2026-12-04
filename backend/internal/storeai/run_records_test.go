package storeai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// runRow 是测试里直接写进 ai_sessions 的一次运行。
type runRow struct {
	inboxID    uuid.UUID
	subject    string
	status     string
	waitingFor *string
	messages   []ai.Message
	updatedAt  time.Time
}

// insertRun 用 SQL 写一次运行，返回会话编号；subject 非空时按它的 kind 配一个随机对象。
func insertRun(t *testing.T, shop *optest.Shop, row runRow) uuid.UUID {
	t.Helper()
	if row.status == "" {
		row.status = "closed"
	}
	messages, err := json.Marshal(append([]ai.Message{}, row.messages...))
	if err != nil {
		t.Fatal(err)
	}
	var kind, subjectID any
	if row.subject != "" {
		kind, subjectID = row.subject, uuid.New()
	}
	id := uuid.New()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_sessions (tenant_id, store_id, id, inbox_id, subject_kind, subject_id, status, waiting_for, messages, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10)`,
		shop.Res.TenantID, shop.Res.StoreID, id, row.inboxID, kind, subjectID, row.status, row.waitingFor, messages, row.updatedAt)
	dbtest.Commit(t, tx)
	return id
}

// insertRunEvent 用 SQL 写一条属于这次运行的事件。
func insertRunEvent(t *testing.T, shop *optest.Shop, inboxID, sessionID uuid.UUID, kind, status string, lastError *string, payload string, createdAt time.Time) {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_inbox_events (tenant_id, store_id, inbox_id, kind, source_key, payload, status, attempts, not_before, last_error, session_id, created_at, done_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 2, $8, $9, $10, $8, $8)`,
		shop.Res.TenantID, shop.Res.StoreID, inboxID, kind, uuid.NewString(), payload, status, createdAt, lastError, sessionID)
	dbtest.Commit(t, tx)
}

func insertToolResult(t *testing.T, shop *optest.Shop, sessionID uuid.UUID, toolCallID, content string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_tool_results (tenant_id, store_id, id, session_id, tool_call_id, content, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, now())`, shop.Res.TenantID, shop.Res.StoreID, id, sessionID, toolCallID, content)
	dbtest.Commit(t, tx)
	return id
}

func insertSubRun(t *testing.T, shop *optest.Shop, sessionID uuid.UUID, parentCall, task, status, conclusion string) {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_subruns (tenant_id, store_id, session_id, parent_tool_call_id, task, messages, status, conclusion, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, '[{"role":"user","content":"子运行的消息不外给"}]', $6, $7, now(), now())`,
		shop.Res.TenantID, shop.Res.StoreID, sessionID, parentCall, task, status, conclusion)
	dbtest.Commit(t, tx)
}

func ptr[T any](v T) *T { return &v }

func runIDs(body map[string]any) []string {
	ids := []string{}
	for _, item := range body["runs"].([]any) {
		ids = append(ids, item.(map[string]any)["id"].(string))
	}
	return ids
}

func planCall(id string, steps ...[2]string) ai.Message {
	items := make([]map[string]string, len(steps))
	for i, step := range steps {
		items[i] = map[string]string{"step": step[0], "status": step[1]}
	}
	args, _ := json.Marshal(map[string]any{"items": items})
	return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: id, Name: "plan_update", Arguments: string(args)}}}
}

func planResult(id string, steps ...[2]string) ai.Message {
	items := make([]map[string]string, len(steps))
	for i, step := range steps {
		items[i] = map[string]string{"step": step[0], "status": step[1]}
	}
	result, _ := json.Marshal(map[string]any{"items": items})
	return ai.Message{Role: ai.RoleTool, ToolCallID: id, Content: string(result)}
}

func TestRunRecordsScope(t *testing.T) {
	shop, now, stylistID, stylist := chatShop(t, nil)
	storeRun := insertRun(t, shop, runRow{inboxID: storeInbox(t, shop).ID, updatedAt: now})
	stylistRun := insertRun(t, shop, runRow{inboxID: staffInbox(t, shop, stylistID).ID, updatedAt: now})
	ownerRun := insertRun(t, shop, runRow{inboxID: staffInbox(t, shop, shop.Res.OwnerID).ID, updatedAt: now})

	for op, args := range map[string]map[string]any{
		"list_ai_runs":           {"scope": "store"},
		"ai_run_end_summary":     {"scope": "store"},
		"get_ai_run":             {"scope": "store", "id": storeRun},
		"get_ai_run_tool_result": {"scope": "store", "run_id": storeRun, "tool_call_id": "c1"},
	} {
		if r := shop.Call(t, stylist, op, args, 0); r.Status != 403 || !strings.Contains(r.Detail(), ops.ErrForbidden.Error()) {
			t.Fatalf("%s with scope store as a stylist: %d %s", op, r.Status, r.Detail())
		}
	}
	if got := runIDs(shop.Call(t, shop.Owner, "list_ai_runs", map[string]any{"scope": "store"}, 200).Body); !slices.Equal(got, []string{storeRun.String()}) {
		t.Fatalf("owner store runs = %v, want only %s", got, storeRun)
	}
	if got := runIDs(shop.Call(t, stylist, "list_ai_runs", map[string]any{"scope": "me"}, 200).Body); !slices.Equal(got, []string{stylistRun.String()}) {
		t.Fatalf("stylist own runs = %v, want only %s", got, stylistRun)
	}
	if got := runIDs(shop.Call(t, shop.Owner, "list_ai_runs", map[string]any{"scope": "me"}, 200).Body); !slices.Equal(got, []string{ownerRun.String()}) {
		t.Fatalf("owner own runs = %v, want only %s", got, ownerRun)
	}
	// 别人的、门店的、不存在的运行编号，一律是「没有」，不透露它存不存在。
	for _, id := range []uuid.UUID{ownerRun, storeRun, uuid.New()} {
		for op, args := range map[string]map[string]any{
			"get_ai_run":             {"scope": "me", "id": id},
			"get_ai_run_tool_result": {"scope": "me", "run_id": id, "tool_call_id": "c1"},
		} {
			if r := shop.Call(t, stylist, op, args, 0); r.Status != 404 || !strings.Contains(r.Detail(), ops.ErrNotFound.Error()) {
				t.Fatalf("%s of %s as a stylist: %d %s", op, id, r.Status, r.Detail())
			}
		}
	}
	if r := shop.Call(t, stylist, "get_ai_run", map[string]any{"scope": "me", "id": stylistRun}, 200); r.Body["run"].(map[string]any)["id"] != stylistRun.String() {
		t.Fatalf("own run = %v", r.Body)
	}
}

func TestRunRecordsDoNotCreateAnInbox(t *testing.T) {
	shop, _, _, stylist := chatShop(t, nil)
	listed := shop.Call(t, stylist, "list_ai_runs", map[string]any{"scope": "me"}, 200)
	if len(listed.Body["runs"].([]any)) != 0 || listed.Body["has_more"] != false {
		t.Fatalf("list without an inbox = %v", listed.Body)
	}
	if r := shop.Call(t, stylist, "get_ai_run", map[string]any{"scope": "me", "id": uuid.New()}, 0); r.Status != 404 {
		t.Fatalf("get without an inbox: %d", r.Status)
	}
	if got := countRows(t, shop, "SELECT count(*) FROM ai_inboxes"); got != 0 {
		t.Fatalf("reading runs created %d inboxes", got)
	}
}

func TestRunRecordsLeaveOutConversationSessions(t *testing.T) {
	shop, now, stylistID, stylist := chatShop(t, nil)
	inbox := staffInbox(t, shop, stylistID)
	run := insertRun(t, shop, runRow{inboxID: inbox.ID, subject: "coupon_redemption", updatedAt: now})
	conversation := insertRun(t, shop, runRow{inboxID: inbox.ID, subject: storeai.SubjectAIConversation, updatedAt: now.Add(time.Minute)})
	if got := runIDs(shop.Call(t, stylist, "list_ai_runs", map[string]any{"scope": "me"}, 200).Body); !slices.Equal(got, []string{run.String()}) {
		t.Fatalf("runs = %v, want only %s", got, run)
	}
	for op, args := range map[string]map[string]any{
		"get_ai_run":             {"scope": "me", "id": conversation},
		"get_ai_run_tool_result": {"scope": "me", "run_id": conversation, "tool_call_id": "c1"},
	} {
		if r := shop.Call(t, stylist, op, args, 0); r.Status != 404 || !strings.Contains(r.Detail(), ops.ErrNotFound.Error()) {
			t.Fatalf("%s of a conversation session: %d %s", op, r.Status, r.Detail())
		}
	}
}

func TestRunListSummarisesEventsFailurePlanAndStatus(t *testing.T) {
	shop, now, _, _ := chatShop(t, nil)
	inbox := storeInbox(t, shop)
	plan := [][2]string{{"查名单", "done"}, {"发提醒", "in_progress"}, {"回写进度", "pending"}}
	run := insertRun(t, shop, runRow{
		inboxID: inbox.ID, subject: "coupon_redemption", status: "waiting", waitingFor: ptr("等店长回复"), updatedAt: now,
		messages: []ai.Message{{Role: ai.RoleUser, Content: "不进列表的正文"}, planCall("p1", plan...), planResult("p1", plan...)},
	})
	insertRunEvent(t, shop, inbox.ID, run, "request", "failed", ptr("旧的失败"), `{}`, now.Add(-3*time.Hour))
	insertRunEvent(t, shop, inbox.ID, run, "request", "done", nil, `{}`, now.Add(-2*time.Hour))
	insertRunEvent(t, shop, inbox.ID, run, "timer_due", "failed", ptr("新的失败"), `{}`, now.Add(-time.Hour))
	insertRunEvent(t, shop, inbox.ID, run, "coupon_redeemed", "done", nil, `{}`, now.Add(-30*time.Minute))
	quiet := insertRun(t, shop, runRow{inboxID: inbox.ID, updatedAt: now.Add(-time.Hour)})

	listed := shop.Call(t, shop.Owner, "list_ai_runs", map[string]any{"scope": "store"}, 200)
	runs := listed.Body["runs"].([]any)
	if got := runIDs(listed.Body); !slices.Equal(got, []string{run.String(), quiet.String()}) {
		t.Fatalf("runs = %v", got)
	}
	first := runs[0].(map[string]any)
	events := first["events"].(map[string]any)
	if first["status"] != "waiting" || first["waiting_for"] != "等店长回复" || first["last_error"] != "新的失败" ||
		events["count"] != float64(4) || fmt.Sprint(events["kinds"]) != "[request timer_due coupon_redeemed]" ||
		first["plan"].(map[string]any)["total"] != float64(3) || first["plan"].(map[string]any)["done"] != float64(1) {
		t.Fatalf("first run = %v", first)
	}
	if first_at, err := time.Parse(time.RFC3339Nano, events["first_at"].(string)); err != nil || !first_at.Equal(now.Add(-3*time.Hour)) {
		t.Fatalf("first_at = %v (%v)", events["first_at"], err)
	}
	if subject := first["subject"].(map[string]any); subject["kind"] != "coupon_redemption" || subject["id"] == "" {
		t.Fatalf("subject = %v", first["subject"])
	}
	if _, has := first["messages"]; has {
		t.Fatalf("the list carries message text: %v", first)
	}
	empty := runs[1].(map[string]any)
	if empty["subject"] != nil || empty["waiting_for"] != nil || empty["last_error"] != nil || empty["status"] != "closed" ||
		empty["events"].(map[string]any)["count"] != float64(0) || empty["events"].(map[string]any)["first_at"] != nil ||
		len(empty["events"].(map[string]any)["kinds"].([]any)) != 0 || empty["plan"].(map[string]any)["total"] != float64(0) {
		t.Fatalf("quiet run = %v", empty)
	}
}

func TestRunListPagesByUpdatedAtThenID(t *testing.T) {
	shop, now, _, _ := chatShop(t, nil)
	inbox := storeInbox(t, shop)
	// 两条更新时间相同：翻页要靠 id 接上，不重不漏。
	var ids []uuid.UUID
	for _, updated := range []time.Time{now, now.Add(-time.Hour), now.Add(-time.Hour), now.Add(-2 * time.Hour), now.Add(-3 * time.Hour)} {
		ids = append(ids, insertRun(t, shop, runRow{inboxID: inbox.ID, updatedAt: updated}))
	}
	want := []string{ids[0].String(), max(ids[1].String(), ids[2].String()), min(ids[1].String(), ids[2].String()), ids[3].String(), ids[4].String()}
	var got []string
	args := map[string]any{"scope": "store", "limit": 2}
	for page := 0; page < 3; page++ {
		body := shop.Call(t, shop.Owner, "list_ai_runs", args, 200).Body
		runs := body["runs"].([]any)
		got = append(got, runIDs(body)...)
		if more := page < 2; body["has_more"] != more {
			t.Fatalf("page %d has_more = %v", page, body["has_more"])
		}
		last := runs[len(runs)-1].(map[string]any)
		args = map[string]any{"scope": "store", "limit": 2, "before_updated_at": last["updated_at"], "before_id": last["id"]}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pages = %v, want %v", got, want)
	}
	r := shop.Call(t, shop.Owner, "list_ai_runs", map[string]any{"scope": "store", "before_id": ids[0]}, 0)
	if r.Status != 409 || !strings.Contains(r.Detail(), "翻页要同时给 before_updated_at 和 before_id") {
		t.Fatalf("half a cursor: %d %s", r.Status, r.Detail())
	}
}

type runQueryCounter struct{ all atomic.Int64 }

func (c *runQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.all.Add(1)
	return ctx
}
func (*runQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestRunListQueryCountDoesNotGrowWithRuns(t *testing.T) {
	shop, now, _, _ := chatShop(t, nil)
	inbox := storeInbox(t, shop)
	counter := &runQueryCounter{}
	config := shop.Pool.Config().Copy()
	config.ConnConfig.Tracer = counter
	pool, err := db.NewPoolWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	app := optest.New(t, pool)
	caller := shop.MustCaller(shop.Owner)
	counts := []int64{}
	total := 0
	for _, add := range []int{1, 7} {
		for range add {
			run := insertRun(t, shop, runRow{inboxID: inbox.ID, updatedAt: now})
			insertRunEvent(t, shop, inbox.ID, run, "request", "done", nil, `{}`, now)
		}
		total += add
		counter.all.Store(0)
		result := app.HTTP(t, &caller, "list_ai_runs", map[string]any{"scope": "store"})
		if result.Status != 200 || len(result.Body["runs"].([]any)) != total {
			t.Fatalf("%d runs: %d %v", total, result.Status, result.Body)
		}
		counts = append(counts, counter.all.Load())
	}
	if counts[0] != counts[1] {
		t.Fatalf("SQL query count grew with runs: %v", counts)
	}
}

func TestRunDetailShowsEventsPlanStepsSubRunsAndVerification(t *testing.T) {
	shop, now, _, _ := chatShop(t, nil)
	inbox := storeInbox(t, shop)
	plan := [][2]string{{"查名单", "done"}, {"发提醒", "pending"}}
	archiveID := uuid.New()
	history := []ai.Message{
		{Role: ai.RoleSystem, Content: "不给的系统消息"},
		{Role: ai.RoleUser, Content: "要办的事"},
		planCall("p1", plan...),
		planResult("p1", plan...),
		{Role: ai.RoleAssistant, Content: "先查一下", ToolCalls: []ai.ToolCall{{ID: "c1", Name: "list_customers", Arguments: `{"q":"a"}`}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: "预览……（结果过长）", ArchiveID: &archiveID},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c2", Name: "finish", Arguments: `{"status":"closed"}`}}},
		{Role: ai.RoleTool, ToolCallID: "c2", Content: "ok"},
		{Role: ai.RoleCompaction, Summary: "不给的压缩记录", FirstKept: 1},
		{Role: ai.RoleUser, Content: "【提醒】计划清单已 3 轮没更新"},
		{Role: ai.RoleUser, Content: "收尾核对没通过：缺发提醒。办完后再 finish(closed)；办不了就 finish(waiting) 并写清在等什么。"},
		{Role: ai.RoleUser, Content: "收尾核对没通过：回写进度没做。办完后再 finish(closed)；办不了就 finish(waiting) 并写清在等什么。"},
	}
	run := insertRun(t, shop, runRow{inboxID: inbox.ID, subject: "coupon_redemption", messages: history, updatedAt: now})
	other := insertRun(t, shop, runRow{inboxID: inbox.ID, updatedAt: now})
	insertRunEvent(t, shop, inbox.ID, run, "request", "done", nil, `{"请求":"回访","n":3}`, now.Add(-2*time.Hour))
	insertRunEvent(t, shop, inbox.ID, run, "timer_due", "failed", ptr("收尾核对没通过"), `{}`, now.Add(-time.Hour))
	insertRunEvent(t, shop, inbox.ID, other, "request", "done", nil, `{"别的":"事件"}`, now.Add(-time.Hour))
	full := strings.Repeat("完整结果", 3000)
	insertToolResult(t, shop, run, "c1", full)
	insertToolResult(t, shop, other, "c9", "别的运行的存档")
	insertSubRun(t, shop, run, "c1", "查一查老顾客", "done", "老顾客共 3 位")
	insertSubRun(t, shop, other, "c9", "别的子运行", "done", "不该出现")

	body := shop.Call(t, shop.Owner, "get_ai_run", map[string]any{"scope": "store", "id": run}, 200).Body
	header := body["run"].(map[string]any)
	if header["id"] != run.String() || header["last_error"] != "收尾核对没通过" || header["plan"].(map[string]any)["done"] != float64(1) {
		t.Fatalf("run header = %v", header)
	}
	events := body["events"].([]any)
	if len(events) != 2 || events[0].(map[string]any)["kind"] != "request" || events[0].(map[string]any)["attempts"] != float64(2) ||
		fmt.Sprint(events[0].(map[string]any)["payload"]) != "map[n:3 请求:回访]" || events[1].(map[string]any)["last_error"] != "收尾核对没通过" ||
		events[1].(map[string]any)["status"] != "failed" || events[0].(map[string]any)["done_at"] == nil {
		t.Fatalf("events = %v", events)
	}
	if got := fmt.Sprint(body["plan"]); got != "[map[status:done step:查名单] map[status:pending step:发提醒]]" {
		t.Fatalf("plan = %s", got)
	}
	var got []string
	for _, item := range body["steps"].([]any) {
		step := item.(map[string]any)
		entry := step["role"].(string) + ":" + step["text"].(string)
		for _, call := range step["tool_calls"].([]any) {
			entry += fmt.Sprintf("[%s %s %s]", call.(map[string]any)["id"], call.(map[string]any)["name"], call.(map[string]any)["arguments"])
		}
		if step["tool_call_id"] != "" {
			entry += fmt.Sprintf("<%s archived=%v>", step["tool_call_id"], step["archived"])
		}
		got = append(got, entry)
	}
	want := []string{
		"user:要办的事",
		`assistant:[p1 plan_update {"items":[{"status":"done","step":"查名单"},{"status":"pending","step":"发提醒"}]}]`,
		`tool:{"items":[{"status":"done","step":"查名单"},{"status":"pending","step":"发提醒"}]}<p1 archived=false>`,
		`assistant:先查一下[c1 list_customers {"q":"a"}]`,
		"tool:预览……（结果过长）<c1 archived=true>",
		`assistant:[c2 finish {"status":"closed"}]`,
		"tool:ok<c2 archived=false>",
		"notice:【提醒】计划清单已 3 轮没更新",
		"notice:收尾核对没通过：缺发提醒。办完后再 finish(closed)；办不了就 finish(waiting) 并写清在等什么。",
		"notice:收尾核对没通过：回写进度没做。办完后再 finish(closed)；办不了就 finish(waiting) 并写清在等什么。",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("steps:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	subRuns := body["subruns"].([]any)
	if len(subRuns) != 1 || subRuns[0].(map[string]any)["task"] != "查一查老顾客" || subRuns[0].(map[string]any)["conclusion"] != "老顾客共 3 位" ||
		subRuns[0].(map[string]any)["parent_tool_call_id"] != "c1" || subRuns[0].(map[string]any)["status"] != "done" {
		t.Fatalf("subruns = %v", subRuns)
	}
	if _, has := subRuns[0].(map[string]any)["messages"]; has {
		t.Fatalf("a sub-run carries its messages: %v", subRuns[0])
	}
	if verify := body["verify"].(map[string]any); verify["rejects"] != float64(2) || verify["last_reason"] != "回写进度没做" {
		t.Fatalf("verify = %v", verify)
	}

	result := shop.Call(t, shop.Owner, "get_ai_run_tool_result", map[string]any{"scope": "store", "run_id": run, "tool_call_id": "c1"}, 200)
	if result.Body["content"] != full || result.Body["tool_call_id"] != "c1" {
		t.Fatalf("archived result has %d bytes: %v", len(fmt.Sprint(result.Body["content"])), result.Body["tool_call_id"])
	}
	for _, callID := range []string{"c2", "c9"} {
		if r := shop.Call(t, shop.Owner, "get_ai_run_tool_result", map[string]any{"scope": "store", "run_id": run, "tool_call_id": callID}, 0); r.Status != 404 || !strings.Contains(r.Detail(), ops.ErrNotFound.Error()) {
			t.Fatalf("tool result %s: %d %s", callID, r.Status, r.Detail())
		}
	}
	quiet := shop.Call(t, shop.Owner, "get_ai_run", map[string]any{"scope": "store", "id": other}, 200).Body
	if quiet["verify"].(map[string]any)["rejects"] != float64(0) || quiet["verify"].(map[string]any)["last_reason"] != "" ||
		len(quiet["plan"].([]any)) != 0 || len(quiet["steps"].([]any)) != 0 || len(quiet["subruns"].([]any)) != 1 {
		t.Fatalf("other run = %v", quiet)
	}
}

func TestRunRecordsMaskPhonesWithoutTheFullPhonePermission(t *testing.T) {
	shop, now, stylistID, stylist := chatShop(t, nil)
	_, frontDesk := shop.Hire("小王", "003", "wang01", shop.Role("前台"))
	frontDeskID := shop.MustCaller(frontDesk).StaffID
	const phone = "13812345678"
	const masked = "138****5678"
	build := func(inboxID uuid.UUID) uuid.UUID {
		plan := [][2]string{{"给 " + phone + " 回访", "pending"}}
		run := insertRun(t, shop, runRow{inboxID: inboxID, updatedAt: now, status: "waiting", waitingFor: ptr("等 " + phone + " 回电"), messages: []ai.Message{
			{Role: ai.RoleUser, Content: "顾客电话 " + phone},
			planCall("p1", plan...),
			planResult("p1", plan...),
			{Role: ai.RoleAssistant, Content: "打给 " + phone, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "remind", Arguments: `{"phone":"` + phone + `"}`}}},
			{Role: ai.RoleTool, ToolCallID: "c1", Content: "号码 " + phone, ArchiveID: ptr(uuid.New()), Failed: true},
			{Role: ai.RoleUser, Content: "收尾核对没通过：没打给 " + phone + "。办完后再 finish(closed)；办不了就 finish(waiting) 并写清在等什么。"},
		}})
		insertRunEvent(t, shop, inboxID, run, "request", "failed", ptr("打不通 "+phone), `{"phone":"`+phone+`","note":"`+phone+`"}`, now)
		insertRunEvent(t, shop, inboxID, run, "request", "done", nil, `{"n":`+phone+`}`, now.Add(time.Minute))
		insertToolResult(t, shop, run, "c1", "完整结果 "+phone)
		insertSubRun(t, shop, run, "c1", "查 "+phone, "done", "结论 "+phone)
		return run
	}
	runs := map[string]uuid.UUID{stylist: build(staffInbox(t, shop, stylistID).ID), frontDesk: build(staffInbox(t, shop, frontDeskID).ID)}
	storeRun := build(storeInbox(t, shop).ID)

	for _, who := range []struct {
		name, token, scope string
		run                uuid.UUID
		wantMasked         bool
	}{
		{"stylist without the permission", stylist, "me", runs[stylist], true},
		{"front desk with the permission", frontDesk, "me", runs[frontDesk], false},
		{"owner", shop.Owner, "store", storeRun, false},
	} {
		listed := shop.Call(t, who.token, "list_ai_runs", map[string]any{"scope": who.scope}, 200).Body
		detail := shop.Call(t, who.token, "get_ai_run", map[string]any{"scope": who.scope, "id": who.run}, 200).Body
		archived := shop.Call(t, who.token, "get_ai_run_tool_result", map[string]any{"scope": who.scope, "run_id": who.run, "tool_call_id": "c1"}, 200).Body
		for what, text := range map[string]string{"list": fmt.Sprint(listed), "detail": fmt.Sprint(detail), "tool result": fmt.Sprint(archived)} {
			if has := strings.Contains(text, phone); has == who.wantMasked {
				t.Fatalf("%s: %s contains the full number = %v: %s", who.name, what, has, text)
			}
			if has := strings.Contains(text, masked); has != who.wantMasked {
				t.Fatalf("%s: %s contains the masked number = %v: %s", who.name, what, has, text)
			}
		}
		if who.wantMasked {
			// 载荷是对象；手机号写成裸数字的那条，遮完不是合法 JSON，退回成字符串，仍不露号码。
			payloads := []any{}
			for _, event := range detail["events"].([]any) {
				payloads = append(payloads, event.(map[string]any)["payload"])
			}
			if fmt.Sprint(payloads) != "[map[note:138****5678 phone:138****5678] {\"n\": 138****5678}]" {
				t.Fatalf("masked payloads = %v", payloads)
			}
			if calls := fmt.Sprint(detail["tool_calls"]); calls != "[map[error: failed:false name:plan_update tool_call_id:p1] map[error:号码 138****5678 failed:true name:remind tool_call_id:c1]]" {
				t.Fatalf("masked tool calls = %s", calls)
			}
		}
	}
}

func TestFailedEventsAreLinkedToTheirRunSoTheListShowsWhy(t *testing.T) {
	shop, now, _, _ := chatShop(t, nil)
	inbox := storeInbox(t, shop)
	retried := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: uuid.New()}
	limited := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: uuid.New()}
	emitEvent(t, shop, inbox, now, storeai.EventRequest, source("retry"), retried, "{}")
	emitEvent(t, shop, inbox, now, storeai.EventRequest, source("limit"), limited, "{}")
	runOnce(t, shop, now, func(_ context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		if in.Session.SubjectID != nil && *in.Session.SubjectID == limited.ID {
			return storeai.RunResult{}, &storeai.RunLimitError{Detail: "撞上了运行上限"}
		}
		return storeai.RunResult{}, fmt.Errorf("模型暂时不可用")
	})

	byStatus := map[string]*uuid.UUID{}
	for _, event := range allEvents(t, shop, inbox.ID) {
		byStatus[event.Status] = event.SessionID
	}
	if byStatus["pending"] == nil || byStatus["failed"] == nil {
		t.Fatalf("a failed or retried event lost its run: %v", byStatus)
	}
	runs := shop.Call(t, shop.Owner, "list_ai_runs", map[string]any{"scope": "store"}, 200).Body["runs"].([]any)
	if len(runs) != 2 {
		t.Fatalf("runs = %v", runs)
	}
	var failed []string
	for _, item := range runs {
		run := item.(map[string]any)
		if run["events"].(map[string]any)["count"] != float64(1) {
			t.Fatalf("run events = %v", run["events"])
		}
		if run["last_error"] != nil {
			failed = append(failed, run["last_error"].(string))
		}
	}
	if len(failed) != 1 || !strings.Contains(failed[0], "撞上了运行上限") {
		t.Fatalf("failure reasons = %v", failed)
	}
}

func TestRunDetailListsToolCallsWithFailureAndErrorTextOnly(t *testing.T) {
	shop, now, _, _ := chatShop(t, nil)
	inbox := storeInbox(t, shop)
	history := []ai.Message{
		{Role: ai.RoleUser, Content: "要办的事"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "list_customers", Arguments: "{}"}, {ID: "c2", Name: "create_coupon", Arguments: "{}"}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: `{"很长的成功结果":"不该出现在列表里"}`},
		{Role: ai.RoleTool, ToolCallID: "c2", Content: "测试顾客甲 13800000000 的券已发完", Failed: true},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c3", Name: "get_stats", Arguments: "{}"}, {ID: "c4", Name: "send_note", Arguments: "{}"}}},
		{Role: ai.RoleTool, ToolCallID: "c3", Content: ai.InternalToolError, Failed: true},
		{Role: ai.RoleTool, ToolCallID: "c4", Content: ai.InterruptedCallNotice, Failed: true},
	}
	run := insertRun(t, shop, runRow{inboxID: inbox.ID, messages: history, updatedAt: now})

	body := shop.Call(t, shop.Owner, "get_ai_run", map[string]any{"scope": "store", "id": run}, 200).Body
	var got []string
	for _, item := range body["tool_calls"].([]any) {
		call := item.(map[string]any)
		got = append(got, fmt.Sprintf("%s %s failed=%v error=%s", call["tool_call_id"], call["name"], call["failed"], call["error"]))
	}
	want := []string{
		"c1 list_customers failed=false error=",
		"c2 create_coupon failed=true error=测试顾客甲 13800000000 的券已发完",
		"c3 get_stats failed=true error=" + ai.InternalToolError,
		"c4 send_note failed=true error=" + ai.InterruptedCallNotice,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("tool_calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if strings.Contains(fmt.Sprint(body["tool_calls"]), "不该出现") {
		t.Fatalf("a successful result body is in tool_calls: %v", body["tool_calls"])
	}
}
