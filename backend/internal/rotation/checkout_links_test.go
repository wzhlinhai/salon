package rotation_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func (s *fixture) openCustomerTurn(customer, worker uuid.UUID, designated bool) uuid.UUID {
	s.t.Helper()
	s.Advance(time.Second)
	order := s.call("open_order", map[string]any{
		"customer_id": customer, "gender": "female", "designated": designated,
		"items": []any{map[string]any{"item_id": s.item, "staff": []any{map[string]any{"slot": 1, "staff_id": worker}}}},
	}, 200)
	return id(order["id"])
}

func (s *fixture) mergeTurns(kept, absorbed uuid.UUID) {
	s.t.Helper()
	s.call("merge_orders", map[string]any{"order_id": kept, "merged_order_ids": []uuid.UUID{absorbed}}, 200)
}

func TestCheckoutMergedRotationOrders(t *testing.T) {
	for _, tc := range []struct {
		name               string
		reverse, sameStaff bool
	}{
		{"keep first", false, false}, {"keep second", true, false}, {"same staff keep first", false, true}, {"same staff keep second", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openRotation(t)
			s.joinThree()
			a, b := s.members[0], s.members[1]
			if tc.sameStaff {
				b = a
			}
			customer := id(s.call("create_customer", map[string]any{"name": "合并挂单"}, 200)["customer"].(map[string]any)["id"])
			one := s.openCustomerTurn(customer, a, false)
			s.assign(a, false, one)
			two := s.openCustomerTurn(customer, b, tc.sameStaff)
			s.assign(b, tc.sameStaff, two)
			if tc.reverse {
				one, two = two, one
			}
			s.mergeTurns(one, two)
			for _, member := range []uuid.UUID{a, b} {
				if got := s.entry(member); got["serving_order_id"] != one.String() || got["serving_extra"] != float64(0) || got["status"] != "serving" {
					t.Fatalf("合并时未改挂保留单: %v", got)
				}
			}
			s.pay(one, "200")
			want := 2
			if tc.sameStaff {
				want = 1
			}
			if got := s.eventsOf("advance_whole"); len(got) != want {
				t.Fatal(got)
			}
			for _, member := range []uuid.UUID{a, b} {
				if got := s.entry(member); got["status"] != "waiting" || got["serving_order_id"] != nil || got["serving_extra"] != float64(0) {
					t.Fatal(got)
				}
			}
		})
	}
}

func TestParallelOrderReassignment(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		changeMain, mainFirst bool
	}{
		{"main changed paid first", true, true}, {"main changed paid last", true, false}, {"parallel changed paid first", false, false}, {"parallel changed paid last", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openRotation(t)
			s.joinThree()
			a, b := s.members[0], s.members[1]
			main := s.openFor(a, false, s.item)
			s.assign(a, false, main)
			extra := s.openFor(a, true, s.item)
			s.parallelAssign(a, &extra)
			changed := extra
			if tc.changeMain {
				changed = main
			}
			item := s.call("get_order", map[string]any{"id": changed}, 200)["items"].([]any)[0].(map[string]any)
			s.call("set_order_item_staff", map[string]any{"order_id": changed, "order_item_id": item["id"], "staff": []any{map[string]any{"slot": 1, "staff_id": b}}}, 200)
			first, second := main, extra
			if !tc.mainFirst {
				first, second = second, first
			}
			s.pay(first, "100")
			if got := s.entry(a); got["status"] != "serving" || got["serving_extra"] != float64(0) {
				t.Fatal(got)
			}
			s.pay(second, "100")
			if removed := s.eventsOf("release_on_checkout"); len(removed) != 1 || removed[0]["order_id"] != changed.String() {
				t.Errorf("轮次明细应只抵掉换人的单: %v", removed)
			}
			if got := s.entry(a); got["status"] != "waiting" || got["serving_order_id"] != nil || got["serving_extra"] != float64(0) {
				t.Fatal(got)
			}
			// 换走的是主单，甲只做了点客；换走的是穿插单，甲只做了轮牌客。
			// 不应因为最后付钱的恰好是改派单，就把前面实际做的一单漏掉或记成另一类。
			wantDesignated := float64(0)
			if tc.changeMain {
				wantDesignated = 1
			}
			if got := s.stats(); got["total"] != float64(1) || got["designated"] != wantDesignated {
				t.Errorf("错记服务类型: %v", got)
			}
			if got := s.entry(a); got["position"] != float64(3) {
				t.Errorf("整段实际做了一单，应只推进一次：%v", got)
			}

			s.call("assign_turn", map[string]any{"queue_id": s.queue, "staff_id": a}, 200)
		})
	}
}

func TestExplicitParallelOrderIdentity(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a := s.members[0]
	earlier := s.openFor(a, true, s.item)
	main := s.openFor(a, false, s.item)
	s.assign(a, false, main)
	s.parallelAssign(a, &earlier)
	duplicate := map[string]any{"queue_id": s.queue, "staff_id": a, "designated": true, "order_id": earlier}
	optest.RequireRejected(t, s.HTTPWithToken(t, s.Owner, "assign_turn", duplicate), 409, "这张单已经在他手上，不用再点客")
	if len(s.eventsOf("assign_parallel")) != 1 {
		t.Fatal("重复点客写入了事件")
	}
	s.assertTurn(a, "serving", 1, 1)
	unrelated := s.openFor(a, false, s.item)
	s.pay(unrelated, "100")
	s.assertTurn(a, "serving", 1, 1)
	s.pay(main, "100")
	s.assertTurn(a, "serving", 1, 0)
	optest.RequireRejected(t, s.HTTPWithToken(t, s.Owner, "assign_turn", duplicate), 409, "这张单已经在他手上，不用再点客")
	s.pay(earlier, "100")
	s.assertTurn(a, "waiting", 3, 0)
	if got := s.stats(); got["total"] != float64(2) || got["rotation"] != float64(1) || got["designated"] != float64(1) {
		t.Fatal(got)
	}
}

