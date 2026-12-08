package storeai_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// newAftersale 在一张已结账的单上建一张返工售后单；原因里带手机号，用来验证它不会进事件批。
func newAftersale(t *testing.T, shop *optest.Shop, day string) uuid.UUID {
	t.Helper()
	orderID := createDigestOrderDay(t, shop, day)
	shop.SetNow(at(day, 13, 0))
	out := shop.Call(t, shop.Owner, "create_aftersale", map[string]any{"order_id": orderID, "type": "redo", "reason": "顾客电话13800138000说颜色不对"}, 200)
	return uuid.MustParse(out.Body["id"].(string))
}

func toolMessages(model *scriptedModel) []string {
	final := model.messages[len(model.messages)-1]
	out := []string{}
	for _, message := range final {
		if message.Role == ai.RoleTool {
			out = append(out, message.Content)
		}
	}
	return out
}

func TestAftersaleApprovalRulePrefersOnDutyNonCreatorWithPermission(t *testing.T) {
	shop := open(t)
	day := "2026-11-27"
	now := at(day, 11, 0)
	id := newAftersale(t, shop, "2026-11-26")
	manager := shop.Role("店长")
	offDuty, _ := shop.Hire("休班店长", "002", "offduty", manager)
	onDuty, _ := shop.Hire("当班店长", "003", "onduty", manager)
	noPermission, _ := shop.Hire("发型师", "004", "stylist", shop.Role("发型师"))
	shop.SetNow(now)
	for i, staff := range []uuid.UUID{noPermission, shop.Res.OwnerID, onDuty} {
		shop.Call(t, shop.Owner, "add_punch", map[string]any{
			"staff_id": staff, "at": at(day, 8+i, 0).Format(time.RFC3339), "reason": "验证当班审批优先顺序",
		}, 200)
	}

	model := &scriptedModel{}
	runner := newRunner(shop, model)
	runner.Classifier = func() ai.Model { return model }
	runOnce(t, shop, now, runner.Run)
	if len(model.messages) != 0 {
		t.Fatalf("model calls = %d, want 0", len(model.messages))
	}
	events := allEvents(t, shop, staffInbox(t, shop, onDuty).ID)
	if len(events) != 1 || events[0].Kind != storeai.EventRequest || events[0].SubjectID == nil || *events[0].SubjectID != id {
		t.Fatalf("on-duty approver events = %+v", events)
	}
	var payload struct {
		RequestID uuid.UUID `json:"request_id"`
	}
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	request := requestByID(t, shop, payload.RequestID)
	var options []string
	if err := json.Unmarshal(request.Options, &options); err != nil {
		t.Fatal(err)
	}
	if request.Kind != "review" || request.ToStaffID != onDuty || strings.Join(options, ",") != "approved,rejected" {
		t.Fatalf("approval request = %+v, options = %v", request, options)
	}
	for _, staff := range []uuid.UUID{shop.Res.OwnerID, offDuty, noPermission} {
		if events := allEvents(t, shop, staffInbox(t, shop, staff).ID); len(events) != 0 {
			t.Fatalf("ineligible or off-duty staff %s received events: %+v", staff, events)
		}
	}
}

func TestStoreRunAcceptsAftersaleSubject(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := newAftersale(t, shop, "2026-11-26")
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("create_request", map[string]any{"to_staff_id": staff, "kind": "review", "options": []string{"approved", "rejected"}, "subject_kind": storeai.SubjectAftersale, "subject_id": id}),
		toolTurn("schedule_follow_up", map[string]any{"subject_kind": storeai.SubjectAftersale, "subject_id": id, "minutes": 60}),
		finalTurn("已交办"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	events := allEvents(t, shop, staffInbox(t, shop, staff).ID)
	if len(events) != 1 || events[0].Kind != storeai.EventRequest || events[0].SubjectKind == nil || *events[0].SubjectKind != storeai.SubjectAftersale || events[0].SubjectID == nil || *events[0].SubjectID != id {
		t.Fatalf("employee events = %+v", events)
	}
	for _, text := range toolMessages(model) {
		if strings.Contains(text, "不认识") || strings.Contains(text, "对象不在本店") || strings.Contains(text, "invalid") {
			t.Fatalf("tool message = %s", text)
		}
	}
	timers := allTimers(t, shop, storeInbox(t, shop).ID)
	if len(timers) == 0 || timers[0].Status != "scheduled" || timers[0].SubjectID == nil || *timers[0].SubjectID != id {
		t.Fatalf("timers = %+v", timers)
	}
}

// subjectKindEnum 取模型看到的某个工具的 subject_kind 可选值。
func subjectKindEnum(t *testing.T, tools []ops.Tool, name string) []string {
	t.Helper()
	for _, tool := range tools {
		if tool.Name != name {
			continue
		}
		properties, _ := tool.Parameters["properties"].(map[string]any)
		kind, _ := properties["subject_kind"].(map[string]any)
		values, _ := kind["enum"].([]string)
		return values
	}
	t.Fatalf("tool %s not offered", name)
	return nil
}

func TestRunToolsOfferAftersaleSubjectKind(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := newAftersale(t, shop, "2026-11-26")
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	store := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	runOnce(t, shop, now, newRunner(shop, store).Run)
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectAftersale, ID: id}})
	want := strings.Join([]string{storeai.SubjectCouponRedemption, storeai.SubjectAftersale, storeai.SubjectPayrollMonth}, ",")
	for _, name := range []string{"schedule_follow_up", "create_request"} {
		if got := strings.Join(subjectKindEnum(t, store.tools[0], name), ","); got != want {
			t.Fatalf("%s subject_kind = %s", name, got)
		}
	}
	employee := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	runOnce(t, shop, now, newRunner(shop, employee).Run)
	if got := strings.Join(subjectKindEnum(t, employee.tools[0], "remind_me"), ","); got != want {
		t.Fatalf("remind_me subject_kind = %s", got)
	}
}

