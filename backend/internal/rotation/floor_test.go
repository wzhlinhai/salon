package rotation_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func (s *fixture) floor() map[string]any {
	s.t.Helper()
	return s.call("get_staff_floor", map[string]any{}, 200)
}

func floorStaff(t *testing.T, view map[string]any, staffID uuid.UUID) map[string]any {
	t.Helper()
	for _, raw := range view["staff"].([]any) {
		entry := raw.(map[string]any)
		if entry["staff"].(map[string]any)["id"] == staffID.String() {
			return entry
		}
	}
	t.Fatalf("staff %s missing from %v", staffID, view["staff"])
	return nil
}

func floorQueue(t *testing.T, view map[string]any, queueID uuid.UUID) map[string]any {
	t.Helper()
	for _, raw := range view["queues"].([]any) {
		entry := raw.(map[string]any)
		if entry["id"] == queueID.String() {
			return entry
		}
	}
	t.Fatalf("queue %s missing from %v", queueID, view["queues"])
	return nil
}

func TestStaffFloorShowsPositionOpenOrdersAndNextAppointment(t *testing.T) {
	s := openRotation(t)
	for _, member := range s.members[:3] {
		s.join(member)
	}
	s.call("update_staff", map[string]any{"staff_id": s.members[0], "name": "甲", "number": "100", "position_id": s.position}, 200)
	order := s.openFor(s.members[1], true, s.item)
	customer := s.call("create_customer", map[string]any{"name": "约好的", "phone": "13800000002"}, 200)["customer"].(map[string]any)["id"]
	at := s.Now().Add(3 * time.Hour).Truncate(time.Minute)
	s.call("create_appointment", map[string]any{"customer_id": customer, "staff_id": s.members[2], "starts_at": at, "items": []any{map[string]any{"item_id": s.item}}}, 200)

	view := s.floor()
	first := floorStaff(t, view, s.members[0])
	if first["position_id"] != s.position.String() || first["position_name"] != "大工" || len(first["open_orders"].([]any)) != 0 || first["next_appointment_at"] != nil {
		t.Fatal(first)
	}
	second := floorStaff(t, view, s.members[1])
	serving := second["open_orders"].([]any)
	if len(serving) != 1 {
		t.Fatal(second)
	}
	if got := serving[0].(map[string]any); got["order_id"] != order.String() || got["ends_at"] == nil || got["customer_id"] == nil {
		t.Fatal(got)
	}
	third := floorStaff(t, view, s.members[2])
	if got, err := time.Parse(time.RFC3339, third["next_appointment_at"].(string)); err != nil || !got.Equal(at) {
		t.Fatal(third)
	}
	queue := floorQueue(t, view, s.queue)
	if queue["name"] != "剪发牌" || queue["next_staff_id"] != s.members[0].String() {
		t.Fatal(queue)
	}
	turns := queue["entries"].([]any)
	if len(turns) != 3 || turns[0].(map[string]any)["staff_id"] != s.members[0].String() || turns[1].(map[string]any)["status"] != "waiting" {
		t.Fatal(turns)
	}
}

// 「轮到」和接散客自动取的人是同一个：被预约占住的人不算轮到，有挂单的人照样轮到（这一轮不改轮牌规则）。
func TestStaffFloorNextMatchesAssignTurn(t *testing.T) {
	s := openRotation(t)
	for _, member := range s.members[:3] {
		s.join(member)
	}
	s.call("create_block", map[string]any{"staff_id": s.members[0], "starts_at": s.Now(), "ends_at": s.Now().Add(time.Hour)}, 200)
	s.openFor(s.members[1], true, s.item)
	if got := floorQueue(t, s.floor(), s.queue)["next_staff_id"]; got != s.members[1].String() {
		t.Fatalf("next = %v, want 乙 (甲 is blocked, 乙 only has an open order)", got)
	}
	view := s.call("assign_turn", map[string]any{"queue_id": s.queue}, 200)
	if !servingStaff(view, s.members[1]) {
		t.Fatal(view)
	}
	if got := floorQueue(t, s.floor(), s.queue)["next_staff_id"]; got != s.members[2].String() {
		t.Fatalf("next after assign = %v, want 丙", got)
	}
}

