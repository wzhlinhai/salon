package storeai_test

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func digestEvent(t *testing.T, shop *optest.Shop, inbox dbgen.AiInbox, now time.Time, key string) dbgen.AiInboxEvent {
	t.Helper()
	payload := `{"periodic_key":"` + key + `"}`
	emitEvent(t, shop, inbox, now, storeai.EventPeriodicDue, source("digest"), storeai.Subject{}, payload)
	events := allEvents(t, shop, inbox.ID)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Kind == storeai.EventPeriodicDue {
			return events[i]
		}
	}
	t.Fatal("digest event not emitted")
	return dbgen.AiInboxEvent{}
}

func digestRows(t *testing.T, shop *optest.Shop, recipient uuid.UUID) []dbgen.AiOutbox {
	t.Helper()
	out := []dbgen.AiOutbox{}
	for _, row := range outboxRows(t, shop, recipient) {
		if row.SubjectKind == storeai.SubjectDigest {
			out = append(out, row)
		}
	}
	return out
}

func digestQueue(t *testing.T, shop *optest.Shop, now time.Time, recipient uuid.UUID, tier string, count int) []dbgen.AiOutbox {
	t.Helper()
	out := make([]dbgen.AiOutbox, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, putReminder(t, shop, now, storeai.PutReminderInput{
			StoreID: shop.Res.StoreID, RecipientID: recipient, Tier: tier,
			Subject: uniqueSubject("coupon_redemption"), Body: "通知正文",
		}))
	}
	return out
}

func digestMessage(t *testing.T, model *scriptedModel, call int) map[string]any {
	t.Helper()
	for _, message := range model.messages[call] {
		if message.Role != ai.RoleUser {
			continue
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(message.Content), &body); err != nil {
			t.Fatalf("digest user message is not JSON: %v\n%s", err, message.Content)
		}
		return body
	}
	t.Fatal("digest user message missing")
	return nil
}

func digestUserText(t *testing.T, model *scriptedModel, call int) string {
	t.Helper()
	for _, message := range model.messages[call] {
		if message.Role == ai.RoleUser {
			return message.Content
		}
	}
	t.Fatal("digest user message missing")
	return ""
}

func createDigestOrderDay(t *testing.T, shop *optest.Shop, day string) string {
	t.Helper()
	item := uuid.MustParse(shop.Call(t, shop.Owner, "create_item", map[string]any{
		"name": "汇总项目", "price": "100.00", "discountable": true,
		"labor_fee_amount": nil, "labor_fee_percent": nil, "positions": []any{}, "level_prices": []any{},
	}, 200).Body["id"].(string))
	customer := uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "汇总顾客", "phone": "13800138000"}, 200).Body["customer"].(map[string]any)["id"].(string))
	d, err := time.ParseInLocation("2006-01-02", day, settings.Location)
	if err != nil {
		t.Fatal(err)
	}
	shop.SetNow(time.Date(d.Year(), d.Month(), d.Day(), 12, 0, 0, 0, settings.Location))
	order := shop.Call(t, shop.Owner, "open_order", map[string]any{
		"customer_id": customer, "gender": "female", "designated": false,
		"items": []any{map[string]any{"item_id": item, "staff": []any{}}},
	}, 200)
	orderID := order.Body["id"].(string)
	shop.Call(t, shop.Owner, "checkout_orders", map[string]any{
		"orders": []any{map[string]any{"order_id": orderID, "payments": []any{map[string]any{"method": "cash", "amount": "100.00"}}}},
	}, 200)
	return orderID
}

func createDigestBusinessDay(t *testing.T, shop *optest.Shop, day string, cash string) string {
	t.Helper()
	orderID := createDigestOrderDay(t, shop, day)
	d, err := time.ParseInLocation("2006-01-02", day, settings.Location)
	if err != nil {
		t.Fatal(err)
	}
	shop.SetNow(time.Date(d.Year(), d.Month(), d.Day()+1, 8, 0, 0, 0, settings.Location))
	shop.Call(t, shop.Owner, "close_day", map[string]any{
		"date": day, "cash_counted": cash, "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0", "note": nil,
	}, 200)
	return orderID
}

