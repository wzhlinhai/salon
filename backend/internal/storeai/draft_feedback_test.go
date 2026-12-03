package storeai_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

const draftSummary = "新建顾客甲"

func expireScan(shop *optest.Shop, now time.Time) {
	shop.SetNow(now)
	drafts.ExpireOnce(context.Background(), shop.Pool, shop.Registry, now, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// reminderDraftFixture 是员工收件箱运行起的一张草稿：员工在对象上收到交办、发了提醒（话题父条）并起草了一张。
type reminderDraftFixture struct {
	shop    *optest.Shop
	staff   uuid.UUID
	subject storeai.Subject
	model   *scriptedModel
	runner  *storeai.Runner
	now     time.Time
	draftID uuid.UUID
	parent  uuid.UUID
}

func newReminderDraftFixture(t *testing.T) *reminderDraftFixture {
	t.Helper()
	model := &scriptedModel{}
	shop, staff, subject, runner, now := draftRunSetup(t, model)
	model.turns = []ai.Message{toolTurn("remind_me", remindMeArgs(subject)), toolTurn("create_customer", draftArgs("甲")), finalTurn("好")}
	runOnce(t, shop, now, runner.Run)
	f := &reminderDraftFixture{shop: shop, staff: staff, subject: subject, model: model, runner: runner, now: now}
	ids := staffDrafts(t, shop, staff)
	if len(ids) != 1 {
		t.Fatalf("drafts = %v", ids)
	}
	f.draftID = ids[0]
	for _, row := range outboxRows(t, shop, staff) {
		if row.ParentID == nil {
			f.parent = row.ID
		}
	}
	if f.parent == uuid.Nil || draftReminderID(t, shop, f.draftID) == nil || *draftReminderID(t, shop, f.draftID) != f.parent {
		t.Fatalf("draft is not attached to the topic parent %v", f.parent)
	}
	// 提醒默认还是 queued，等派发才变已发出；这里直接标成已发出，跟进只写在已发出的父条下。
	f.setParentStatus(t, "UPDATE ai_outbox SET status='sent', sent_at=now() WHERE id=$1")
	return f
}

// replies 返回话题父条下的跟进正文。
func (f *reminderDraftFixture) replies(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, row := range outboxRows(t, f.shop, f.staff) {
		if row.ParentID != nil && *row.ParentID == f.parent {
			if row.Status != "sent" {
				t.Fatalf("follow-up status = %s, want sent", row.Status)
			}
			out = append(out, row.Body)
		}
	}
	return out
}

func (f *reminderDraftFixture) reject(t *testing.T, reason string) {
	t.Helper()
	f.shop.Call(t, f.shop.Owner, "reject_draft", map[string]any{"id": f.draftID, "reason": reason}, 200)
}

func (f *reminderDraftFixture) confirm(t *testing.T) {
	t.Helper()
	got := f.shop.Call(t, f.shop.Owner, "get_draft", map[string]any{"id": f.draftID}, 200).Body
	f.shop.Call(t, f.shop.Owner, "confirm_draft", map[string]any{"id": f.draftID, "version": got["version"]}, 200)
}

// nextRun 给员工在同一对象上再来一条交办并跑一次，返回这次发给模型的消息里提到草稿的那几条。
func (f *reminderDraftFixture) nextRun(t *testing.T, now time.Time) []string {
	t.Helper()
	createRequest(t, f.shop, now, storeai.CreateRequestInput{StoreID: f.shop.Res.StoreID, ToStaffID: f.staff, Kind: "inform", Subject: f.subject})
	calls := f.model.calls
	// 时钟往后拨时门店收件箱的定时事件也会触发一次门店运行，给它也备一条回答。
	f.model.turns = append(f.model.turns, finalTurn("知道了"), finalTurn("知道了"))
	runOnce(t, f.shop, now, f.runner.Run)
	if f.model.calls <= calls {
		t.Fatal("the employee run did not call the model")
	}
	var out []string
	for _, input := range f.model.messages[calls:] {
		for _, message := range input {
			if message.Role == ai.RoleUser && strings.Contains(message.Content, "草稿「"+draftSummary+"」") {
				out = append(out, message.Content)
			}
		}
	}
	return out
}

func (f *reminderDraftFixture) feedbackRows(t *testing.T) (total, undelivered int) {
	t.Helper()
	total = countRows(t, f.shop, "SELECT count(*) FROM ai_draft_feedback")
	undelivered = countRows(t, f.shop, "SELECT count(*) FROM ai_draft_feedback WHERE delivered_at IS NULL")
	return total, undelivered
}

func TestReminderDraftRejectedFollowsUpAndIsCarriedOnce(t *testing.T) {
	f := newReminderDraftFixture(t)
	modelCalls := f.model.calls
	events := len(allEvents(t, f.shop, staffInbox(t, f.shop, f.staff).ID))
	f.reject(t, "名字不对")
	if f.model.calls != modelCalls || len(allEvents(t, f.shop, staffInbox(t, f.shop, f.staff).ID)) != events {
		t.Fatalf("the result woke the model: calls %d -> %d", modelCalls, f.model.calls)
	}
	if got := f.replies(t); len(got) != 1 || got[0] != "草稿「"+draftSummary+"」已拒绝：名字不对" {
		t.Fatalf("follow-ups = %v", got)
	}
	if total, undelivered := f.feedbackRows(t); total != 1 || undelivered != 1 {
		t.Fatalf("feedback rows = %d, undelivered %d", total, undelivered)
	}
	carried := f.nextRun(t, f.now)
	if len(carried) != 1 || !strings.Contains(carried[0], "草稿「"+draftSummary+"」被拒绝，原因：名字不对") {
		t.Fatalf("model input = %v, want the rejection with its reason once", carried)
	}
	if _, undelivered := f.feedbackRows(t); undelivered != 0 {
		t.Fatalf("undelivered = %d after carrying", undelivered)
	}
	again := f.nextRun(t, f.now)
	if len(again) != 1 {
		t.Fatalf("third run input mentions the draft in %d messages, want only the old one from the session history", len(again))
	}
	if got := f.replies(t); len(got) != 1 {
		t.Fatalf("follow-ups = %v", got)
	}
}

func TestReminderDraftConfirmedCarriesTheExecutionResult(t *testing.T) {
	f := newReminderDraftFixture(t)
	f.confirm(t)
	if got := f.replies(t); len(got) != 1 || got[0] != "草稿「"+draftSummary+"」已确认" {
		t.Fatalf("follow-ups = %v", got)
	}
	carried := f.nextRun(t, f.now)
	if len(carried) != 1 || !strings.Contains(carried[0], "草稿「"+draftSummary+"」已确认。执行结果：create_customer 结果编号 ") {
		t.Fatalf("model input = %v, want the confirmation with the execution result", carried)
	}
}

func TestReminderDraftExpiredSaysExpiredNotRejected(t *testing.T) {
	f := newReminderDraftFixture(t)
	later := at("2026-11-29", 10, 0)
	modelCalls := f.model.calls
	expireScan(f.shop, later)
	if f.model.calls != modelCalls {
		t.Fatal("the scan woke the model")
	}
	if got := f.replies(t); len(got) != 1 || got[0] != "草稿「"+draftSummary+"」已过期，没人处理" {
		t.Fatalf("follow-ups = %v", got)
	}
	expireScan(f.shop, later.Add(time.Hour))
	if got := f.replies(t); len(got) != 1 {
		t.Fatalf("a second scan wrote another follow-up: %v", got)
	}
	carried := f.nextRun(t, later)
	if len(carried) != 1 || !strings.Contains(carried[0], "已过期，没人处理") || strings.Contains(carried[0], "拒绝") {
		t.Fatalf("model input = %v, want the expiry without any mention of rejection", carried)
	}
}

func TestDraftFeedbackSameOutcomeNotifiedTwiceWritesOnce(t *testing.T) {
	f := newReminderDraftFixture(t)
	f.reject(t, "不要了")
	for range 2 {
		err := db.InTenant(context.Background(), f.shop.Pool, f.shop.Res.TenantID, func(q *dbgen.Queries) error {
			return storeai.DraftResolved(context.Background(), q, f.now.Add(time.Minute), f.shop.Res.StoreID, f.draftID, "rejected", "不要了")
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if total, _ := f.feedbackRows(t); total != 1 {
		t.Fatalf("feedback rows = %d, want 1", total)
	}
	if got := f.replies(t); len(got) != 1 {
		t.Fatalf("follow-ups = %v, want 1", got)
	}
}

func TestDraftFeedbackIsNotCarriedAgainAfterAResume(t *testing.T) {
	f := newReminderDraftFixture(t)
	f.reject(t, "名字不对")
	createRequest(t, f.shop, f.now, storeai.CreateRequestInput{StoreID: f.shop.Res.StoreID, ToStaffID: f.staff, Kind: "inform", Subject: f.subject})
	// 第一次运行带入结果、跑完一个工具调用后在第 2 次检查点（工具结果存下之后）崩溃；事件留在 running，结果行还没标成已带。
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := &scriptedModel{turns: []ai.Message{toolTurn("no_such_tool", map[string]any{})}}
	run := crashAfterCheckpoint(2, cancel, newRunner(f.shop, first).Run)
	storeai.RunOnce(ctx, f.shop.Pool, func() time.Time { return f.now }, run, discardLogger())
	if total, undelivered := f.feedbackRows(t); total != 1 || undelivered != 1 {
		t.Fatalf("after the crash: rows %d, undelivered %d", total, undelivered)
	}
	resumed := &scriptedModel{turns: []ai.Message{finalTurn("接着办")}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, resumed).Run)
	if resumed.calls != 1 {
		t.Fatalf("resumed calls = %d", resumed.calls)
	}
	mentions := 0
	for _, message := range resumed.messages[0] {
		if message.Role == ai.RoleUser && strings.Contains(message.Content, "名字不对") {
			mentions++
		}
	}
	if mentions != 1 {
		t.Fatalf("the rejection appears in %d user messages after the resume, want 1", mentions)
	}
	if _, undelivered := f.feedbackRows(t); undelivered != 0 {
		t.Fatalf("undelivered = %d after the resumed run", undelivered)
	}
}

func TestDraftWithoutConversationOrReminderSendsNothing(t *testing.T) {
	shop, now, _, _ := chatShop(t, &scriptedModel{})
	shop.Call(t, shop.Owner, "create_draft", map[string]any{
		"operation": "create_customer", "params": map[string]any{"name": "王姐"}, "summary": "新建顾客王姐", "utterance": "建个顾客",
	}, 200)
	expireScan(shop, now.Add(72*time.Hour))
	if n := countRows(t, shop, "SELECT count(*) FROM ai_drafts WHERE status = 'expired'"); n != 1 {
		t.Fatalf("expired drafts = %d", n)
	}
	for _, sql := range []string{"SELECT count(*) FROM ai_draft_feedback", "SELECT count(*) FROM ai_inbox_events", "SELECT count(*) FROM ai_outbox", "SELECT count(*) FROM ai_conversation_messages"} {
		if n := countRows(t, shop, sql); n != 0 {
			t.Fatalf("%s = %d, want 0", sql, n)
		}
	}
}

func TestConversationDraftExpiredWritesOneNoteAndNoRun(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		calls++
		return finalTurn("好"), nil
	})
	shop, now, _, _ := chatShop(t, model)
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	conversationID, _, _ := draftedConversation(t, shop, drafter, drafterToken, now)
	later := now.Add(72 * time.Hour)
	expireScan(shop, later)
	expireScan(shop, later.Add(time.Hour))
	if calls != 0 {
		t.Fatalf("model calls = %d during the scan", calls)
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_inbox_events"); n != 0 {
		t.Fatalf("inbox events = %d, want none", n)
	}
	conversation := getConversation(t, shop, drafterToken, conversationID.String())
	want := []string{"user:建个顾客", "assistant:已起草，请确认", "event:草稿「新建顾客王姐」已过期，没人处理"}
	if !sameStrings(messageSummary(conversation), want) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
	if n := countRows(t, shop, "SELECT count(*) FROM ai_draft_feedback WHERE delivered_at IS NOT NULL"); n != 1 {
		t.Fatalf("feedback rows = %d", n)
	}
	history := captureHistory(t, shop, drafterToken, conversationID.String(), later, "还有别的事")
	joined := strings.Join(history, "\n")
	if !strings.Contains(joined, "已过期，没人处理") || strings.Contains(joined, "拒绝") {
		t.Fatalf("next input = %q, want the expiry and no rejection", joined)
	}
}

// setParentStatus 把话题父条改成别的状态，模拟还排在汇总里没发（queued）或已撤回（withdrawn）。
func (f *reminderDraftFixture) setParentStatus(t *testing.T, update string) {
	t.Helper()
	tx := dbtest.AppTx(t, f.shop.Pool, f.shop.Res.TenantID)
	dbtest.Exec(t, tx, update, f.parent)
	dbtest.Commit(t, tx)
}

func TestReminderDraftResultOnUnsentParentWritesNoFollowUp(t *testing.T) {
	for name, update := range map[string]string{
		"queued":    "UPDATE ai_outbox SET status='queued', sent_at=NULL WHERE id=$1",
		"withdrawn": "UPDATE ai_outbox SET status='withdrawn', withdrawn_at=now() WHERE id=$1",
	} {
		t.Run(name, func(t *testing.T) {
			f := newReminderDraftFixture(t)
			f.setParentStatus(t, update)
			f.reject(t, "名字不对")
			if total, undelivered := f.feedbackRows(t); total != 1 || undelivered != 1 {
				t.Fatalf("feedback rows = %d, undelivered %d", total, undelivered)
			}
			for _, row := range outboxRows(t, f.shop, f.staff) {
				if row.ParentID != nil {
					t.Fatalf("a follow-up was written under a %s parent: %+v", name, row)
				}
			}
		})
	}
}

func TestReminderDraftResultWaitsForTheSubjectLock(t *testing.T) {
	f := newReminderDraftFixture(t)
	tx := dbtest.AppTx(t, f.shop.Pool, f.shop.Res.TenantID)
	if err := dbgen.New(tx).LockOutboxSubject(t.Context(), dbgen.LockOutboxSubjectParams{
		StoreID: f.shop.Res.StoreID, SubjectKind: f.subject.Kind, SubjectID: f.subject.ID,
	}); err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	done := make(chan optest.Result, 1)
	go func() {
		done <- f.shop.HTTPWithToken(t, f.shop.Owner, "reject_draft", map[string]any{"id": f.draftID, "reason": "不要了"})
	}()
	optest.AssertWaiting(t, f.shop.Pool, done, 1)
	dbtest.Commit(t, tx)
	optest.WaitResult(t, done, 200)
	if got := f.replies(t); len(got) != 1 {
		t.Fatalf("follow-ups = %v", got)
	}
}

func TestDraftFeedbackIsOnlyCarriedWithARealEvent(t *testing.T) {
	f := newReminderDraftFixture(t)
	f.reject(t, "名字不对")
	request := createRequest(t, f.shop, f.now, storeai.CreateRequestInput{StoreID: f.shop.Res.StoreID, ToStaffID: f.staff, Kind: "inform", Subject: f.subject})
	// 交办在运行前已作废：这批事件过滤后一条不剩，不能只为带结果去调模型。
	tx := dbtest.AppTx(t, f.shop.Pool, f.shop.Res.TenantID)
	dbtest.Exec(t, tx, "UPDATE ai_requests SET status='cancelled' WHERE id=$1", request.ID)
	dbtest.Commit(t, tx)
	// 数 messages 而不是 calls：脚本用完时模型报错但不加 calls。
	calls := len(f.model.messages)
	runOnce(t, f.shop, f.now, f.runner.Run)
	if len(f.model.messages) != calls {
		t.Fatalf("the model was called %d times for a batch with no real event", len(f.model.messages)-calls)
	}
	if _, undelivered := f.feedbackRows(t); undelivered != 1 {
		t.Fatalf("undelivered = %d, want the result kept for the next real event", undelivered)
	}
}

func TestDraftFeedbackIsOnlyCarriedToItsInboxAndSubject(t *testing.T) {
	f := newReminderDraftFixture(t)
	f.reject(t, "名字不对")
	other, _ := f.shop.Hire("小张", "004", "zhang01", f.shop.Role("店长"))
	otherSubject := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: insertCouponRedemption(t, f.shop, f.now)}
	for name, request := range map[string]storeai.CreateRequestInput{
		"another staff":             {StoreID: f.shop.Res.StoreID, ToStaffID: other, Kind: "inform", Subject: f.subject},
		"another subject":           {StoreID: f.shop.Res.StoreID, ToStaffID: f.staff, Kind: "inform", Subject: otherSubject},
		"another staff and subject": {StoreID: f.shop.Res.StoreID, ToStaffID: other, Kind: "inform", Subject: otherSubject},
	} {
		createRequest(t, f.shop, f.now, request)
		calls := f.model.calls
		f.model.turns = append(f.model.turns, finalTurn("知道了"), finalTurn("知道了"))
		runOnce(t, f.shop, f.now, f.runner.Run)
		if f.model.calls <= calls {
			t.Fatalf("%s: the run did not call the model", name)
		}
		for _, input := range f.model.messages[calls:] {
			for _, message := range input {
				if message.Role == ai.RoleUser && strings.Contains(message.Content, "名字不对") {
					t.Fatalf("%s: the rejection leaked into the model input: %s", name, message.Content)
				}
			}
		}
	}
	if _, undelivered := f.feedbackRows(t); undelivered != 1 {
		t.Fatalf("undelivered = %d, want the result still waiting for its own inbox and subject", undelivered)
	}
}

func TestConversationDraftExpiredInArchivedConversationOnlyRecordsTheResult(t *testing.T) {
	shop, now, _, _ := chatShop(t, &scriptedModel{})
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	conversationID, _, _ := draftedConversation(t, shop, drafter, drafterToken, now)
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, "UPDATE ai_conversations SET archived_at=$2 WHERE id=$1", conversationID, now)
	dbtest.Commit(t, tx)
	before := countRows(t, shop, "SELECT count(*) FROM ai_conversation_messages")
	expireScan(shop, now.Add(72*time.Hour))
	if n := countRows(t, shop, "SELECT count(*) FROM ai_draft_feedback WHERE delivered_at IS NOT NULL"); n != 1 {
		t.Fatalf("feedback rows = %d, want the dedup row", n)
	}
	if after := countRows(t, shop, "SELECT count(*) FROM ai_conversation_messages"); after != before {
		t.Fatalf("messages %d -> %d, an archived conversation must not get a note", before, after)
	}
}
