package storeai_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// insertDraft 直接写一张草稿；reminderID 为空表示不属于任何提醒。
func insertDraft(t *testing.T, shop *optest.Shop, initiator uuid.UUID, operation, status, summary string, expiresAt time.Time, reminderID *uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	err := tx.QueryRow(context.Background(), `
		INSERT INTO ai_drafts (tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at,reminder_id)
		VALUES ($1,$2,$3,$4,'口述','{}','{}',$5,$6,'2026-11-27',$7,$8,$9) RETURNING id`,
		shop.Res.TenantID, shop.Res.StoreID, initiator, operation, summary, status, expiresAt, at("2026-11-27", 9, 0), reminderID).Scan(&id)
	if err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	return id
}

func draftReminderID(t *testing.T, shop *optest.Shop, id uuid.UUID) *uuid.UUID {
	t.Helper()
	var reminderID *uuid.UUID
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(context.Background(), `SELECT reminder_id FROM ai_drafts WHERE id = $1`, id).Scan(&reminderID); err != nil {
		t.Fatal(err)
	}
	return reminderID
}

func draftCount(t *testing.T, shop *optest.Shop) int {
	t.Helper()
	var n int
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(context.Background(), `SELECT count(*) FROM ai_drafts`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMyReminderDraftsOnlyVisiblePendingUnexpired(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	staffA, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	staffB, tokenB := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	later, earlier := at("2026-11-27", 23, 0), at("2026-11-27", 9, 30)
	sent := now
	reminder := insertOutbox(t, shop, staffB, "now", uniqueSubject("coupon_redemption"), "提醒", "sent", nil, &sent, nil, nil)
	reply := insertOutbox(t, shop, staffB, "now", uniqueSubject("coupon_redemption"), "别的提醒", "sent", nil, &sent, nil, nil)
	shown := insertDraft(t, shop, staffB, "create_customer", "pending", "本人待确认", later, &reminder)
	insertDraft(t, shop, staffB, "create_customer", "confirmed", "已确认", later, &reminder)
	insertDraft(t, shop, staffB, "create_customer", "rejected", "已拒绝", later, &reminder)
	insertDraft(t, shop, staffB, "create_customer", "pending", "已过期", earlier, &reminder)
	insertDraft(t, shop, staffA, "create_appointment", "pending", "别人的预约草稿", later, &reminder)
	insertDraft(t, shop, staffB, "create_customer", "pending", "不属于这条提醒", later, nil)
	// 本人起草、但本人现在没有这个操作的权限：还看得到，确认不了。
	noPerm := shop.Call(t, shop.Owner, "create_role", map[string]any{"name": "无权", "permissions": []any{}}, 200).Body["id"].(string)
	powerless, powerlessToken := shop.Hire("无权员工", "004", "powerless", uuid.MustParse(noPerm))
	powerlessReminder := insertOutbox(t, shop, powerless, "now", uniqueSubject("coupon_redemption"), "无权的提醒", "sent", nil, &sent, nil, nil)
	powerlessOwn := insertDraft(t, shop, powerless, "create_customer", "pending", "无权自己的", later, &powerlessReminder)
	otherReminderDraft := insertDraft(t, shop, staffB, "create_customer", "pending", "另一条提醒的", later, &reply)

	result := shop.Call(t, tokenB, "list_my_reminders", map[string]any{}, 200)
	byID := map[string][]any{}
	for _, raw := range result.Body["items"].([]any) {
		item := raw.(map[string]any)
		byID[item["id"].(string)] = item["drafts"].([]any)
	}
	got := byID[reminder.String()]
	if len(got) != 1 {
		t.Fatalf("drafts = %v", got)
	}
	first := got[0].(map[string]any)
	if first["id"] != shown.String() || first["summary"] != "本人待确认" || first["status"] != "pending" || first["can_confirm"] != true || first["high_risk"] != false {
		t.Fatalf("draft = %v", first)
	}
	mine := shop.Call(t, powerlessToken, "list_my_reminders", map[string]any{}, 200)
	checked := false
	for _, raw := range mine.Body["items"].([]any) {
		item := raw.(map[string]any)
		if item["id"] != powerlessReminder.String() {
			continue
		}
		list := item["drafts"].([]any)
		if len(list) != 1 || list[0].(map[string]any)["id"] != powerlessOwn.String() || list[0].(map[string]any)["can_confirm"] != false {
			t.Fatalf("powerless drafts = %v", list)
		}
		checked = true
	}
	if !checked {
		t.Fatalf("powerless reminder missing: %v", mine.Body["items"])
	}
	if other := byID[reply.String()]; len(other) != 1 || other[0].(map[string]any)["id"] != otherReminderDraft.String() {
		t.Fatalf("other reminder drafts = %v", other)
	}
}

func TestMyReminderDraftsEmptyArrayAndNoDigestDrafts(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	staff, token := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	sent := now
	plain := insertOutbox(t, shop, staff, "now", uniqueSubject("coupon_redemption"), "没有草稿", "sent", nil, &sent, nil, nil)
	digest := insertOutbox(t, shop, staff, "daily", uniqueSubject("digest"), "汇总", "sent", nil, &sent, nil, nil)
	insertDraft(t, shop, staff, "create_customer", "pending", "挂在汇总上", at("2026-11-27", 23, 0), &digest)

	result := shop.Call(t, token, "list_my_reminders", map[string]any{}, 200)
	seen := 0
	for _, raw := range result.Body["items"].([]any) {
		item := raw.(map[string]any)
		drafts, ok := item["drafts"].([]any)
		if !ok || len(drafts) != 0 {
			t.Fatalf("item %v drafts = %v", item["id"], item["drafts"])
		}
		if item["id"] == plain.String() || item["id"] == digest.String() {
			seen++
		}
	}
	if seen != 2 {
		t.Fatalf("items = %v", result.Body["items"])
	}
}

func TestMyReminderListWithDraftsQueryCount(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	owner := shop.Res.OwnerID
	counter := &queryCounter{}
	config := shop.Pool.Config().Copy()
	config.ConnConfig.Tracer = counter
	pool, err := db.NewPoolWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	app := optest.New(t, pool)
	app.SetNow(now)
	caller := shop.MustCaller(shop.Owner)
	addReminder := func() {
		sent := now
		reminder := insertOutbox(t, shop, owner, "now", uniqueSubject("coupon_redemption"), "父", "sent", nil, &sent, nil, nil)
		for range 2 {
			insertDraft(t, shop, owner, "create_customer", "pending", "草稿", at("2026-11-27", 23, 0), &reminder)
		}
	}
	counts := []int64{}
	for _, total := range []int{1, 5} {
		for counter.reminders < total {
			addReminder()
			counter.reminders++
		}
		counter.all.Store(0)
		r := app.HTTP(t, &caller, "list_my_reminders", map[string]any{})
		if r.Status != http.StatusOK || len(r.Body["items"].([]any)) != total {
			t.Fatalf("list = %d %v", r.Status, r.Body)
		}
		for _, raw := range r.Body["items"].([]any) {
			if len(raw.(map[string]any)["drafts"].([]any)) != 2 {
				t.Fatalf("drafts = %v", raw)
			}
		}
		counts = append(counts, counter.all.Load())
	}
	if counts[0] != counts[1] {
		t.Fatalf("query count grew with reminders: %v", counts)
	}
}

func TestDraftReminderForeignKeyRejectsOtherStore(t *testing.T) {
	shop := open(t)
	otherStore := uuid.New()
	if _, err := shop.Pool.Exec(context.Background(), `INSERT INTO stores (id,tenant_id,name,created_at) VALUES ($1,$2,'别店',$3)`, otherStore, shop.Res.TenantID, at("2026-10-10", 9, 0)); err != nil {
		t.Fatal(err)
	}
	var foreign uuid.UUID
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	if err := tx.QueryRow(context.Background(), `
		INSERT INTO ai_outbox (tenant_id,store_id,recipient_id,tier,subject_kind,subject_id,body,status,queued_at)
		VALUES ($1,$2,$3,'now','coupon_redemption',$4,'别店提醒','queued',$5) RETURNING id`,
		shop.Res.TenantID, otherStore, shop.Res.OwnerID, uuid.New(), at("2026-11-27", 8, 0)).Scan(&foreign); err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)

	tx = dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	_, err := tx.Exec(context.Background(), `
		INSERT INTO ai_drafts (tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at,reminder_id)
		VALUES ($1,$2,$3,'create_customer','口述','{}','{}','摘要','pending','2026-11-27',$4,$4,$5)`,
		shop.Res.TenantID, shop.Res.StoreID, shop.Res.OwnerID, at("2026-11-27", 23, 0), foreign)
	dbtest.Rollback(t, tx)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" || pgErr.ConstraintName != "ai_drafts_reminder_fkey" {
		t.Fatalf("cross-store reminder_id = %v", err)
	}
}