func TestDigestDailySendsOneAndListHidesAttached(t *testing.T) {
	shop := open(t)
	createDigestBusinessDay(t, shop, "2026-11-26", "90.00")
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	queued := digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 2)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	event := digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有通知；昨日现金差额 -10.00 元。"})}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 1 {
		t.Fatalf("model calls = %d", model.calls)
	}
	body := digestMessage(t, model, 0)
	if body["digest"] != storeai.DigestDaily {
		t.Fatalf("digest payload = %v", body)
	}
	notifications := body["notifications"].([]any)
	if len(notifications) != 2 {
		t.Fatalf("notifications = %v", notifications)
	}
	if _, ok := body["closing_yesterday"]; !ok {
		t.Fatalf("closing facts missing: %v", body)
	}
	closing := body["closing_yesterday"].(map[string]any)
	diffs := closing["differences"].([]any)
	if len(diffs) != 1 || diffs[0].(map[string]any)["amount"] != "-10.00" {
		t.Fatalf("closing = %v", closing)
	}
	tools := model.toolNames(0)
	if !containsString(tools, "send_digest") || !containsString(tools, "finish") || containsString(tools, "remind_me") {
		t.Fatalf("digest tools = %v", tools)
	}
	if containsString(tools, ai.LoadSkillName) || strings.Contains(model.systemPrompt(), "技能目录") {
		t.Fatalf("digest run has load_skill or a skill catalog: %v", tools)
	}
	digests := digestRows(t, shop, shop.Res.OwnerID)
	if len(digests) != 1 {
		t.Fatalf("digest rows = %+v", digests)
	}
	digest := digests[0]
	if digest.Status != "sent" || digest.Tier != "daily" || digest.SubjectID != event.ID || digest.DigestID != nil || !digest.SentAt.Valid {
		t.Fatalf("digest = %+v", digest)
	}
	rows := outboxRows(t, shop, shop.Res.OwnerID)
	for _, row := range rows {
		if row.SubjectKind == storeai.SubjectDigest {
			continue
		}
		if row.DigestID == nil || *row.DigestID != digest.ID || row.Status != "sent" {
			t.Fatalf("attached row = %+v", row)
		}
	}
	list := shop.Call(t, shop.Owner, "list_my_reminders", map[string]any{}, 200)
	items := list.Body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("top-level items = %v", items)
	}
	item := items[0].(map[string]any)
	if item["id"] != digest.ID.String() || len(item["notifications"].([]any)) != 2 {
		t.Fatalf("digest item = %v", item)
	}
	if list.Body["unread_count"].(float64) != 1 {
		t.Fatalf("unread = %v", list.Body["unread_count"])
	}
	shop.Call(t, shop.Owner, "mark_my_reminder_read", map[string]any{"id": digest.ID}, 200)
	list = shop.Call(t, shop.Owner, "list_my_reminders", map[string]any{}, 200)
	if list.Body["unread_count"].(float64) != 0 {
		t.Fatalf("unread after mark = %v", list.Body["unread_count"])
	}
	for _, row := range outboxRows(t, shop, shop.Res.OwnerID) {
		if !row.ReadAt.Valid {
			t.Fatalf("row not read: %+v", row)
		}
	}
	_ = queued
}

func TestDigestWeeklySendsWithoutClosing(t *testing.T) {
	shop := open(t)
	now := at("2026-11-30", 10, 0)
	shop.SetNow(now)
	digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "weekly", 1)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestWeekly)
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "本周有通知。"})}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	body := digestMessage(t, model, 0)
	if _, ok := body["closing_yesterday"]; ok {
		t.Fatalf("weekly digest included closing: %v", body)
	}
	digests := digestRows(t, shop, shop.Res.OwnerID)
	if len(digests) != 1 || digests[0].Tier != "weekly" {
		t.Fatalf("digests = %+v", digests)
	}
}

func TestDigestEmptyDoesNotCallModel(t *testing.T) {
	shop := open(t)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	inbox := staffInbox(t, shop, staff)
	event := digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 0 {
		t.Fatalf("model calls = %d", model.calls)
	}
	if rows := digestRows(t, shop, staff); len(rows) != 0 {
		t.Fatalf("digest rows = %+v", rows)
	}
	events := allEvents(t, shop, inbox.ID)
	if events[0].ID != event.ID || events[0].Status != "done" {
		t.Fatalf("event = %+v", events[0])
	}
	sessions := allSessions(t, shop, inbox.ID)
	if len(sessions) != 1 || sessions[0].Status != "closed" {
		t.Fatalf("sessions = %+v", sessions)
	}
}