func TestStoreRunRejectsForeignAftersale(t *testing.T) {
	shop := open(t)
	other := open(t)
	now := at("2026-11-27", 10, 0)
	foreign := newAftersale(t, other, "2026-11-26")
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("create_request", map[string]any{"to_staff_id": staff, "kind": "inform", "subject_kind": storeai.SubjectAftersale, "subject_id": foreign}),
		toolTurn("schedule_follow_up", map[string]any{"subject_kind": storeai.SubjectAftersale, "subject_id": foreign, "minutes": 60}),
		finalTurn("知道了"),
	}}
	// 触发一次运行：往门店收件箱放一条事件。
	emitEvent(t, shop, storeInbox(t, shop), now, storeai.EventAftersaleCreated, "aftersale_created:"+foreign.String(), storeai.Subject{Kind: storeai.SubjectAftersale, ID: uuid.New()}, "{}")
	runOnce(t, shop, now, newRunner(shop, model).Run)
	texts := toolMessages(model)
	if len(texts) < 2 || !strings.Contains(texts[0], "对象不在本店") || !strings.Contains(texts[1], "对象不在本店") {
		t.Fatalf("tool messages = %v", texts)
	}
	if events := allEvents(t, shop, staffInbox(t, shop, staff).ID); len(events) != 0 {
		t.Fatalf("request emitted: %+v", events)
	}
}

func TestEmployeeRunGetsAftersaleFactsWithoutReason(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := newAftersale(t, shop, "2026-11-26")
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	// 先让门店运行消化 aftersale_created，再给员工交办，员工运行才拿到下面的脚本。
	runOnce(t, shop, now, newRunner(shop, &scriptedModel{turns: []ai.Message{finalTurn("安静")}}).Run)
	createRequest(t, shop, now, storeai.CreateRequestInput{
		StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform",
		Subject: storeai.Subject{Kind: storeai.SubjectAftersale, ID: id},
	})
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("remind_me", map[string]any{"tier": "daily", "subject_kind": storeai.SubjectAftersale, "subject_id": id, "body": "回访顾客，约返工"}),
		finalTurn("已提醒"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	var user string
	for _, message := range model.messages[0] {
		if message.Role == ai.RoleUser {
			user += message.Content
		}
	}
	for _, want := range []string{`"aftersale_id":"` + id.String() + `"`, `"type":"redo"`, `"status":"pending"`, `"order_business_date":"2026-11-26"`, `"facts"`} {
		if !strings.Contains(user, want) {
			t.Fatalf("event batch lacks %s: %s", want, user)
		}
	}
	for _, forbidden := range []string{"13800138000", "颜色不对", "汇总顾客"} {
		if strings.Contains(user, forbidden) {
			t.Fatalf("event batch has %s: %s", forbidden, user)
		}
	}
	if contains(model.toolNames(0), "get_aftersale") {
		t.Fatalf("employee gained aftersale read tool: %v", model.toolNames(0))
	}
	rows := outboxRows(t, shop, staff)
	if len(rows) != 1 || rows[0].SubjectID != id || rows[0].Tier != "daily" {
		t.Fatalf("outbox = %+v", rows)
	}
}

func TestRunPromptsDescribeAftersaleFlow(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := newAftersale(t, shop, "2026-11-26")
	emitEvent(t, shop, storeInbox(t, shop), now, storeai.EventAftersaleCreated, "aftersale_created:"+id.String(), storeai.Subject{Kind: storeai.SubjectAftersale, ID: id}, "{}")
	store := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	runOnce(t, shop, now, newRunner(shop, store).Run)
	if len(store.messages) != 1 {
		t.Fatalf("model fallback when no eligible approver: calls = %d, want 1", len(store.messages))
	}
	prompt := store.systemPrompt()
	for _, unwanted := range []string{"工资锁定前检查：", "团购券：收到", "回访清单：调"} {
		if strings.Contains(prompt, unwanted) {
			t.Fatalf("aftersale fallback prompt includes unrelated instructions %q", unwanted)
		}
	}
	for _, want := range []string{"aftersale_created", "aftersale_resolved", "service_staff_ids", "aftersales.manage", "退款类", "finish closed"} {
		if !strings.Contains(store.systemPrompt(), want) {
			t.Fatalf("store prompt lacks %s", want)
		}
	}
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectAftersale, ID: id}})
	employee := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	runOnce(t, shop, now, newRunner(shop, employee).Run)
	for _, want := range []string{"售后单交办", "facts", "返工", "不写顾客姓名"} {
		if !strings.Contains(employee.systemPrompt(), want) {
			t.Fatalf("employee prompt lacks %s", want)
		}
	}
}