func TestStaffFloorNextSkipsInactiveAndNonMembers(t *testing.T) {
	s := openRotation(t)
	for _, member := range s.members[:3] {
		s.join(member)
	}
	s.setMembers([]uuid.UUID{s.members[1], s.members[2]})
	if got := floorQueue(t, s.floor(), s.queue)["next_staff_id"]; got != s.members[1].String() {
		t.Fatalf("next = %v, want 乙 once 甲 left the queue", got)
	}
	s.call("rest_staff", map[string]any{"queue_id": s.queue, "staff_id": s.members[1], "minutes": 30}, 200)
	s.call("rest_staff", map[string]any{"queue_id": s.queue, "staff_id": s.members[2], "minutes": 30}, 200)
	if got := floorQueue(t, s.floor(), s.queue)["next_staff_id"]; got != nil {
		t.Fatalf("next = %v, want nobody while everyone rests", got)
	}
	s.Advance(31 * time.Minute)
	if got := floorQueue(t, s.floor(), s.queue)["next_staff_id"]; got != s.members[1].String() {
		t.Fatalf("next = %v, want 乙 once the rest is over", got)
	}
	// 停用的人不再列在在岗状态里，也轮不到。
	s.call("deactivate_staff", map[string]any{"staff_id": s.members[1]}, 200)
	floor := s.floor()
	for _, person := range floor["staff"].([]any) {
		if person.(map[string]any)["staff"].(map[string]any)["id"] == s.members[1].String() {
			t.Fatal("deactivated 乙 still listed")
		}
	}
	if got := floorQueue(t, floor, s.queue)["next_staff_id"]; got != s.members[2].String() {
		t.Fatalf("next = %v, want 丙 once 乙 is deactivated", got)
	}
}

func TestStaffFloorIgnoresPastAndCancelledAppointments(t *testing.T) {
	s := openRotation(t)
	s.call("create_block", map[string]any{"staff_id": s.members[0], "starts_at": s.Now(), "ends_at": s.Now().Add(time.Hour)}, 200)
	later := s.call("create_block", map[string]any{"staff_id": s.members[0], "starts_at": s.Now().Add(3 * time.Hour), "ends_at": s.Now().Add(4 * time.Hour)}, 200)
	s.call("cancel_block", map[string]any{"id": later["id"]}, 200)
	tomorrow := s.Now().Add(24 * time.Hour)
	s.call("create_block", map[string]any{"staff_id": s.members[0], "starts_at": tomorrow, "ends_at": tomorrow.Add(time.Hour)}, 200)
	s.Advance(2 * time.Hour)
	if got := floorStaff(t, s.floor(), s.members[0])["next_appointment_at"]; got != nil {
		t.Fatalf("next appointment = %v, want none left today", got)
	}
	now := s.call("create_block", map[string]any{"staff_id": s.members[0], "starts_at": s.Now(), "ends_at": s.Now().Add(30 * time.Minute)}, 200)
	s.Advance(10 * time.Minute)
	if got := floorStaff(t, s.floor(), s.members[0])["next_appointment_at"]; got != now["starts_at"] {
		t.Fatalf("next appointment = %v, want the one under way (%v)", got, now["starts_at"])
	}
}

func TestStaffFloorAccess(t *testing.T) {
	s := openRotation(t)
	s.join(s.members[0])
	_, stylist := s.Hire("发型师", "200", "floor-stylist", s.Role("发型师"))
	if r := s.Call(t, stylist, "get_staff_floor", map[string]any{}, 200); len(r.Body["staff"].([]any)) == 0 {
		t.Fatal(r.Body)
	}
	_, front := s.Hire("前台", "201", "floor-front", s.Role("前台"))
	s.Call(t, front, "get_staff_floor", map[string]any{}, 200)
	_, nobody := s.Hire("无权限", "202", "floor-nobody")
	reject(t, s.HTTPWithToken(t, nobody, "get_staff_floor", map[string]any{}), http.StatusForbidden, "permission denied")
	caller := s.MustCaller(s.Owner)
	for _, tool := range s.Registry.Tools(caller) {
		if tool.Name == "get_staff_floor" {
			t.Fatal("get_staff_floor must not be an AI tool")
		}
	}
	if r := s.AI(t, caller, "get_staff_floor", map[string]any{}); r.Status != http.StatusNotFound {
		t.Fatalf("AI get_staff_floor = %d %v", r.Status, r.Err)
	}
}

// 员工、挂单、预约多了，在岗状态的查询条数不变。
func TestStaffFloorQueryCount(t *testing.T) {
	s := openRotation(t)
	counter := &rotationQueryCounter{}
	config := s.Pool.Config().Copy()
	config.ConnConfig.Tracer = counter
	pool, err := db.NewPoolWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	app := optest.New(t, pool)
	caller := s.MustCaller(s.Owner)
	count := func() int64 {
		app.SetNow(s.Now())
		counter.all.Store(0)
		if r := app.HTTP(t, &caller, "get_staff_floor", map[string]any{}); r.Status != 200 {
			t.Fatal(r)
		}
		return counter.all.Load()
	}
	s.join(s.members[0])
	one := count()
	for _, member := range s.members[1:3] {
		s.join(member)
		s.openFor(member, true, s.item)
		s.call("create_block", map[string]any{"staff_id": member, "starts_at": s.Now().Add(2 * time.Hour), "ends_at": s.Now().Add(3 * time.Hour)}, 200)
	}
	if many := count(); many != one {
		t.Fatalf("get_staff_floor query count grew with staff: %d -> %d", one, many)
	}
	// 多几个在用的队列、各有人上牌，查询数也不涨。
	for i, member := range s.members[3:5] {
		queue := s.call("create_rotation_queue", map[string]any{"name": []string{"二号牌", "三号牌"}[i]}, 200)["id"]
		s.call("set_queue_members", map[string]any{"queue_id": queue, "staff_ids": []any{member}}, 200)
		s.call("join_rotation", map[string]any{"queue_id": queue, "staff_id": member}, 200)
	}
	if many := count(); many != one {
		t.Fatalf("get_staff_floor query count grew with queues: %d -> %d", one, many)
	}
}