func TestDigestOmitsClosingWithoutPermission(t *testing.T) {
	shop := open(t)
	createDigestOrderDay(t, shop, "2026-11-26")
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	digestQueue(t, shop, now.Add(-time.Hour), staff, "daily", 1)
	inbox := staffInbox(t, shop, staff)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有通知。"})}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	body := digestMessage(t, model, 0)
	if _, ok := body["closing_yesterday"]; ok {
		t.Fatalf("stylist digest included closing: %v", body)
	}
}

func TestDigestNoSendKeepsNotificationsQueued(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	queued := digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 1)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{finalTurn("这次没有要说的")}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if rows := digestRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("digest rows = %+v", rows)
	}
	for _, row := range outboxRows(t, shop, shop.Res.OwnerID) {
		if row.ID == queued[0].ID && (row.Status != "queued" || row.DigestID != nil) {
			t.Fatalf("notification = %+v", row)
		}
	}
}

func TestDigestSnapshotOnlyBeforeEvent(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	before := putReminder(t, shop, now.Add(-2*time.Hour), storeai.PutReminderInput{
		StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID, Tier: "daily", Subject: uniqueSubject("coupon_redemption"), Body: "事件前",
	})
	after := putReminder(t, shop, now.Add(time.Hour), storeai.PutReminderInput{
		StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID, Tier: "daily", Subject: uniqueSubject("coupon_redemption"), Body: "事件后",
	})
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "只带事件前的通知。"})}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	body := digestMessage(t, model, 0)
	if n := len(body["notifications"].([]any)); n != 1 {
		t.Fatalf("notifications = %d", n)
	}
	for _, row := range outboxRows(t, shop, shop.Res.OwnerID) {
		switch row.ID {
		case before.ID:
			if row.DigestID == nil {
				t.Fatalf("before not attached: %+v", row)
			}
		case after.ID:
			if row.Status != "queued" || row.DigestID != nil {
				t.Fatalf("after wrongly attached: %+v", row)
			}
		}
	}
}

func TestDigestAttachSkipsWithdrawn(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	first := putReminder(t, shop, now.Add(-2*time.Hour), storeai.PutReminderInput{
		StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID, Tier: "daily", Subject: uniqueSubject("coupon_redemption"), Body: "会撤回",
	})
	second := putReminder(t, shop, now.Add(-2*time.Hour), storeai.PutReminderInput{
		StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID, Tier: "daily", Subject: uniqueSubject("coupon_redemption"), Body: "保留",
	})
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	withdrawn := false
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "只带还排队的通知。"})}}
	modelBeforeSend := &callbackModel{inner: model, before: func() {
		if withdrawn {
			return
		}
		withdrawn = true
		if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
			return q.WithdrawOutbox(context.Background(), dbgen.WithdrawOutboxParams{
				Now: pgtype.Timestamptz{Time: now, Valid: true}, StoreID: shop.Res.StoreID, SubjectKind: first.SubjectKind, SubjectID: first.SubjectID,
			})
		}); err != nil {
			t.Error(err)
		}
	}}
	runOnce(t, shop, now, newRunner(shop, modelBeforeSend).Run)
	digests := digestRows(t, shop, shop.Res.OwnerID)
	if len(digests) != 1 {
		t.Fatalf("digests = %+v", digests)
	}
	for _, row := range outboxRows(t, shop, shop.Res.OwnerID) {
		switch row.ID {
		case first.ID:
			if row.Status != "withdrawn" || row.DigestID != nil {
				t.Fatalf("withdrawn row = %+v", row)
			}
		case second.ID:
			if row.DigestID == nil || *row.DigestID != digests[0].ID {
				t.Fatalf("kept row = %+v", row)
			}
		}
	}
}