// draftRunSetup 开一家店，给员工发一条交办，返回员工、提醒要用的对象和打开了起草工具的 Runner。
func draftRunSetup(t *testing.T, model ai.Model) (shop *optest.Shop, staff uuid.UUID, subject storeai.Subject, runner *storeai.Runner, now time.Time) {
	t.Helper()
	shop = open(t)
	now = at("2026-11-27", 10, 0)
	shop.SetNow(now)
	id := insertCouponRedemption(t, shop, now)
	subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}
	staff, _ = shop.Hire("小李", "002", "li01", shop.Role("店长"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: subject})
	runner = newRunner(shop, model)
	return shop, staff, subject, runner, now
}

func draftArgs(name string) map[string]any {
	return map[string]any{"name": name, "summary": "新建顾客" + name, "utterance": "帮我建"}
}

func remindMeArgs(subject storeai.Subject) map[string]any {
	return map[string]any{"subject_kind": subject.Kind, "subject_id": subject.ID, "body": "这张券还没关联单据"}
}

func staffDrafts(t *testing.T, shop *optest.Shop, staff uuid.UUID) []uuid.UUID {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	rows, err := tx.Query(context.Background(), `SELECT id FROM ai_drafts WHERE initiator = $1 ORDER BY created_at, id`, staff)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func TestEmployeeRunLinksDraftsToTopicParent(t *testing.T) {
	for name, order := range map[string]string{"draft then remind": "draft-first", "remind then draft": "remind-first"} {
		t.Run(name, func(t *testing.T) {
			var turns []ai.Message
			draftThenRemind := order == "draft-first"
			// 占位：真正的对象在 draftRunSetup 里才有，所以脚本由闭包在第一次调用前补上。
			model := &scriptedModel{}
			shop, staff, subject, runner, now := draftRunSetup(t, model)
			if draftThenRemind {
				turns = []ai.Message{toolTurn("create_customer", draftArgs("甲")), toolTurn("remind_me", remindMeArgs(subject)), finalTurn("好")}
			} else {
				turns = []ai.Message{toolTurn("remind_me", remindMeArgs(subject)), toolTurn("create_customer", draftArgs("乙")), finalTurn("好")}
			}
			model.turns = turns
			runOnce(t, shop, now, runner.Run)
			rows := outboxRows(t, shop, staff)
			if len(rows) != 1 || rows[0].ParentID != nil {
				t.Fatalf("outbox = %+v", rows)
			}
			drafts := staffDrafts(t, shop, staff)
			if len(drafts) != 1 {
				t.Fatalf("drafts = %v", drafts)
			}
			if got := draftReminderID(t, shop, drafts[0]); got == nil || *got != rows[0].ID {
				t.Fatalf("reminder_id = %v, want %v", got, rows[0].ID)
			}
		})
	}
}

// requireStaffEventsDone 断言员工收件箱的事件都处理完了（运行没有因保存失败而回滚）。
func requireStaffEventsDone(t *testing.T, shop *optest.Shop, staff uuid.UUID) {
	t.Helper()
	events := allEvents(t, shop, staffInbox(t, shop, staff).ID)
	if len(events) == 0 {
		t.Fatal("no events")
	}
	for _, event := range events {
		if event.Status != "done" {
			t.Fatalf("event status = %s", event.Status)
		}
	}
}

func TestEmployeeRunWithoutTopicParentLeavesReminderIDEmpty(t *testing.T) {
	model := &scriptedModel{}
	shop, staff, _, runner, now := draftRunSetup(t, model)
	model.turns = []ai.Message{toolTurn("create_customer", draftArgs("丙")), finalTurn("好")}
	runOnce(t, shop, now, runner.Run)
	requireStaffEventsDone(t, shop, staff)
	drafts := staffDrafts(t, shop, staff)
	if len(drafts) != 1 || draftReminderID(t, shop, drafts[0]) != nil {
		t.Fatalf("drafts = %v", drafts)
	}
}

func TestEmployeeRunCanComposeDraftGroup(t *testing.T) {
	model := &scriptedModel{}
	shop, staff, _, runner, now := draftRunSetup(t, model)
	model.turns = []ai.Message{toolTurn("compose_draft", map[string]any{
		"steps": []any{
			map[string]any{"operation": "create_customer", "params": map[string]any{"name": "甲"}},
			map[string]any{"operation": "create_customer", "params": map[string]any{"name": "乙"}},
		},
		"summary": "建两位顾客",
	}), finalTurn("好")}
	runOnce(t, shop, now, runner.Run)
	requireStaffEventsDone(t, shop, staff)
	drafts := staffDrafts(t, shop, staff)
	if len(drafts) != 1 {
		t.Fatalf("drafts = %v", drafts)
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_draft_steps WHERE draft_id = $1", drafts[0]); n != 2 {
		t.Fatalf("steps = %d", n)
	}
	if n := countRows(t, shop, "SELECT count(*) FROM customers WHERE name IN ('甲','乙')"); n != 0 {
		t.Fatalf("a draft group must not write business rows before confirmation, got %d customers", n)
	}
}

func TestEmployeeRunIgnoresOthersAndWithdrawnReminders(t *testing.T) {
	model := &scriptedModel{}
	shop, staff, subject, runner, now := draftRunSetup(t, model)
	other, _ := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	sent := now
	// 同一对象上别人的话题父条和本人已撤回的话题父条，都不该被关联。
	insertOutbox(t, shop, other, "now", subject, "别人的", "sent", nil, &sent, nil, nil)
	insertOutbox(t, shop, staff, "now", subject, "已撤回", "withdrawn", nil, &sent, nil, &sent)
	// 本人在别的对象上的话题父条，也不该被关联。
	insertOutbox(t, shop, staff, "now", uniqueSubject("coupon_redemption"), "别的对象", "sent", nil, &sent, nil, nil)
	model.turns = []ai.Message{toolTurn("create_customer", draftArgs("丁")), finalTurn("好")}
	runOnce(t, shop, now, runner.Run)
	requireStaffEventsDone(t, shop, staff)
	drafts := staffDrafts(t, shop, staff)
	if len(drafts) != 1 || draftReminderID(t, shop, drafts[0]) != nil {
		t.Fatalf("drafts = %v", drafts)
	}
}

func TestReminderIDOnlyWrittenByEmployeeInboxRun(t *testing.T) {
	// 员工对话和手工起草走 AI、HTTP 路径，不写 reminder_id。
	shop := open(t)
	shop.SetNow(at("2026-11-27", 10, 0))
	staff, token := shop.Hire("小李", "002", "li01", shop.Role("店长"))
	shop.AI(t, shop.MustCaller(token), "create_customer", map[string]any{"name": "对话", "summary": "对话起草", "utterance": "建"})
	shop.Call(t, token, "create_draft", map[string]any{"operation": "create_customer", "params": map[string]any{"name": "手工"}, "summary": "手工起草", "utterance": "建"}, 200)
	ids := staffDrafts(t, shop, staff)
	if len(ids) != 2 {
		t.Fatalf("drafts = %v", ids)
	}
	for _, id := range ids {
		if draftReminderID(t, shop, id) != nil {
			t.Fatalf("draft %s has reminder_id", id)
		}
	}
	list := shop.Call(t, token, "list_drafts", map[string]any{}, 200)
	for _, raw := range list.Body["drafts"].([]any) {
		draft := raw.(map[string]any)
		if value, ok := draft["reminder_id"]; !ok || value != nil {
			t.Fatalf("list_drafts reminder_id = %v (present %v)", value, ok)
		}
	}
}

func TestStoreRunHasNoDraftToolsEmployeeRunHasThem(t *testing.T) {
	// 门店运行没有起草工具，调用它只得到工具错误、不产生草稿；员工运行有。
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("create_customer", draftArgs("戊")),
		finalTurn("安静"),
	}}
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_redeemed:"+id.String(), id, "{}")
	runner := newRunner(shop, model)
	runOnce(t, shop, now, runner.Run)
	if names := model.toolNames(0); contains(names, "create_customer") || contains(names, "compose_draft") {
		t.Fatalf("store run tools = %v", names)
	}
	if n := draftCount(t, shop); n != 0 {
		t.Fatalf("store run created %d drafts", n)
	}
	var toolResult string
	for _, message := range model.messages[len(model.messages)-1] {
		if message.Role == ai.RoleTool {
			toolResult = message.Content
		}
	}
	if !strings.Contains(toolResult, "工具不存在或不可用") {
		t.Fatalf("tool result = %q", toolResult)
	}

	employeeModel := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	employeeShop, _, _, employeeRunner, employeeNow := draftRunSetup(t, employeeModel)
	runOnce(t, employeeShop, employeeNow, employeeRunner.Run)
	if names := employeeModel.toolNames(0); !contains(names, "create_customer") || !contains(names, "compose_draft") {
		t.Fatalf("employee run tools = %v", names)
	}
}

