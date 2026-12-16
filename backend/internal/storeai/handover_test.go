package storeai_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func createPosition(t *testing.T, shop *optest.Shop, name string) uuid.UUID {
	t.Helper()
	return uuid.MustParse(shop.Call(t, shop.Owner, "create_position", map[string]any{"name": name}, 200).Body["id"].(string))
}

func hireStaff(t *testing.T, shop *optest.Shop, name, number, account string, role uuid.UUID, position *uuid.UUID) (uuid.UUID, string) {
	t.Helper()
	args := map[string]any{"name": name, "number": number, "role_ids": []any{role}}
	if position != nil {
		args["position_id"] = *position
	}
	id := uuid.MustParse(shop.Call(t, shop.Owner, "create_staff", args, 200).Body["id"].(string))
	password := "password-" + account
	shop.Call(t, shop.Owner, "set_staff_login", map[string]any{"staff_id": id, "login_account": account, "password": password}, 200)
	return id, shop.MustLogin(account, password)
}

func clockAt(t *testing.T, shop *optest.Shop, token string, now time.Time) {
	t.Helper()
	shop.SetNow(now)
	shop.Call(t, token, "clock_in", map[string]any{}, 200)
}

func nextHandover(t *testing.T, shop *optest.Shop, now time.Time, requestID uuid.UUID) storeai.HandoverResult {
	t.Helper()
	return inTenant(t, shop, func(q *dbgen.Queries) (storeai.HandoverResult, error) {
		return storeai.NextHandover(context.Background(), q, now, requestID)
	})
}

func cancelHandoverRequest(t *testing.T, shop *optest.Shop, id uuid.UUID) {
	t.Helper()
	inTenant(t, shop, func(q *dbgen.Queries) (dbgen.AiRequest, error) {
		return storeai.CancelRequest(context.Background(), q, id)
	})
}

func setAIHandoverSetting(t *testing.T, shop *optest.Shop, now time.Time, key string, value int) {
	t.Helper()
	shop.SetNow(now)
	shop.Call(t, shop.Owner, "change_setting", map[string]any{
		"key": key, "value": value, "effective_from": settings.Date(now).Format(settings.DateLayout),
	}, 200)
}

func handoverSubject() storeai.Subject {
	return storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: uuid.New()}
}

type handoverEnv struct {
	shop *optest.Shop
	now  time.Time
	t    *testing.T
}

func newHandoverEnv(t *testing.T) *handoverEnv {
	t.Helper()
	return &handoverEnv{shop: open(t), now: at("2026-11-27", 10, 0), t: t}
}

func (e *handoverEnv) hire(name, number, account, role string, pos *uuid.UUID) (uuid.UUID, string) {
	e.t.Helper()
	return hireStaff(e.t, e.shop, name, number, account, e.shop.Role(role), pos)
}

func (e *handoverEnv) req(to uuid.UUID, dueOffset ...time.Duration) (dbgen.AiRequest, storeai.Subject) {
	e.t.Helper()
	subject := handoverSubject()
	in := storeai.CreateRequestInput{StoreID: e.shop.Res.StoreID, ToStaffID: to, Kind: "inform", Subject: subject}
	if len(dueOffset) > 0 {
		due := e.now.Add(dueOffset[0])
		in.DueAt = &due
	}
	return createRequest(e.t, e.shop, e.now, in), subject
}

func (e *handoverEnv) next(id uuid.UUID) storeai.HandoverResult {
	e.t.Helper()
	return nextHandover(e.t, e.shop, e.now, id)
}

func (e *handoverEnv) clock(token string, offset time.Duration) {
	e.t.Helper()
	clockAt(e.t, e.shop, token, e.now.Add(offset))
}

func (e *handoverEnv) set(key string, value int) {
	e.t.Helper()
	setAIHandoverSetting(e.t, e.shop, e.now, key, value)
}