func TestDigestSameRunSecondSendRejected(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 1)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
		{ID: "first", Name: "send_digest", Arguments: `{"body":"汇总甲"}`},
		{ID: "second", Name: "send_digest", Arguments: `{"body":"汇总乙"}`},
	}}}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if rows := digestRows(t, shop, shop.Res.OwnerID); len(rows) != 1 {
		t.Fatalf("digest rows = %+v", rows)
	}
	tools := sessionToolMessages(t, shop, inbox.ID)
	if len(tools) != 2 || !strings.Contains(tools[1], "这次汇总已经发过了") {
		t.Fatalf("tool results = %v", tools)
	}
}

func TestDigestEventRetryCannotSendAgain(t *testing.T) {
	shop := open(t)
	createDigestBusinessDay(t, shop, "2026-11-26", "90.00")
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	event := digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	var session dbgen.AiSession
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		session, err = q.CreateSession(context.Background(), dbgen.CreateSessionParams{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID, Now: pgtype.Timestamptz{Time: now, Valid: true},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("send_digest", map[string]any{"body": "已汇总。"}),
		toolTurn("send_digest", map[string]any{"body": "重试汇总。"}),
		finalTurn("结束"),
	}}
	runner := newRunner(shop, model)
	run := func() storeai.RunResult {
		result, err := runner.Run(context.Background(), storeai.RunInput{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, Inbox: inbox, Session: session,
			Events: []dbgen.AiInboxEvent{event}, Now: now,
			Tx: func(ctx context.Context, fn func(*dbgen.Queries) error) error {
				return db.InTenant(ctx, shop.Pool, shop.Res.TenantID, fn)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	run()
	result := run()
	if rows := digestRows(t, shop, shop.Res.OwnerID); len(rows) != 1 {
		t.Fatalf("digest rows = %+v", rows)
	}
	var messages []ai.Message
	if err := json.Unmarshal(result.Messages, &messages); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range messages {
		if message.Role == ai.RoleTool && strings.Contains(message.Content, "这次汇总已经发过了") {
			found = true
		}
	}
	if !found {
		t.Fatalf("retry messages = %+v", messages)
	}
}

func TestSendDigestRejectsPhone(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 1)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("send_digest", map[string]any{"body": "联系 13800138000"}),
		finalTurn("不发"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if rows := digestRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("digest rows = %+v", rows)
	}
	tools := sessionToolMessages(t, shop, inbox.ID)
	if len(tools) != 1 || !strings.Contains(tools[0], "汇总里不能写手机号") {
		t.Fatalf("tool results = %v", tools)
	}
}

func TestDigestInactiveRecipientFinishesWithoutModel(t *testing.T) {
	shop := open(t)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	inbox := staffInbox(t, shop, staff)
	shop.Call(t, shop.Owner, "deactivate_staff", map[string]any{"staff_id": staff}, 200)
	event := digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 0 {
		t.Fatalf("model calls = %d", model.calls)
	}
	events := allEvents(t, shop, inbox.ID)
	if events[0].ID != event.ID || events[0].Status != "done" {
		t.Fatalf("event = %+v", events[0])
	}
}

type callbackModel struct {
	inner  ai.Model
	before func()
	once   bool
}

func (m *callbackModel) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	if !m.once {
		m.once = true
		m.before()
	}
	return m.inner.Chat(ctx, messages, tools)
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func sessionToolMessages(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []string {
	t.Helper()
	sessions := allSessions(t, shop, inboxID)
	if len(sessions) == 0 {
		t.Fatal("no sessions")
	}
	var messages []ai.Message
	if err := json.Unmarshal(sessions[len(sessions)-1].Messages, &messages); err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, message := range messages {
		if message.Role == ai.RoleTool {
			out = append(out, message.Content)
		}
	}
	return out
}

func TestSendDigestRejectsLongBody(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 1)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("send_digest", map[string]any{"body": strings.Repeat("字", 201)}),
		finalTurn("不发"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if rows := digestRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("digest rows = %+v", rows)
	}
	tools := sessionToolMessages(t, shop, inbox.ID)
	if len(tools) != 1 || !strings.Contains(tools[0], "汇总正文须为 1 到 200 字") {
		t.Fatalf("tool results = %v", tools)
	}
}

func TestDigestToolsAreExactlySendAndFinish(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 1)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有通知。"})}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	tools := model.toolNames(0)
	sort.Strings(tools)
	if strings.Join(tools, ",") != "finish,send_digest" {
		t.Fatalf("digest tools = %v", tools)
	}
	if containsString(tools, ai.ReadToolResultName) || containsString(tools, ai.CompactToolName) || containsString(tools, ai.DelegateName) {
		t.Fatalf("digest run offers loop tools or delegate: %v", tools)
	}
}

func TestDigestFinishForcesClosed(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	queued := digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 1)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("finish", map[string]any{"status": "waiting", "waiting_for": "等别人"}),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	sessions := allSessions(t, shop, inbox.ID)
	if len(sessions) != 1 || sessions[0].Status != "closed" || sessions[0].WaitingFor != nil {
		t.Fatalf("sessions = %+v", sessions)
	}
	if rows := digestRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("digest rows = %+v", rows)
	}
	for _, row := range outboxRows(t, shop, shop.Res.OwnerID) {
		if row.ID == queued[0].ID && (row.Status != "queued" || row.DigestID != nil) {
			t.Fatalf("notification = %+v", row)
		}
	}
}