// insertOutboxAt 写一条指定入队时间、可带话题父条和汇总的提醒行。
func insertOutboxAt(t *testing.T, shop *optest.Shop, recipient uuid.UUID, subject storeai.Subject, status string, parentID, digestID *uuid.UUID, queuedAt time.Time) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	err := tx.QueryRow(context.Background(), `
		INSERT INTO ai_outbox (tenant_id,store_id,recipient_id,tier,subject_kind,subject_id,parent_id,digest_id,body,status,queued_at,sent_at)
		VALUES ($1,$2,$3,'now',$4,$5,$6,$7,'提醒',$8,$9,$9) RETURNING id`,
		shop.Res.TenantID, shop.Res.StoreID, recipient, subject.Kind, subject.ID, parentID, digestID, status, queuedAt).Scan(&id)
	if err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	return id
}

func TestEmployeeRunLinksDraftsToThreadParentNotReply(t *testing.T) {
	// 话题里已有已发出的父条、更晚的后续，以及更晚入队的汇总带走的行：草稿只关联父条。
	model := &scriptedModel{}
	shop, staff, subject, runner, now := draftRunSetup(t, model)
	parent := insertOutboxAt(t, shop, staff, subject, "sent", nil, nil, at("2026-11-27", 8, 0))
	insertOutboxAt(t, shop, staff, subject, "sent", &parent, nil, at("2026-11-27", 9, 0))
	digest := insertOutboxAt(t, shop, staff, storeai.Subject{Kind: storeai.SubjectDigest, ID: uuid.New()}, "sent", nil, nil, at("2026-11-27", 9, 10))
	insertOutboxAt(t, shop, staff, subject, "sent", nil, &digest, at("2026-11-27", 9, 30))
	model.turns = []ai.Message{toolTurn("create_customer", draftArgs("己")), finalTurn("好")}
	runOnce(t, shop, now, runner.Run)
	drafts := staffDrafts(t, shop, staff)
	if len(drafts) != 1 {
		t.Fatalf("drafts = %v", drafts)
	}
	if got := draftReminderID(t, shop, drafts[0]); got == nil || *got != parent {
		t.Fatalf("reminder_id = %v, want %v", got, parent)
	}
}