func TestNextHandoverClosedDoesNothing(t *testing.T) {
	e := newHandoverEnv(t)
	staff, _ := e.hire("小李", "002", "li01", "发型师", nil)
	request, _ := e.req(staff)
	cancelHandoverRequest(t, e.shop, request.ID)
	inbox := staffInbox(t, e.shop, staff)
	before := len(allEvents(t, e.shop, inbox.ID))
	result := e.next(request.ID)
	if result.Action != storeai.HandoverNone || result.Request.ID != request.ID || result.NextFollowUp != nil {
		t.Fatalf("result = %+v", result)
	}
	if after := len(allEvents(t, e.shop, inbox.ID)); after != before {
		t.Fatalf("events changed: %d -> %d", before, after)
	}
}

func TestNextHandoverFirstRemindsSamePerson(t *testing.T) {
	e := newHandoverEnv(t)
	staff, _ := e.hire("小李", "002", "li01", "发型师", nil)
	request, _ := e.req(staff, 2*time.Hour)
	result := e.next(request.ID)
	if result.Action != storeai.HandoverRemind || result.Request.ID != request.ID || result.Request.Attempt != 1 || result.Request.Status != "open" {
		t.Fatalf("result = %+v", result)
	}
	if result.NextFollowUp == nil || !result.NextFollowUp.Equal(e.now.Add(30*time.Minute)) {
		t.Fatalf("next = %v", result.NextFollowUp)
	}
	events := allEvents(t, e.shop, staffInbox(t, e.shop, staff).ID)
	if len(events) != 2 || events[1].SourceKey != "request:"+request.ID.String()+":remind:1" || events[1].Kind != storeai.EventRequest {
		t.Fatalf("events = %+v", events)
	}
	var payload map[string]any
	if err := json.Unmarshal(events[1].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["request_id"] != request.ID.String() || payload["attempt"] != float64(1) {
		t.Fatalf("payload = %v", payload)
	}
}

func TestNextHandoverSecondReassignsSamePosition(t *testing.T) {
	e := newHandoverEnv(t)
	position := createPosition(t, e.shop, "大工")
	a, aToken := e.hire("小李", "002", "li01", "发型师", &position)
	b, bToken := e.hire("小王", "003", "wang01", "发型师", &position)
	e.clock(aToken, -time.Hour)
	e.clock(bToken, -2*time.Hour)
	request, subject := e.req(a, 2*time.Hour)
	putReminder(t, e.shop, e.now, storeai.PutReminderInput{StoreID: e.shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "给小李"})
	putReminder(t, e.shop, e.now, storeai.PutReminderInput{StoreID: e.shop.Res.StoreID, RecipientID: b, Tier: "now", Subject: subject, Body: "给小王"})
	if result := e.next(request.ID); result.Action != storeai.HandoverRemind {
		t.Fatalf("first = %+v", result)
	}
	result := e.next(request.ID)
	if result.Action != storeai.HandoverReassign || result.Request.ID == request.ID || result.Request.ToStaffID != b || result.Request.Status != "open" {
		t.Fatalf("second = %+v", result)
	}
	if result.Request.PreviousID == nil || *result.Request.PreviousID != request.ID {
		t.Fatalf("previous = %v", result.Request.PreviousID)
	}
	if result.NextFollowUp == nil || !result.NextFollowUp.Equal(e.now.Add(30*time.Minute)) {
		t.Fatalf("next = %v", result.NextFollowUp)
	}
	if got := requestByID(t, e.shop, request.ID); got.Status != "reassigned" {
		t.Fatalf("old status = %s", got.Status)
	}
	for _, row := range outboxRows(t, e.shop, a) {
		if row.SubjectID == subject.ID && row.Status != "withdrawn" {
			t.Fatalf("old recipient reminder = %+v", row)
		}
	}
	for _, row := range outboxRows(t, e.shop, b) {
		if row.SubjectID == subject.ID && row.Status != "queued" {
			t.Fatalf("new recipient reminder = %+v", row)
		}
	}
}

func TestNextHandoverFallsBackToManager(t *testing.T) {
	e := newHandoverEnv(t)
	position := createPosition(t, e.shop, "大工")
	a, _ := e.hire("小李", "002", "li01", "发型师", &position)
	manager, managerToken := e.hire("张店长", "003", "manager", "店长", nil)
	e.clock(managerToken, -time.Hour)
	request, _ := e.req(a, 2*time.Hour)
	if result := e.next(request.ID); result.Action != storeai.HandoverRemind {
		t.Fatalf("first = %+v", result)
	}
	if result := e.next(request.ID); result.Action != storeai.HandoverReassign || result.Request.ToStaffID != manager {
		t.Fatalf("result = %+v", result)
	}
}

func TestNextHandoverFallsBackToOwner(t *testing.T) {
	e := newHandoverEnv(t)
	a, _ := e.hire("小李", "002", "li01", "发型师", nil)
	request, _ := e.req(a, 2*time.Hour)
	if result := e.next(request.ID); result.Action != storeai.HandoverRemind {
		t.Fatalf("first = %+v", result)
	}
	if result := e.next(request.ID); result.Action != storeai.HandoverReassign || result.Request.ToStaffID != e.shop.Res.OwnerID {
		t.Fatalf("result = %+v", result)
	}
}

func TestNextHandoverNearDueGoesToManager(t *testing.T) {
	e := newHandoverEnv(t)
	a, _ := e.hire("小李", "002", "li01", "发型师", nil)
	manager, managerToken := e.hire("张店长", "003", "manager", "店长", nil)
	e.clock(managerToken, -time.Hour)
	request, _ := e.req(a, 10*time.Minute)
	result := e.next(request.ID)
	if result.Action != storeai.HandoverReassign || result.Request.ToStaffID != manager {
		t.Fatalf("result = %+v", result)
	}
	if result.NextFollowUp == nil || !result.NextFollowUp.Equal(e.now.Add(10*time.Minute)) {
		t.Fatalf("next = %v, want due %v", result.NextFollowUp, e.now.Add(10*time.Minute))
	}
}

func TestNextHandoverManagerRecipientReminds(t *testing.T) {
	e := newHandoverEnv(t)
	manager, _ := e.hire("张店长", "002", "manager", "店长", nil)
	request, _ := e.req(manager, 10*time.Minute)
	if result := e.next(request.ID); result.Action != storeai.HandoverRemind || result.Request.ID != request.ID || result.Request.Attempt != 1 {
		t.Fatalf("result = %+v", result)
	}
}

func TestNextHandoverNoFollowUpAfterDue(t *testing.T) {
	e := newHandoverEnv(t)
	a, _ := e.hire("小李", "002", "li01", "发型师", nil)
	request, _ := e.req(a, -time.Minute)
	if result := e.next(request.ID); result.NextFollowUp != nil {
		t.Fatalf("next = %v", result.NextFollowUp)
	}
}

func TestNextHandoverUsesNewRemindSetting(t *testing.T) {
	e := newHandoverEnv(t)
	a, _ := e.hire("小李", "002", "li01", "发型师", nil)
	e.set(settings.KeyAIHandoverRemindMinutes, 45)
	request, _ := e.req(a, 3*time.Hour)
	if result := e.next(request.ID); result.NextFollowUp == nil || !result.NextFollowUp.Equal(e.now.Add(45*time.Minute)) {
		t.Fatalf("next = %v", result.NextFollowUp)
	}
}

func TestNextHandoverUsesNewMarginSetting(t *testing.T) {
	e := newHandoverEnv(t)
	a, _ := e.hire("小李", "002", "li01", "发型师", nil)
	e.set(settings.KeyAIHandoverManagerMarginMinutes, 20)
	request, _ := e.req(a, 18*time.Minute)
	result := e.next(request.ID)
	if result.Action != storeai.HandoverReassign || result.Request.ToStaffID != e.shop.Res.OwnerID {
		t.Fatalf("result = %+v", result)
	}
	if result.NextFollowUp == nil || !result.NextFollowUp.Equal(e.now.Add(18*time.Minute)) {
		t.Fatalf("next = %v, want due %v", result.NextFollowUp, e.now.Add(18*time.Minute))
	}
}

func TestNextHandoverNextFollowUpTakesEarlierEdge(t *testing.T) {
	e := newHandoverEnv(t)
	a, _ := e.hire("小李", "002", "li01", "发型师", nil)
	request, _ := e.req(a, 40*time.Minute)
	if result := e.next(request.ID); result.NextFollowUp == nil || !result.NextFollowUp.Equal(e.now.Add(25*time.Minute)) {
		t.Fatalf("next = %v", result.NextFollowUp)
	}
}

func TestNextHandoverSkipsClockedOutSamePosition(t *testing.T) {
	e := newHandoverEnv(t)
	position := createPosition(t, e.shop, "大工")
	a, _ := e.hire("小李", "002", "li01", "发型师", &position)
	b, bToken := e.hire("小王", "003", "wang01", "发型师", &position)
	c, cToken := e.hire("小赵", "004", "zhao01", "发型师", &position)
	e.clock(bToken, -2*time.Hour)
	e.clock(bToken, -time.Hour)
	e.clock(cToken, -30*time.Minute)
	request, _ := e.req(a, 2*time.Hour)
	if result := e.next(request.ID); result.Action != storeai.HandoverRemind {
		t.Fatalf("first = %+v", result)
	}
	if result := e.next(request.ID); result.Action != storeai.HandoverReassign || result.Request.ToStaffID != c {
		t.Fatalf("result = %+v, want %s not %s", result, c, b)
	}
}

func TestNextHandoverInactiveOriginalGoesToOwner(t *testing.T) {
	e := newHandoverEnv(t)
	manager, _ := e.hire("张店长", "002", "manager", "店长", nil)
	request, _ := e.req(manager)
	e.shop.Call(t, e.shop.Owner, "deactivate_staff", map[string]any{"staff_id": manager}, 200)
	if result := e.next(request.ID); result.Action != storeai.HandoverReassign || result.Request.ToStaffID != e.shop.Res.OwnerID {
		t.Fatalf("result = %+v", result)
	}
}

func TestNextHandoverExcludesPreviousSamePositionRecipients(t *testing.T) {
	e := newHandoverEnv(t)
	position := createPosition(t, e.shop, "大工")
	a, aToken := e.hire("小李", "002", "li01", "发型师", &position)
	b, bToken := e.hire("小王", "003", "wang01", "发型师", &position)
	e.clock(aToken, -2*time.Hour)
	e.clock(bToken, -time.Hour)
	request, _ := e.req(a, 2*time.Hour)
	if result := e.next(request.ID); result.Action != storeai.HandoverRemind {
		t.Fatalf("remind A = %+v", result)
	}
	toB := e.next(request.ID)
	if toB.Action != storeai.HandoverReassign || toB.Request.ToStaffID != b {
		t.Fatalf("reassign B = %+v", toB)
	}
	if result := e.next(toB.Request.ID); result.Action != storeai.HandoverRemind || result.Request.ID != toB.Request.ID {
		t.Fatalf("remind B = %+v", result)
	}
	if result := e.next(toB.Request.ID); result.Action != storeai.HandoverReassign || result.Request.ToStaffID != e.shop.Res.OwnerID {
		t.Fatalf("to owner = %+v", result)
	}
}

func TestNextHandoverStopsAtMaxRemindersWithoutDue(t *testing.T) {
	e := newHandoverEnv(t)
	manager, _ := e.hire("张店长", "002", "manager", "店长", nil)
	request, _ := e.req(manager)
	for attempt := 1; attempt <= 3; attempt++ {
		result := e.next(request.ID)
		if result.Action != storeai.HandoverRemind || result.Request.Attempt != int16(attempt) || result.NextFollowUp == nil {
			t.Fatalf("attempt %d: result = %+v", attempt, result)
		}
	}
	inbox := staffInbox(t, e.shop, manager)
	before := len(allEvents(t, e.shop, inbox.ID))
	result := e.next(request.ID)
	if result.Action != storeai.HandoverNone || result.NextFollowUp != nil || result.Request.Attempt != 3 || result.Request.Status != "open" {
		t.Fatalf("at cap: result = %+v", result)
	}
	if after := len(allEvents(t, e.shop, inbox.ID)); after != before {
		t.Fatalf("events changed at cap: %d -> %d", before, after)
	}
}

func TestNextHandoverMaxRemindersSettingTakesEffect(t *testing.T) {
	e := newHandoverEnv(t)
	e.set(settings.KeyAIHandoverMaxReminders, 1)
	request, _ := e.req(e.shop.Res.OwnerID)
	if first := e.next(request.ID); first.Action != storeai.HandoverRemind || first.Request.Attempt != 1 {
		t.Fatalf("first = %+v", first)
	}
	if second := e.next(request.ID); second.Action != storeai.HandoverNone || second.NextFollowUp != nil || second.Request.Attempt != 1 {
		t.Fatalf("second = %+v", second)
	}
}

func TestNextHandoverMaxRemindersIgnoresRequestWithDue(t *testing.T) {
	e := newHandoverEnv(t)
	manager, _ := e.hire("张店长", "002", "manager", "店长", nil)
	e.set(settings.KeyAIHandoverMaxReminders, 1)
	request, _ := e.req(manager, 5*time.Hour)
	for attempt := 1; attempt <= 3; attempt++ {
		if result := e.next(request.ID); result.Action != storeai.HandoverRemind || result.Request.Attempt != int16(attempt) || result.NextFollowUp == nil {
			t.Fatalf("attempt %d: result = %+v", attempt, result)
		}
	}
}

func TestNextHandoverMaxRemindersStillReassignsSamePosition(t *testing.T) {
	e := newHandoverEnv(t)
	position := createPosition(t, e.shop, "大工")
	a, aToken := e.hire("小李", "002", "li01", "发型师", &position)
	b, bToken := e.hire("小王", "003", "wang01", "发型师", &position)
	e.set(settings.KeyAIHandoverMaxReminders, 1)
	e.clock(aToken, -time.Hour)
	e.clock(bToken, -2*time.Hour)
	request, _ := e.req(a)
	if result := e.next(request.ID); result.Action != storeai.HandoverRemind {
		t.Fatalf("first = %+v", result)
	}
	if result := e.next(request.ID); result.Action != storeai.HandoverReassign || result.Request.ToStaffID != b || result.NextFollowUp == nil {
		t.Fatalf("second = %+v", result)
	}
}

func TestNextHandoverMaxRemindersStillReassignsInactiveRecipient(t *testing.T) {
	e := newHandoverEnv(t)
	a, _ := e.hire("小李", "002", "li01", "发型师", nil)
	manager, managerToken := e.hire("张店长", "003", "manager", "店长", nil)
	e.set(settings.KeyAIHandoverMaxReminders, 1)
	e.clock(managerToken, -time.Hour)
	request, _ := e.req(a)
	if result := e.next(request.ID); result.Action != storeai.HandoverRemind || result.Request.Attempt != 1 {
		t.Fatalf("first = %+v", result)
	}
	e.shop.Call(t, e.shop.Owner, "deactivate_staff", map[string]any{"staff_id": a}, 200)
	if result := e.next(request.ID); result.Action != storeai.HandoverReassign || result.Request.ToStaffID != manager {
		t.Fatalf("second = %+v", result)
	}
}