func TestReviewRequestNeedsPendingAftersale(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := newAftersale(t, shop, "2026-11-26")
	shop.Call(t, shop.Owner, "approve_aftersale", map[string]any{"id": id}, 200)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("create_request", map[string]any{"to_staff_id": staff, "kind": "review", "options": []string{"approved", "rejected"}, "subject_kind": storeai.SubjectAftersale, "subject_id": id}),
		toolTurn("create_request", map[string]any{"to_staff_id": staff, "kind": "inform", "subject_kind": storeai.SubjectAftersale, "subject_id": id}),
		finalTurn("完成"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	texts := toolMessages(model)
	if len(texts) < 2 || !strings.Contains(texts[0], "这张售后单已处理") || strings.Contains(texts[1], "已处理") {
		t.Fatalf("tool messages = %v", texts)
	}
	events := allEvents(t, shop, staffInbox(t, shop, staff).ID)
	if len(events) != 1 || events[0].Kind != storeai.EventRequest {
		t.Fatalf("employee events = %+v", events)
	}
}

func TestEmployeeRunRefusesReminderWithUncheckedNumber(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := newAftersale(t, shop, "2026-11-26")
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	runOnce(t, shop, now, newRunner(shop, &scriptedModel{turns: []ai.Message{finalTurn("安静")}}).Run)
	createRequest(t, shop, now, storeai.CreateRequestInput{
		StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform",
		Subject: storeai.Subject{Kind: storeai.SubjectAftersale, ID: id},
	})
	remind := func(body string) ai.Message {
		return toolTurn("remind_me", map[string]any{"tier": "daily", "subject_kind": storeai.SubjectAftersale, "subject_id": id, "body": body})
	}
	model := &scriptedModel{turns: []ai.Message{remind("返工补偿 777 元"), remind("返工补偿 555 元"), remind("返工补偿 333 元"), finalTurn("已提醒")}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	texts := toolMessages(model)
	if len(texts) < 3 || !strings.Contains(texts[0], "777") || !strings.Contains(texts[0], "没有在事件、工具结果里找到") || !strings.Contains(texts[1], "555") {
		t.Fatalf("tool messages = %v", texts)
	}
	rows := outboxRows(t, shop, staff)
	if len(rows) != 1 || rows[0].Body != "返工补偿 333 元\n\n以下数字未核对：333" {
		t.Fatalf("outbox = %+v, want one reminder carrying the marker", rows)
	}
}

func TestEmployeeRunAcceptsReminderNumbersFromTheEvent(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := newAftersale(t, shop, "2026-11-26")
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	runOnce(t, shop, now, newRunner(shop, &scriptedModel{turns: []ai.Message{finalTurn("安静")}}).Run)
	createRequest(t, shop, now, storeai.CreateRequestInput{
		StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform",
		Subject: storeai.Subject{Kind: storeai.SubjectAftersale, ID: id},
	})
	// 事件批里有营业日 2026-11-26 和手机号以外的字段；正文引用营业日的月和日是事实，日期写法本身也豁免。
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("remind_me", map[string]any{"tier": "daily", "subject_kind": storeai.SubjectAftersale, "subject_id": id, "body": "11月26日的单要返工"}),
		finalTurn("已提醒"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	rows := outboxRows(t, shop, staff)
	if len(rows) != 1 || rows[0].Body != "11月26日的单要返工" || strings.Contains(rows[0].Body, ai.UnverifiedMarker) {
		t.Fatalf("outbox = %+v", rows)
	}
}

func TestEmployeeRunAcceptsReminderNumbersFromToolResults(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := newAftersale(t, shop, "2026-11-26")
	staff, _ := shop.Hire("小李", "7351", "li01", shop.Role("店长"))
	runOnce(t, shop, now, newRunner(shop, &scriptedModel{turns: []ai.Message{finalTurn("安静")}}).Run)
	createRequest(t, shop, now, storeai.CreateRequestInput{
		StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform",
		Subject: storeai.Subject{Kind: storeai.SubjectAftersale, ID: id},
	})
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("list_staff", map[string]any{}),
		toolTurn("remind_me", map[string]any{"tier": "daily", "subject_kind": storeai.SubjectAftersale, "subject_id": id, "body": "工号 7351 的同事要回访"}),
		finalTurn("已提醒"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	rows := outboxRows(t, shop, staff)
	if len(rows) != 1 || rows[0].Body != "工号 7351 的同事要回访" {
		t.Fatalf("outbox = %+v, texts = %v", rows, toolMessages(model))
	}
}