func TestParallelMergedOrdersClaimOnce(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a := s.members[0]
	customer := id(s.call("create_customer", map[string]any{"name": "穿插合并"}, 200)["customer"].(map[string]any)["id"])
	first := s.openCustomerTurn(customer, a, false)
	s.assign(a, false, first)
	second := s.openCustomerTurn(customer, a, true)
	s.parallelAssign(a, &second)
	third := s.openCustomerTurn(customer, a, true)
	s.parallelAssign(a, &third)
	last := s.openCustomerTurn(customer, a, true)
	s.mergeTurns(second, third)
	s.assertTurn(a, "serving", 1, 1)
	s.mergeTurns(last, second)
	optest.RequireRejected(t, s.HTTPWithToken(t, s.Owner, "assign_turn", map[string]any{"queue_id": s.queue, "staff_id": a, "designated": true, "order_id": last}), 409, "这张单已经在他手上，不用再点客")
	s.pay(first, "100")
	s.assertTurn(a, "serving", 1, 0)
	s.pay(last, "300")
	s.assertTurn(a, "waiting", 3, 0)
}

func TestParallelOrderAfterRelease(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a := s.members[0]
	first := s.openFor(a, false, s.item)
	s.assign(a, false, first)
	next := s.openFor(a, true, s.item)
	s.parallelAssign(a, &next)
	// 同一业务时刻撤销再接客，旧事件不属于新一段服务。
	s.call("release_turn", map[string]any{"queue_id": s.queue, "staff_id": a}, 200)
	s.assign(a, false, first)
	s.assign(a, true, next)
	s.pay(next, "100")
	s.assertTurn(a, "serving", 1, 0)
	s.pay(first, "100")
	s.assertTurn(a, "waiting", 3, 0)
}

func TestRotationAnonymousAndExplicitStaySeparate(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a := s.members[0]
	first := s.openFor(a, false, s.item)
	s.assign(a, false, first)
	s.parallelAssign(a, nil)
	assigned := s.openFor(a, true, s.item)
	s.parallelAssign(a, &assigned)
	anonymous := s.openFor(a, true, s.item)
	s.pay(anonymous, "100")
	s.assertTurn(a, "serving", 1, 1)
	notAssigned := s.openFor(a, true, s.item)
	s.pay(notAssigned, "100")
	s.assertTurn(a, "serving", 1, 1)
	s.pay(first, "100")
	s.assertTurn(a, "serving", 1, 0)
	s.pay(assigned, "100")
	s.assertTurn(a, "waiting", 3, 0)
	if got := s.stats(); got["rotation"] != float64(1) || got["designated"] != float64(2) {
		t.Fatal(got)
	}
}

func TestParallelChangedOrderUsesWorkActuallyDone(t *testing.T) {
	for _, tc := range []struct {
		name        string
		changedMain bool
	}{
		{"only designated remains", true}, {"last order reassigned is not the half turn", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openRotation(t)
			s.joinThree()
			a, b := s.members[0], s.members[1]
			s.setSetting("rotation_designated_takes_turn", "no")
			s.setSetting("rotation_half_rule", "by_price")
			s.setSetting("rotation_half_price_below", 150)
			main := s.openFor(a, false, s.item)
			s.assign(a, false, main)
			extra := s.openFor(a, true, s.item, s.item)
			s.parallelAssign(a, &extra)
			changed, worked, workedPrice, changedPrice := extra, main, "100", "200"
			if tc.changedMain {
				changed, worked, workedPrice, changedPrice = main, extra, "200", "100"
			}
			for _, raw := range s.call("get_order", map[string]any{"id": changed}, 200)["items"].([]any) {
				s.call("set_order_item_staff", map[string]any{"order_id": changed, "order_item_id": raw.(map[string]any)["id"], "staff": []any{map[string]any{"slot": 1, "staff_id": b}}}, 200)
			}
			s.pay(worked, workedPrice)
			s.pay(changed, changedPrice)
			s.assertTurn(a, "waiting", 1, 0)
			if got := s.entry(a); got["half_pending"] != !tc.changedMain {
				t.Fatal(got)
			}
			kind := "advance_half"
			if tc.changedMain {
				kind = "advance_designated_no_turn"
			}
			if got := s.eventsOf(kind); len(got) != 1 || got[0]["order_id"] != worked.String() {
				t.Fatal(got)
			}
		})
	}
}

// 两个终端给同一员工点同一张单，只有一次能占穿插名额。
func TestConcurrentParallelOrder(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	a := s.members[0]
	first := s.openFor(a, false, s.item)
	s.assign(a, false, first)
	second := s.openFor(a, true, s.item)
	done := make(chan optest.Result, 2)
	for range 2 {
		go func() {
			done <- s.HTTPWithToken(t, s.Owner, "assign_turn", map[string]any{"queue_id": s.queue, "staff_id": a, "designated": true, "order_id": second})
		}()
	}
	ok, duplicate := <-done, <-done
	if ok.Status != 200 {
		ok, duplicate = duplicate, ok
	}
	if ok.Status != 200 {
		t.Fatal(ok)
	}
	optest.RequireRejected(t, duplicate, 409, "这张单已经在他手上，不用再点客")
	s.assertTurn(a, "serving", 1, 1)
	s.pay(second, "100")
	s.pay(first, "100")
	s.assertTurn(a, "waiting", 3, 0)
}