func TestEmployeeRunDraftCallsCapped(t *testing.T) {
	model := &scriptedModel{}
	shop, staff, _, runner, now := draftRunSetup(t, model)
	for i := range ai.MaxDraftCallsPerAsk + 1 {
		model.turns = append(model.turns, toolTurn("create_customer", draftArgs("上限"+strconv.Itoa(i))))
	}
	model.turns = append(model.turns, finalTurn("好"))
	runOnce(t, shop, now, runner.Run)
	if n := len(staffDrafts(t, shop, staff)); n != ai.MaxDraftCallsPerAsk {
		t.Fatalf("drafts = %d, want %d", n, ai.MaxDraftCallsPerAsk)
	}
	last := ""
	for _, message := range model.messages[len(model.messages)-1] {
		if message.Role == ai.RoleTool {
			last = message.Content
		}
	}
	if want := ai.DraftLimitError().Error(); !strings.Contains(last, want) {
		t.Fatalf("sixth tool result = %q, want %q", last, want)
	}
	requireStaffEventsDone(t, shop, staff)
}

func TestEmployeeRunFollowUpDraftsLinkToSameTopicParent(t *testing.T) {
	scripted := &scriptedModel{}
	shop, staff, subject, runner, now := draftRunSetup(t, scripted)
	scripted.turns = []ai.Message{
		toolTurn("create_customer", draftArgs("续一")), toolTurn("remind_me", remindMeArgs(subject)), finalTurn("先到这"),
		toolTurn("create_customer", draftArgs("续二")), finalTurn("都看了"),
	}
	model := &hookModel{scriptedModel: scripted, before: func(call int) {
		if call == 1 {
			createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: subject})
		}
	}}
	runner.Model = func() ai.Model { return model }
	var runs atomic.Int32
	runOnce(t, shop, now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		runs.Add(1)
		return runner.Run(ctx, in)
	})
	if runs.Load() != 1 || scripted.calls != 5 {
		t.Fatalf("runs = %d, model calls = %d", runs.Load(), scripted.calls)
	}
	rows := outboxRows(t, shop, staff)
	drafts := staffDrafts(t, shop, staff)
	if len(rows) != 1 || len(drafts) != 2 {
		t.Fatalf("outbox = %+v, drafts = %v", rows, drafts)
	}
	for _, id := range drafts {
		if got := draftReminderID(t, shop, id); got == nil || *got != rows[0].ID {
			t.Fatalf("draft %s reminder_id = %v, want %v", id, got, rows[0].ID)
		}
	}
}

