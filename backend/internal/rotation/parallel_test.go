package rotation_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 服务中点客（#479）和结账时单上没有这名员工（#476）的测试。认领比较 orders.opened_at 与轮牌行 serving_since，两者都取注入的 Now；开单辅助函数先把假时钟拨快 1 秒。

func (s *fixture) joinThree() {
	s.t.Helper()
	for _, member := range s.members[:3] {
		s.join(member)
	}
}

// parallelAssign 让正在服务的员工再接一位点客，orderID 为 nil 时不关联单。
func (s *fixture) parallelAssign(staffID uuid.UUID, orderID *uuid.UUID) map[string]any {
	s.t.Helper()
	s.SetNow(s.Now().Add(time.Second)) // 假时钟冻结，往后拨才能区分先后
	in := map[string]any{"queue_id": s.queue, "staff_id": staffID, "designated": true}
	if orderID != nil {
		in["order_id"] = *orderID
	}
	return s.call("assign_turn", in, 200)
}

func (s *fixture) assertTurn(staffID uuid.UUID, status string, position float64, extra float64) {
	s.t.Helper()
	got := s.entry(staffID)
	if got["status"] != status || got["position"] != position || got["serving_extra"] != extra {
		s.t.Fatal(got)
	}
}

func (s *fixture) eventsOf(kind string) []map[string]any {
	s.t.Helper()
	day := settings.Date(s.Now())
	out := []map[string]any{}
	for _, event := range s.events(day, day) {
		if event["kind"] == kind {
			out = append(out, event)
		}
	}
	return out
}

func (s *fixture) stats() map[string]any {
	s.t.Helper()
	day := settingsDate(s).Format(settings.DateLayout)
	return s.call("get_rotation_stats", map[string]any{"from": day, "to": day}, 200)
}

func TestAssignWhileServing(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a := s.members[0]
	s.call("assign_turn", map[string]any{"queue_id": s.queue, "staff_id": a}, 200)
	s.parallelAssign(a, nil)
	s.assertTurn(a, "serving", 1, 1)
	if got := s.entry(a); got["serving_designated"] != false || got["serving_order_id"] != nil {
		t.Fatal(got)
	}
	events := s.eventsOf("assign_parallel")
	if len(events) != 1 || events[0]["designated"] != true || events[0]["from_position"] != float64(1) || events[0]["to_position"] != float64(1) {
		t.Fatal(events)
	}
	s.parallelAssign(a, nil)
	s.assertTurn(a, "serving", 1, 2)
	// 不带员工的自动轮牌不会选到服务中的人。
	view := s.call("assign_turn", map[string]any{"queue_id": s.queue}, 200)
	if !servingStaff(view, s.members[1]) {
		t.Fatal(view)
	}
	s.assertTurn(a, "serving", 1, 2)
	// 带员工但不是点客，服务中仍然拒绝。
	optest.RequireRejected(t, s.HTTPWithToken(t, s.Owner, "assign_turn", map[string]any{"queue_id": s.queue, "staff_id": a, "designated": false}), 409, "员工当前不能接客")
	s.assertTurn(a, "serving", 1, 2)
	// 非 waiting 且非 serving 的状态，点客也不能接。
	s.call("cover_turn", map[string]any{"queue_id": s.queue, "staff_id": s.members[2]}, 200)
	optest.RequireRejected(t, s.HTTPWithToken(t, s.Owner, "assign_turn", map[string]any{"queue_id": s.queue, "staff_id": s.members[2], "designated": true}), 409, "员工当前不能接客")
}