func TestDigestMasksPhonesInUserPayload(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	putReminder(t, shop, now.Add(-time.Hour), storeai.PutReminderInput{
		StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID, Tier: "daily",
		Subject: uniqueSubject("coupon_redemption"), Body: "顾客电话 13800138000 要回访",
	})
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有通知。"})}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	raw := digestUserText(t, model, 0)
	if strings.Contains(raw, "13800138000") {
		t.Fatalf("phone leaked to model: %s", raw)
	}
	if !strings.Contains(raw, "[手机号]") {
		t.Fatalf("masked phone missing: %s", raw)
	}
}

func TestSendDigestRejectsInventedNumber(t *testing.T) {
	shop := open(t)
	createDigestBusinessDay(t, shop, "2026-11-26", "90.00")
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	putReminder(t, shop, now.Add(-time.Hour), storeai.PutReminderInput{
		StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID, Tier: "daily",
		Subject: uniqueSubject("coupon_redemption"), Body: "2张券未关联",
	})
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("send_digest", map[string]any{"body": "昨日现金差额 -99.00 元。"}),
		finalTurn("不发"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if rows := digestRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("digest rows = %+v", rows)
	}
	tools := sessionToolMessages(t, shop, inbox.ID)
	if len(tools) != 1 || !strings.Contains(tools[0], "汇总里不能写事实里没有的数字") {
		t.Fatalf("tool results = %v", tools)
	}
}

func TestSendDigestRejectsChineseQuantity(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 1)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("send_digest", map[string]any{"body": "三万元待核。"}),
		finalTurn("不发"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if rows := digestRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("digest rows = %+v", rows)
	}
	tools := sessionToolMessages(t, shop, inbox.ID)
	if len(tools) != 1 || !strings.Contains(tools[0], "汇总里的数量请用阿拉伯数字") {
		t.Fatalf("tool results = %v", tools)
	}
}

func TestSendDigestAcceptsFactNumbersAndDates(t *testing.T) {
	shop := open(t)
	createDigestBusinessDay(t, shop, "2026-11-26", "90.00")
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	putReminder(t, shop, now.Add(-time.Hour), storeai.PutReminderInput{
		StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID, Tier: "daily",
		Subject: uniqueSubject("coupon_redemption"), Body: "2张券未关联",
	})
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("send_digest", map[string]any{"body": "昨日(11/26)现金差额 -10.00 元，2张券未关联。"}),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if rows := digestRows(t, shop, shop.Res.OwnerID); len(rows) != 1 {
		t.Fatalf("digest rows = %+v", rows)
	}
}