// 助理、洗护在挂单的第二个岗位上也算手上有单（挂单占用只算主做的人，在岗状态不一样）。
func TestStaffFloorCountsEveryPositionOnOpenOrders(t *testing.T) {
	s := openRotation(t)
	assistant := s.call("create_position", map[string]any{"name": "助理"}, 200)["id"]
	perm := s.call("create_item", map[string]any{
		"name": "烫发", "price": "300.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil, "level_prices": []any{},
		"positions": []any{map[string]any{"position_id": s.position, "required": true}, map[string]any{"position_id": assistant, "required": true}},
	}, 200)["id"]
	order := s.call("open_order", map[string]any{"gender": "female", "designated": false, "items": []any{map[string]any{
		"item_id": perm, "staff": []any{map[string]any{"slot": 1, "staff_id": s.members[0]}, map[string]any{"slot": 2, "staff_id": s.members[1]}},
	}}}, 200)["id"]
	view := s.floor()
	for _, member := range s.members[:2] {
		got := floorStaff(t, view, member)["open_orders"].([]any)
		if len(got) != 1 || got[0].(map[string]any)["order_id"] != order {
			t.Fatalf("%s open orders = %v", member, got)
		}
	}
	if got := floorStaff(t, view, s.members[2])["open_orders"].([]any); len(got) != 0 {
		t.Fatal(got)
	}
}

// 轮牌视图自带「此刻轮到谁」，和在岗状态、接散客取的是同一人；看以前的日子时为空。
func TestRotationNextMatchesStaffFloor(t *testing.T) {
	s := openRotation(t)
	for _, member := range s.members[:3] {
		s.join(member)
	}
	s.call("create_block", map[string]any{"staff_id": s.members[0], "starts_at": s.Now(), "ends_at": s.Now().Add(time.Hour)}, 200)
	rotation := func(args map[string]any) map[string]any {
		t.Helper()
		var body map[string]any
		for _, ch := range s.Channels() {
			r := ch.Call(t, s.MustCaller(s.Owner), "get_rotation", args)
			if r.Status != 200 {
				t.Fatal(ch.Name, r)
			}
			if body != nil && r.Body["next_staff_id"] != body["next_staff_id"] {
				t.Fatalf("%s next = %v, other channel %v", ch.Name, r.Body["next_staff_id"], body["next_staff_id"])
			}
			body = r.Body
		}
		return body
	}
	view := rotation(map[string]any{"queue_id": s.queue})
	if view["next_staff_id"] != s.members[1].String() || floorQueue(t, s.floor(), s.queue)["next_staff_id"] != view["next_staff_id"] {
		t.Fatalf("next = %v, want 乙 (甲 is booked)", view["next_staff_id"])
	}
	// 写操作返回的视图也带着新的轮到谁。
	after := s.call("assign_turn", map[string]any{"queue_id": s.queue}, 200)
	if after["next_staff_id"] != s.members[2].String() {
		t.Fatalf("next after assign = %v, want 丙", after["next_staff_id"])
	}
	today := rotation(map[string]any{"queue_id": s.queue, "date": view["business_date"]})
	if today["next_staff_id"] != s.members[2].String() {
		t.Fatalf("today by date: next = %v", today["next_staff_id"])
	}
	// 停用的队列接不了散客，也就没有轮到谁。
	s.call("update_rotation_queue", map[string]any{"id": s.queue, "active": false}, 200)
	if got := rotation(map[string]any{"queue_id": s.queue})["next_staff_id"]; got != nil {
		t.Fatalf("inactive queue: next = %v, want none", got)
	}
	s.call("update_rotation_queue", map[string]any{"id": s.queue, "active": true}, 200)
	s.Advance(26 * time.Hour)
	past := rotation(map[string]any{"queue_id": s.queue, "date": view["business_date"]})
	if past["next_staff_id"] != nil {
		t.Fatalf("past day: next = %v, want none", past["next_staff_id"])
	}
}

// 停用的队列不列在在岗状态里。
func TestStaffFloorSkipsInactiveQueues(t *testing.T) {
	s := openRotation(t)
	s.join(s.members[0])
	s.call("update_rotation_queue", map[string]any{"id": s.queue, "active": false}, 200)
	for _, raw := range s.floor()["queues"].([]any) {
		if raw.(map[string]any)["id"] == s.queue.String() {
			t.Fatal("inactive queue still listed")
		}
	}
}