func TestParallelServingCountsAsOneTurn(t *testing.T) {
	for _, tc := range []struct {
		name          string
		parallelFirst bool
	}{{"parallel first", true}, {"rotation first", false}} {
		t.Run(tc.name, func(t *testing.T) {
			s := openRotation(t)
			s.joinThree()
			a := s.members[0]
			s.call("assign_turn", map[string]any{"queue_id": s.queue, "staff_id": a}, 200)
			rotationOrder := s.openFor(a, false, s.item)
			s.parallelAssign(a, nil)
			parallelOrder := s.openFor(a, true, s.item)
			first, second := rotationOrder, parallelOrder
			if tc.parallelFirst {
				first, second = parallelOrder, rotationOrder
			}
			s.pay(first, "100")
			s.assertTurn(a, "serving", 1, 0)
			assertNames(t, s.names(s.today()), []string{"甲", "乙", "丙"})
			if len(s.eventsOf("advance_parallel")) != 1 || len(s.eventsOf("advance_whole")) != 0 {
				t.Fatal(s.events(settings.Date(s.Now()), settings.Date(s.Now())))
			}
			if got := s.eventsOf("advance_parallel")[0]; got["order_id"] != first.String() || got["designated"] != true {
				t.Fatal(got)
			}
			s.pay(second, "100")
			s.assertTurn(a, "waiting", 3, 0)
			assertNames(t, s.names(s.today()), []string{"乙", "丙", "甲"})
			whole := s.eventsOf("advance_whole")
			if len(whole) != 1 || whole[0]["order_id"] != second.String() || whole[0]["designated"] != false {
				t.Fatal(whole)
			}
			// 整段服务点客和轮牌各算一位客。
			stats := s.stats()
			if stats["designated"] != float64(1) || stats["rotation"] != float64(1) || stats["total"] != float64(2) {
				t.Fatal(stats)
			}
		})
	}
}

func TestParallelFirstAssignDesignatedUsesFirstKind(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a := s.members[0]
	s.setSetting("rotation_designated_takes_turn", "no")
	first := s.openFor(a, true, s.item)
	s.assign(a, true, first)
	s.parallelAssign(a, nil)
	second := s.openFor(a, true, s.item)
	s.pay(first, "100")
	s.assertTurn(a, "serving", 1, 0)
	s.pay(second, "100")
	s.assertTurn(a, "waiting", 1, 0)
	if len(s.eventsOf("advance_designated_no_turn")) != 1 {
		t.Fatal(s.events(settings.Date(s.Now()), settings.Date(s.Now())))
	}
}

func TestParallelLinkedOrder(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a := s.members[0]
	first := s.openFor(a, false, s.item)
	s.assign(a, false, first)
	second := s.openFor(a, true, s.item)
	s.parallelAssign(a, &second)
	s.assertTurn(a, "serving", 1, 1)
	if got := s.entry(a); got["serving_order_id"] != first.String() {
		t.Fatal(got)
	}
	// 先结第一张：穿插数减一，关联清空，员工保持服务中。
	s.pay(first, "100")
	s.assertTurn(a, "serving", 1, 0)
	if got := s.entry(a); got["serving_order_id"] != nil {
		t.Fatal(got)
	}
	s.pay(second, "100")
	s.assertTurn(a, "waiting", 3, 0)
	assertNames(t, s.names(s.today()), []string{"乙", "丙", "甲"})
	// 穿插点客的单只能是开着的非补录单。
	closed := s.openFor(s.members[1], false, s.item)
	s.pay(closed, "100")
	s.call("assign_turn", map[string]any{"queue_id": s.queue, "staff_id": s.members[1]}, 200)
	optest.RequireRejected(t, s.HTTPWithToken(t, s.Owner, "assign_turn", map[string]any{"queue_id": s.queue, "staff_id": s.members[1], "designated": true, "order_id": closed}), 409, "只能对未结账未撤单的单接客")
}

func TestParallelLinkedOrderClosesFirst(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a := s.members[0]
	first := s.openFor(a, false, s.item)
	s.assign(a, false, first)
	second := s.openFor(a, true, s.item)
	s.parallelAssign(a, &second)
	s.pay(second, "100")
	s.assertTurn(a, "serving", 1, 0)
	if got := s.entry(a); got["serving_order_id"] != first.String() {
		t.Fatal(got)
	}
	s.pay(first, "100")
	s.assertTurn(a, "waiting", 3, 0)
}