func TestEmployeeRunFailureLeavesDraftsUnlinked(t *testing.T) {
	model := &scriptedModel{}
	shop, staff, subject, runner, now := draftRunSetup(t, model)
	insertOutboxAt(t, shop, staff, subject, "sent", nil, nil, at("2026-11-27", 8, 0))
	// 同一调用连续重复：运行算失败，不走 Commit。
	model.turns = []ai.Message{toolTurn("create_customer", draftArgs("失败")), toolTurn("create_customer", draftArgs("失败")), finalTurn("好")}
	runOnce(t, shop, now, runner.Run)
	drafts := staffDrafts(t, shop, staff)
	if len(drafts) != 1 || draftReminderID(t, shop, drafts[0]) != nil {
		t.Fatalf("drafts = %v", drafts)
	}
	for _, event := range allEvents(t, shop, staffInbox(t, shop, staff).ID) {
		if event.Status != "failed" {
			t.Fatalf("event status = %s, want failed", event.Status)
		}
	}
}

func TestEmployeeRunDraftToolsFollowPermissions(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	id := insertCouponRedemption(t, shop, now)
	subject := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}
	role := shop.Call(t, shop.Owner, "create_role", map[string]any{"name": "无权", "permissions": []any{}}, 200).Body["id"].(string)
	powerless, _ := shop.Hire("无权员工", "005", "powerless2", uuid.MustParse(role))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: powerless, Kind: "inform", Subject: subject})
	runOnce(t, shop, now, newRunner(shop, model).Run)
	names := model.toolNames(0)
	if len(names) == 0 || !contains(names, "remind_me") {
		t.Fatalf("tools = %v", names)
	}
	for _, draftTool := range shop.Registry.Tools(shop.MustCaller(shop.Owner)) {
		if draftTool.Draft && contains(names, draftTool.Name) {
			t.Fatalf("powerless run has draft tool %s", draftTool.Name)
		}
	}
}

func TestEmployeeRunCannotCallFillOrder(t *testing.T) {
	// 填槽位开单（#615）只给员工对话：员工后台运行没有点选卡片，工具单上没有它；模型自己写出这个名字也只得到工具错误，不产生草稿，候选也不会进模型。
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("fill_order", map[string]any{"new_customer": map[string]any{"name": "戊", "gender": "female"}, "items": []any{}}),
		finalTurn("好"),
	}}
	shop, _, _, runner, now := draftRunSetup(t, model)
	runOnce(t, shop, now, runner.Run)
	if names := model.toolNames(0); contains(names, "fill_order") {
		t.Fatalf("employee run tools = %v", names)
	}
	if n := draftCount(t, shop); n != 0 {
		t.Fatalf("employee run created %d drafts via fill_order", n)
	}
	var toolResult string
	for _, message := range model.messages[len(model.messages)-1] {
		if message.Role == ai.RoleTool {
			toolResult = message.Content
		}
	}
	if !strings.Contains(toolResult, "工具不存在或不可用：fill_order") {
		t.Fatalf("tool result = %q", toolResult)
	}
}
