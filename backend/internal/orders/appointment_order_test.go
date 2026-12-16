package orders_test

import (
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func arrivalAppointment(t *testing.T, s *fixture, customer any) map[string]any {
	t.Helper()
	start := time.Date(2026, 10, 2, 15, 0, 0, 0, settings.Location).Format(time.RFC3339)
	return s.call("create_appointment", map[string]any{
		"staff_id": s.employee, "customer_id": customer,
		"items":     []any{map[string]any{"item_id": s.item}},
		"starts_at": start,
	}, 200)
}

func TestOpenAppointmentOrderAtomicallyCompletesAppointment(t *testing.T) {
	s := open(t)
	s.SetNow(dayAt("2026-10-01"))
	appt := arrivalAppointment(t, s, s.customer)
	order := s.call("open_appointment_order", orders.OpenAppointmentOrderInput{
		AppointmentID: id(appt["id"]), CustomerID: s.customer, Gender: "female", Designated: true,
		Items: []orders.OrderItemInput{s.line(1, 2, 3)},
	}, 200)
	if order["status"] != "open" || order["opened_by"] != s.Res.OwnerID.String() {
		t.Fatal(order)
	}
	linked := s.call("get_appointment", map[string]any{"id": appt["id"]}, 200)
	if linked["status"] != "completed" || linked["order_id"] != order["id"] {
		t.Fatal("arrival order did not complete and link the appointment", linked)
	}
	events := linked["events"].([]any)
	if len(events) == 0 || events[len(events)-1].(map[string]any)["kind"] != "complete" {
		t.Fatal(events)
	}
}

func TestOpenAppointmentOrderRollsBackWhenAppointmentRefused(t *testing.T) {
	s := open(t)
	s.SetNow(dayAt("2026-10-01"))
	other := s.call("create_customer", map[string]any{"name": "别人的顾客", "phone": "13900139999"}, 200)["customer"].(map[string]any)
	appt := arrivalAppointment(t, s, other["id"])
	before := s.snapshot()
	r := s.HTTPWithToken(t, s.Owner, "open_appointment_order", orders.OpenAppointmentOrderInput{
		AppointmentID: id(appt["id"]), CustomerID: s.customer, Gender: "female", Designated: true,
		Items: []orders.OrderItemInput{s.line(1, 2, 3)},
	})
	if r.Status != 409 || r.Detail() != "只能关联同一顾客的单" {
		t.Fatal(r)
	}
	if before != s.snapshot() {
		t.Fatal("a refused arrival must not leave an order or its audit behind")
	}
	unchanged := s.call("get_appointment", map[string]any{"id": appt["id"]}, 200)
	if unchanged["status"] != "confirmed" || unchanged["order_id"] != nil {
		t.Fatal(unchanged)
	}
}

// 到店开单同时要求开单权限和预约权限；预约权限限制为本人时，不能用别人的预约把单开出来。
func TestOpenAppointmentOrderKeepsBookingScopeAndPermissions(t *testing.T) {
	s := open(t)
	s.SetNow(dayAt("2026-10-01"))
	role := s.call("create_role", map[string]any{"name": "到店开单本人", "permissions": []any{
		map[string]any{"permission": "order.create"},
		map[string]any{"permission": "booking.manage", "scope": "self"},
		map[string]any{"permission": "customer.view", "scope": "store"},
	}}, 200)
	_, token := s.Hire("到店开单员", "098", "arrival-self", id(role["id"]))
	appt := arrivalAppointment(t, s, s.customer)
	before := s.snapshot()
	caller := s.MustCaller(token)
	r := s.HTTP(t, &caller, "open_appointment_order", orders.OpenAppointmentOrderInput{
		AppointmentID: id(appt["id"]), CustomerID: s.customer, Gender: "female", Designated: true,
		Items: []orders.OrderItemInput{s.line(1, 2, 3)},
	})
	if r.Status != 404 || r.Detail() != "not found" || before != s.snapshot() {
		t.Fatal("another staff member's appointment must stay out of self scope", r)
	}

	dailyRole := s.call("create_role", map[string]any{"name": "只有预约", "permissions": []any{map[string]any{"permission": "booking.manage"}}}, 200)
	_, dailyToken := s.Hire("只有预约员工", "099", "arrival-no-order-create", id(dailyRole["id"]))
	dailyCaller := s.MustCaller(dailyToken)
	r = s.HTTP(t, &dailyCaller, "open_appointment_order", orders.OpenAppointmentOrderInput{
		AppointmentID: id(appt["id"]), CustomerID: s.customer, Gender: "female", Designated: true,
		Items: []orders.OrderItemInput{s.line(1, 2, 3)},
	})
	if r.Status != 403 || r.Detail() != "permission denied" {
		t.Fatal("missing order.create must be refused", r)
	}
}
