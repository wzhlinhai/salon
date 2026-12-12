package booking_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestListAppointmentsWalkIns(t *testing.T) {
	s := openBooking(t)
	item := s.positionedItem("主做烫发", 60)
	s.SetNow(s.at(0, "14:00"))
	order := s.walkinOrder(s.customer, s.staff, item)
	otherOrder := s.walkinOrder(s.customer, s.other, item)
	day := settings.Date(s.Now()).Format(settings.DateLayout)
	next := settings.Date(s.Now()).AddDate(0, 0, 1).Format(settings.DateLayout)
	owner := s.MustCaller(s.Owner)
	for _, ch := range s.Channels() {
		list := ch.Call(t, owner, "list_appointments", map[string]any{"from": day, "to": day})
		if list.Status != 200 {
			t.Fatal(ch.Name, list)
		}
		walkIns := list.Body["walk_ins"].([]any)
		if len(walkIns) != 2 {
			t.Fatalf("%s walk_ins = %v", ch.Name, walkIns)
		}
		byOrder := map[string]map[string]any{}
		for _, raw := range walkIns {
			row := raw.(map[string]any)
			byOrder[row["order_id"].(string)] = row
			for _, key := range []string{"customer_id", "order"} {
				if _, ok := row[key]; ok {
					t.Fatalf("%s walk-in leaked order data: %v", ch.Name, row)
				}
			}
		}
		own := byOrder[order["id"].(string)]
		if own == nil || own["staff"].(map[string]any)["id"] != s.staff.String() || own["starts_at"] != s.at(0, "14:00").Format("2006-01-02T15:04:05+08:00") || own["ends_at"] != s.at(0, "15:00").Format("2006-01-02T15:04:05+08:00") {
			t.Fatalf("%s own walk-in = %v", ch.Name, own)
		}
		if byOrder[otherOrder["id"].(string)] == nil {
			t.Fatalf("%s other walk-in missing: %v", ch.Name, byOrder)
		}

		filtered := ch.Call(t, owner, "list_appointments", map[string]any{"from": day, "to": day, "staff_id": s.staff})
		if filtered.Status != 200 || len(filtered.Body["walk_ins"].([]any)) != 1 || filtered.Body["walk_ins"].([]any)[0].(map[string]any)["staff"].(map[string]any)["id"] != s.staff.String() {
			t.Fatalf("%s staff filter = %v", ch.Name, filtered)
		}
		excluded := ch.Call(t, owner, "list_appointments", map[string]any{"from": next, "to": next})
		if excluded.Status != 200 || len(excluded.Body["walk_ins"].([]any)) != 0 {
			t.Fatalf("%s range exclusion = %v", ch.Name, excluded)
		}
	}

	stylist := s.MustCaller(s.MustLogin("stylist-a", "password-stylist-a"))
	for _, ch := range s.Channels() {
		r := ch.Call(t, stylist, "list_appointments", map[string]any{"from": day, "to": day})
		if r.Status != 200 {
			t.Fatal(ch.Name, r)
		}
		scoped := r.Body["walk_ins"].([]any)
		if len(scoped) != 1 || scoped[0].(map[string]any)["staff"].(map[string]any)["id"] != s.staff.String() {
			t.Fatalf("%s self scope = %v", ch.Name, scoped)
		}
	}
}

func TestWalkinListQueryCount(t *testing.T) {
	s := openBooking(t)
	item := s.positionedItem("主做烫发", 60)
	s.SetNow(s.at(0, "14:00"))
	s.walkinOrder(s.customer, s.staff, item)
	day := settings.Date(s.Now()).Format(settings.DateLayout)

	counter := &queryCounter{}
	pool := countingPool(t, s.Pool, counter)
	app := optest.New(t, pool)
	app.SetNow(s.Now())
	owner := s.MustCaller(s.Owner)
	count := func(ch optest.Channel, want int) int64 {
		counter.all.Store(0)
		r := ch.Call(t, owner, "list_appointments", map[string]any{"from": day, "to": day})
		if r.Status != 200 || len(r.Body["walk_ins"].([]any)) != want {
			t.Fatalf("%s walk_ins = %v", ch.Name, r)
		}
		return counter.all.Load()
	}
	one := map[string]int64{}
	for _, ch := range app.Channels() {
		one[ch.Name] = count(ch, 1)
		if one[ch.Name] == 0 {
			t.Fatalf("%s baseline query count is zero", ch.Name)
		}
	}
	for range 4 {
		s.walkinOrder(s.customer, s.staff, item)
	}
	for _, ch := range app.Channels() {
		if many := count(ch, 5); one[ch.Name] != many {
			t.Fatalf("%s query count grew with open orders: %d vs %d", ch.Name, one[ch.Name], many)
		}
	}
}