func TestRemindAfterDigestBecomesNewTopLevel(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	id := insertCouponRedemption(t, shop, now)
	staff, token := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	subject := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}
	queued := putReminder(t, shop, now.Add(-time.Hour), storeai.PutReminderInput{
		StoreID: shop.Res.StoreID, RecipientID: staff, Tier: "daily", Subject: subject, Body: "先汇总的通知",
	})
	inbox := staffInbox(t, shop, staff)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有通知。"})}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	digests := digestRows(t, shop, staff)
	if len(digests) != 1 {
		t.Fatalf("digests = %+v", digests)
	}
	for _, row := range outboxRows(t, shop, staff) {
		if row.ID == queued.ID && (row.DigestID == nil || *row.DigestID != digests[0].ID) {
			t.Fatalf("queued notification = %+v", row)
		}
	}

	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: subject})
	later := now.Add(time.Minute)
	shop.SetNow(later)
	remindModel := &scriptedModel{turns: []ai.Message{
		toolTurn("remind_me", map[string]any{"tier": "now", "subject_kind": storeai.SubjectCouponRedemption, "subject_id": id, "body": "现在要处理"}),
		finalTurn("已提醒"),
	}}
	runOnce(t, shop, later, newRunner(shop, remindModel).Run)
	runOnce(t, shop, later, noRun)

	var reminder dbgen.AiOutbox
	for _, row := range outboxRows(t, shop, staff) {
		if row.SubjectKind == storeai.SubjectCouponRedemption && row.SubjectID == id && row.Tier == "now" {
			reminder = row
		}
	}
	if reminder.ID == uuid.Nil || reminder.ParentID != nil || reminder.Status != "sent" {
		t.Fatalf("new reminder = %+v", reminder)
	}
	list := shop.Call(t, token, "list_my_reminders", map[string]any{}, 200)
	items := list.Body["items"].([]any)
	found := false
	for _, item := range items {
		if item.(map[string]any)["id"] == reminder.ID.String() {
			found = true
		}
	}
	if !found {
		t.Fatalf("new reminder not top-level: %v", items)
	}
	if list.Body["unread_count"].(float64) != 2 {
		t.Fatalf("unread = %v", list.Body["unread_count"])
	}
	shop.Call(t, token, "mark_my_reminder_read", map[string]any{"id": reminder.ID}, 200)
	list = shop.Call(t, token, "list_my_reminders", map[string]any{}, 200)
	if list.Body["unread_count"].(float64) != 1 {
		t.Fatalf("unread after mark = %v", list.Body["unread_count"])
	}
}

func TestSendDigestSkipsInactiveStaff(t *testing.T) {
	shop := open(t)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	queued := digestQueue(t, shop, now.Add(-time.Hour), staff, "daily", 1)
	inbox := staffInbox(t, shop, staff)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	inner := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有通知。"})}}
	model := &callbackModel{inner: inner, before: func() {
		shop.Call(t, shop.Owner, "deactivate_staff", map[string]any{"staff_id": staff}, 200)
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if inner.calls != 1 {
		t.Fatalf("model calls = %d", inner.calls)
	}
	if rows := digestRows(t, shop, staff); len(rows) != 0 {
		t.Fatalf("digest rows = %+v", rows)
	}
	for _, row := range outboxRows(t, shop, staff) {
		if row.ID == queued[0].ID && (row.Status != "queued" || row.DigestID != nil) {
			t.Fatalf("notification = %+v", row)
		}
	}
	sessions := allSessions(t, shop, inbox.ID)
	if len(sessions) != 1 || sessions[0].Status != "closed" {
		t.Fatalf("sessions = %+v", sessions)
	}
	events := allEvents(t, shop, inbox.ID)
	if len(events) != 1 || events[0].Status != "done" {
		t.Fatalf("events = %+v", events)
	}
}

func TestDigestQueuedLimitKeepsRestQueued(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 51)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有通知。"})}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	body := digestMessage(t, model, 0)
	if n := len(body["notifications"].([]any)); n != 50 {
		t.Fatalf("notifications = %d", n)
	}
	attached, queued := 0, 0
	for _, row := range outboxRows(t, shop, shop.Res.OwnerID) {
		if row.SubjectKind == storeai.SubjectDigest {
			continue
		}
		switch {
		case row.DigestID != nil:
			attached++
		case row.Status == "queued":
			queued++
		}
	}
	if attached != 50 || queued != 1 {
		t.Fatalf("attached = %d queued = %d", attached, queued)
	}
}

func TestDigestNotificationsPerDigestLimit(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	var digestID uuid.UUID
	if err := tx.QueryRow(context.Background(), `
		INSERT INTO ai_outbox (tenant_id,store_id,recipient_id,tier,subject_kind,subject_id,body,status,queued_at,sent_at)
		VALUES ($1,$2,$3,'daily','digest',$4,'汇总','sent',$5,$5) RETURNING id`,
		shop.Res.TenantID, shop.Res.StoreID, shop.Res.OwnerID, uuid.New(), now).Scan(&digestID); err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	for i := 0; i < 51; i++ {
		dbtest.Exec(t, tx, `
			INSERT INTO ai_outbox (tenant_id,store_id,recipient_id,tier,subject_kind,subject_id,body,status,queued_at,sent_at,digest_id)
			VALUES ($1,$2,$3,'daily','coupon_redemption',$4,'通知','sent',$5,$5,$6)`,
			shop.Res.TenantID, shop.Res.StoreID, shop.Res.OwnerID, uuid.New(), now, digestID)
	}
	dbtest.Commit(t, tx)
	list := shop.Call(t, shop.Owner, "list_my_reminders", map[string]any{}, 200)
	items := list.Body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %v", items)
	}
	if n := len(items[0].(map[string]any)["notifications"].([]any)); n != 50 {
		t.Fatalf("notifications = %d", n)
	}
}