func TestCheckoutReleasesTurnWhenStaffChanged(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a, b, c := s.members[0], s.members[1], s.members[2]
	// 乙先接客（不带单），之后开的单由乙认领。
	s.call("assign_turn", map[string]any{"queue_id": s.queue, "staff_id": b}, 200)
	order := s.openFor(b, false, s.item)
	// 轮牌自动选到甲并关联这张单，但项目记在乙名下。
	view := s.call("assign_turn", map[string]any{"queue_id": s.queue, "order_id": order}, 200)
	if !servingStaff(view, a) {
		t.Fatal(view)
	}
	s.pay(order, "100")
	s.assertTurn(a, "waiting", 1, 0)
	if got := s.entry(a); got["serving_order_id"] != nil || got["serving_designated"] != false {
		t.Fatal(got)
	}
	assertNames(t, s.names(s.today()), []string{"甲", "丙", "乙"})
	released := s.eventsOf("release_on_checkout")
	if len(released) != 1 || released[0]["order_id"] != order.String() || released[0]["staff"].(map[string]any)["id"] != a.String() ||
		released[0]["from_position"] != float64(1) || released[0]["to_position"] != float64(1) {
		t.Fatal(released)
	}
	if got := s.eventsOf("advance_whole"); len(got) != 1 || got[0]["staff"].(map[string]any)["id"] != b.String() {
		t.Fatal(got)
	}
	// 甲不占轮，不进统计；乙算一位。
	stats := s.stats()
	if stats["total"] != float64(1) || stats["rotation"] != float64(1) {
		t.Fatal(stats)
	}
	// 能再接客、能离开轮牌。
	s.call("assign_turn", map[string]any{"queue_id": s.queue, "staff_id": a}, 200)
	s.call("release_turn", map[string]any{"queue_id": s.queue, "staff_id": a}, 200)
	s.call("leave_rotation", map[string]any{"queue_id": s.queue, "staff_id": a}, 200)
	_ = c
}

func TestCheckoutStaffChangedKeepsParallelServing(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a, b := s.members[0], s.members[1]
	order := s.openFor(b, false, s.item)
	s.call("assign_turn", map[string]any{"queue_id": s.queue, "order_id": order}, 200)
	s.parallelAssign(a, nil)
	s.assertTurn(a, "serving", 1, 1)
	s.pay(order, "100")
	s.assertTurn(a, "serving", 1, 1)
	if got := s.entry(a); got["serving_order_id"] != nil {
		t.Fatal(got)
	}
	if len(s.eventsOf("release_on_checkout")) != 0 {
		t.Fatal(s.eventsOf("release_on_checkout"))
	}
}

func TestReleaseClearsParallel(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a := s.members[0]
	s.call("assign_turn", map[string]any{"queue_id": s.queue, "staff_id": a}, 200)
	s.parallelAssign(a, nil)
	var since bool
	if err := s.Pool.QueryRow(context.Background(), "SELECT serving_since IS NOT NULL FROM rotation_turns WHERE staff_id = $1", a).Scan(&since); err != nil || !since {
		t.Fatal(since, err)
	}
	s.call("release_turn", map[string]any{"queue_id": s.queue, "staff_id": a}, 200)
	s.assertTurn(a, "waiting", 1, 0)
	var cleared bool
	var extra int
	if err := s.Pool.QueryRow(context.Background(), "SELECT serving_since IS NULL, serving_extra FROM rotation_turns WHERE staff_id = $1", a).Scan(&cleared, &extra); err != nil || !cleared || extra != 0 {
		t.Fatal(cleared, extra, err)
	}
	// 再次接客重新开始一段服务。
	s.call("assign_turn", map[string]any{"queue_id": s.queue, "staff_id": a}, 200)
	s.assertTurn(a, "serving", 1, 0)
}

func TestParallelRejectsOrderAlreadyServing(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a := s.members[0]
	order := s.openFor(a, false, s.item)
	s.assign(a, false, order)
	before := s.snapshot()
	optest.RequireRejected(t, s.HTTPWithToken(t, s.Owner, "assign_turn", map[string]any{"queue_id": s.queue, "staff_id": a, "designated": true, "order_id": order}), 409, "这张单已经在他手上，不用再点客")
	if s.snapshot() != before {
		t.Fatal("rejected assignment changed data")
	}
	s.assertTurn(a, "serving", 1, 0)
}