func TestListAppointmentsOthersRange(t *testing.T) {
	s := openBooking(t)
	day := settings.Date(s.Now()).Format(settings.DateLayout)
	stylist := s.MustCaller(s.MustLogin("stylist-a", "password-stylist-a"))
	for _, ch := range s.Channels() {
		denied := ch.Call(t, stylist, "list_appointments", map[string]any{"from": day, "to": day, "staff_id": s.other})
		// booking 把规则错误包成工具参数错误（HTTP 422），消息原样带出。
		if denied.Status != 422 || !strings.Contains(denied.Detail(), "只能查看自己的记录") {
			t.Fatal(ch.Name, denied)
		}
		own := ch.Call(t, stylist, "list_appointments", map[string]any{"from": day, "to": day, "staff_id": s.staff})
		if own.Status != 200 {
			t.Fatal(ch.Name, own)
		}
	}
}

func TestListAppointmentsWalkInCustomer(t *testing.T) {
	s := openBooking(t)
	item := s.positionedItem("主做烫发", 60)
	s.SetNow(s.at(0, "14:00"))
	known := s.walkinOrder(s.customer, s.staff, item)
	anonymous := id(s.call("create_customer", map[string]any{}, 200)["customer"].(map[string]any)["id"])
	unknown := s.walkinOrder(anonymous, s.other, item)
	day := settings.Date(s.Now()).Format(settings.DateLayout)
	byOrder := func(caller ops.Caller, ch optest.Channel) map[string]map[string]any {
		t.Helper()
		r := ch.Call(t, caller, "list_appointments", map[string]any{"from": day, "to": day})
		if r.Status != 200 {
			t.Fatal(ch.Name, r)
		}
		out := map[string]map[string]any{}
		for _, raw := range r.Body["walk_ins"].([]any) {
			row := raw.(map[string]any)
			out[row["order_id"].(string)] = row
		}
		return out
	}

	owner := s.MustCaller(s.Owner)
	for _, ch := range s.Channels() {
		rows := byOrder(owner, ch)
		customer, _ := rows[known["id"].(string)]["customer"].(map[string]any)
		if customer == nil || customer["id"] != s.customer.String() || customer["name"] != "顾客甲" || customer["phone"] == nil {
			t.Fatalf("%s known walk-in customer = %v", ch.Name, rows[known["id"].(string)])
		}
		row, ok := rows[unknown["id"].(string)]
		if !ok || row["customer"] != nil {
			t.Fatalf("%s anonymous walk-in must have null customer: %v", ch.Name, row)
		}
	}

	scoped := s.MustCaller(s.MustLogin("stylist-a", "password-stylist-a"))
	scoped.Permissions = map[ops.Permission]ops.Grant{perm.BookingManage: {}, perm.CustomerView: {Scope: ops.ScopeSelf}}
	for _, ch := range s.Channels() {
		got := byOrder(scoped, ch)[known["id"].(string)]["customer"].(map[string]any)
		if got["id"] != s.customer.String() || got["name"] != nil || got["phone"] != nil {
			t.Fatalf("%s out-of-scope customer must keep only the id: %v", ch.Name, got)
		}
	}

	s.call("assign_customer_responsible", map[string]any{"customer_ids": []uuid.UUID{s.customer}, "staff_id": s.staff}, 200)
	for _, ch := range s.Channels() {
		got := byOrder(scoped, ch)[known["id"].(string)]["customer"].(map[string]any)
		phone, _ := got["phone"].(string)
		if got["name"] != "顾客甲" || got["phone_masked"] != true || phone == "13800000001" || phone == "" {
			t.Fatalf("%s in-scope customer must be named with masked phone: %v", ch.Name, got)
		}
	}
}