func TestRunRejectsMixedDigestAndRequestEvents(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	id := insertCouponRedemption(t, shop, now)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	subject := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}
	putReminder(t, shop, now.Add(-time.Hour), storeai.PutReminderInput{
		StoreID: shop.Res.StoreID, RecipientID: staff, Tier: "daily", Subject: subject, Body: "待汇总",
	})
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: subject})
	inbox := staffInbox(t, shop, staff)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	events := allEvents(t, shop, inbox.ID)
	if len(events) != 2 {
		t.Fatalf("events = %+v", events)
	}
	var session dbgen.AiSession
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		session, err = q.CreateSession(context.Background(), dbgen.CreateSessionParams{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID,
			Now: pgtype.Timestamptz{Time: now, Valid: true},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{turns: []ai.Message{finalTurn("不应运行")}}
	_, err := newRunner(shop, model).Run(context.Background(), storeai.RunInput{
		TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, Inbox: inbox, Session: session,
		Events: events, Now: now,
		Tx: func(ctx context.Context, fn func(*dbgen.Queries) error) error {
			return db.InTenant(ctx, shop.Pool, shop.Res.TenantID, fn)
		},
	})
	if err == nil || !strings.Contains(err.Error(), "digest and other events must run separately") {
		t.Fatalf("run = %v", err)
	}
	if model.calls != 0 {
		t.Fatalf("model calls = %d", model.calls)
	}
	if rows := digestRows(t, shop, staff); len(rows) != 0 {
		t.Fatalf("digest rows = %+v", rows)
	}
}

func TestSendDigestAcceptsNotificationCount(t *testing.T) {
	t.Run("count allowed", func(t *testing.T) {
		shop := open(t)
		now := at("2026-11-27", 10, 0)
		shop.SetNow(now)
		digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 2)
		inbox := staffInbox(t, shop, shop.Res.OwnerID)
		digestEvent(t, shop, inbox, now, storeai.DigestDaily)
		model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有2条通知。"})}}
		runOnce(t, shop, now, newRunner(shop, model).Run)
		if rows := digestRows(t, shop, shop.Res.OwnerID); len(rows) != 1 {
			t.Fatalf("digest rows = %+v", rows)
		}
	})

	t.Run("other count rejected", func(t *testing.T) {
		shop := open(t)
		now := at("2026-11-27", 10, 0)
		shop.SetNow(now)
		digestQueue(t, shop, now.Add(-time.Hour), shop.Res.OwnerID, "daily", 2)
		inbox := staffInbox(t, shop, shop.Res.OwnerID)
		digestEvent(t, shop, inbox, now, storeai.DigestDaily)
		model := &scriptedModel{turns: []ai.Message{
			toolTurn("send_digest", map[string]any{"body": "今天有3条通知。"}),
			finalTurn("不发"),
		}}
		runOnce(t, shop, now, newRunner(shop, model).Run)
		if rows := digestRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
			t.Fatalf("digest rows = %+v", rows)
		}
		tools := sessionToolMessages(t, shop, inbox.ID)
		if len(tools) != 1 || !strings.Contains(tools[0], "汇总里不能写事实里没有的数字") {
			t.Fatalf("tool results = %v", tools)
		}
	})
}