// 首页时间线在服务中的那一行写「会晚 N 分（15:00 某某）」：挂单占用带上和它撞的预约、私约占位。
func TestListAppointmentsWalkInConflicts(t *testing.T) {
	s := openBooking(t)
	item := s.positionedItem("主做烫发", 60)
	other := id(s.call("create_customer", map[string]any{"name": "顾客乙", "phone": "13800000002"}, 200)["customer"].(map[string]any)["id"])
	s.SetNow(s.at(0, "14:00"))
	clash := id(s.booked(map[string]any{"customer_id": other, "staff_id": s.staff, "starts_at": s.at(0, "14:45"), "ends_at": s.at(0, "14:50")})["id"])
	hold := id(s.bookedBlock(s.staff, s.at(0, "14:50"), s.at(0, "15:00"))["id"])
	s.booked(map[string]any{"customer_id": other, "staff_id": s.staff, "starts_at": s.at(0, "15:00")})
	s.booked(map[string]any{"customer_id": other, "staff_id": s.other, "starts_at": s.at(0, "14:30")})
	own := s.walkinOrder(s.customer, s.staff, item)
	free := s.walkinOrder(s.customer, s.other, s.positionedItem("洗吹", 15))
	day := settings.Date(s.Now()).Format(settings.DateLayout)
	for _, ch := range s.Channels() {
		r := ch.Call(t, s.MustCaller(s.Owner), "list_appointments", map[string]any{"from": day, "to": day})
		if r.Status != 200 {
			t.Fatal(ch.Name, r)
		}
		byOrder := map[string]map[string]any{}
		for _, raw := range r.Body["walk_ins"].([]any) {
			row := raw.(map[string]any)
			byOrder[row["order_id"].(string)] = row
		}
		got := byOrder[own["id"].(string)]["conflicts"].([]any)
		if len(got) != 2 {
			t.Fatalf("%s conflicts = %v", ch.Name, got)
		}
		first, second := got[0].(map[string]any), got[1].(map[string]any)
		if first["appointment_id"] != clash.String() || first["kind"] != "appointment" || first["starts_at"] != s.at(0, "14:45").Format(time.RFC3339) {
			t.Fatalf("%s first conflict = %v", ch.Name, first)
		}
		if second["appointment_id"] != hold.String() || second["kind"] != "block" || second["starts_at"] != s.at(0, "14:50").Format(time.RFC3339) {
			t.Fatalf("%s second conflict = %v", ch.Name, second)
		}
		if none := byOrder[free["id"].(string)]["conflicts"].([]any); len(none) != 0 {
			t.Fatalf("%s the 14:00–14:15 order ends before the 14:30 booking starts: %v", ch.Name, none)
		}
	}
}

// 中途加的项目晚于前一段结束时，同一张单同一个人分成两段占用、首页画两行：撞单只挂在真撞上的那一段上，
// 否则另一行会拿自己那段的结束时间算出错的「会晚 N 分」。
func TestListAppointmentsWalkInConflictsPerSegment(t *testing.T) {
	s := openBooking(t)
	wash := s.positionedItem("洗吹", 30)
	perm := s.positionedItem("烫发", 60)
	s.SetNow(s.at(0, "14:00"))
	hold := id(s.bookedBlock(s.staff, s.at(0, "15:30"), s.at(0, "15:40"))["id"])
	order := s.call("open_order", map[string]any{
		"customer_id": s.customer, "gender": "female", "designated": true,
		"items": []any{
			map[string]any{"item_id": wash, "staff": []any{map[string]any{"slot": 1, "staff_id": s.staff}}},
			map[string]any{"item_id": perm, "staff": []any{map[string]any{"slot": 1, "staff_id": s.staff}}},
		},
	}, 200)
	s.fixWalkinOrder(order, s.Now())
	if _, err := s.Pool.Exec(context.Background(), "UPDATE order_items SET added_at=$1 WHERE order_id=$2 AND item_id=$3", s.at(0, "14:45"), order["id"], perm); err != nil {
		t.Fatal(err)
	}
	day := settings.Date(s.Now()).Format(settings.DateLayout)
	for _, ch := range s.Channels() {
		r := ch.Call(t, s.MustCaller(s.Owner), "list_appointments", map[string]any{"from": day, "to": day})
		if r.Status != 200 {
			t.Fatal(ch.Name, r)
		}
		byEnd := map[string][]any{}
		for _, raw := range r.Body["walk_ins"].([]any) {
			row := raw.(map[string]any)
			if row["order_id"] == order["id"] {
				byEnd[row["ends_at"].(string)] = row["conflicts"].([]any)
			}
		}
		first, second := byEnd[s.at(0, "14:30").Format(time.RFC3339)], byEnd[s.at(0, "15:45").Format(time.RFC3339)]
		if first == nil || len(first) != 0 {
			t.Fatalf("%s first segment must not carry the later clash: %v", ch.Name, byEnd)
		}
		if len(second) != 1 || second[0].(map[string]any)["appointment_id"] != hold.String() {
			t.Fatalf("%s second segment conflicts = %v", ch.Name, byEnd)
		}
	}
}
