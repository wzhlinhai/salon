package orders_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/wzhlinhai/salon/backend/internal/ops"

	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func actionFields(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	actions, ok := body["actions"].(map[string]any)
	if !ok {
		t.Fatalf("missing order actions: %v", body)
	}
	return actions
}

func TestOrderActionsFollowStateAndCaller(t *testing.T) {
	s := open(t)
	s.SetNow(dayAt("2026-10-01"))
	open := s.call("open_order", s.opening(s.line(1, 2, 3)), 200)
	got := s.call("get_order", map[string]any{"id": open["id"], "include_actions": true}, 200)
	actions := actionFields(t, got)
	for _, field := range []string{"add_item", "edit", "reprice"} {
		if actions[field] != true {
			t.Fatalf("open order action %s = %v", field, actions[field])
		}
	}
	for _, field := range []string{"change_staff", "void"} {
		if actions[field] != false {
			t.Fatalf("open order action %s = %v", field, actions[field])
		}
	}
	// 不要求 actions 的读取与写操作的返回都不带它，避免日志和旧客户端被新字段污染。
	if _, ok := s.call("get_order", map[string]any{"id": open["id"]}, 200)["actions"]; ok {
		t.Fatal("get_order without include_actions returned actions")
	}
	if _, ok := s.call("list_open_orders", map[string]any{"include_actions": true}, 200)["items"].([]any)[0].(map[string]any)["actions"]; !ok {
		t.Fatal("list_open_orders omitted actions")
	}

	paid := s.paid(s.customerOrder(s.line(1, 2, 3)), payment("cash", "150"))
	actions = actionFields(t, s.call("get_order", map[string]any{"id": paid["id"], "include_actions": true}, 200))
	for _, field := range []string{"change_staff", "void"} {
		if actions[field] != true {
			t.Fatalf("paid order action %s = %v", field, actions[field])
		}
	}
	for _, field := range []string{"add_item", "edit", "reprice"} {
		if actions[field] != false {
			t.Fatalf("paid order action %s = %v", field, actions[field])
		}
	}

	voided := s.void(s.paid(s.customerOrder(s.line(1, 2, 3)), payment("cash", "150")))
	actions = actionFields(t, s.call("get_order", map[string]any{"id": voided["id"], "include_actions": true}, 200))
	for _, field := range []string{"add_item", "edit", "reprice", "change_staff", "void"} {
		if actions[field] != false {
			t.Fatalf("voided order action %s = %v", field, actions[field])
		}
	}
}

func TestOrderActionsHonorGrantWindowAndScope(t *testing.T) {
	s := open(t)
	s.SetNow(dayAt("2026-10-01"))
	open := s.call("open_order", s.opening(s.line(1, 2, 3)), 200)

	// 本人的范围：不是开单人，也不在项目岗位上的员工不能改单；店范围的其他动作照常。
	other := s.MustCaller(s.Owner)
	other.StaffID = uuid.New()
	other.Permissions = map[ops.Permission]ops.Grant{
		perm.OrderCreate:  {Scope: ops.ScopeStore},
		perm.OrderEdit:    {Scope: ops.ScopeSelf, WindowDays: new(0)},
		perm.OrderReprice: {Scope: ops.ScopeStore},
		perm.OrderVoid:    {Scope: ops.ScopeStore},
	}
	r := s.HTTP(t, &other, "get_order", map[string]any{"id": open["id"], "include_actions": true})
	if r.Status != 200 || actionFields(t, r.Body)["edit"] != false || actionFields(t, r.Body)["reprice"] != true {
		t.Fatal(r)
	}

	// 零天窗口：同一张单隔天就不能改，但新建的当天单还能改；开单人也满足本人范围。
	s.SetNow(dayAt("2026-10-02"))
	owner := s.MustCaller(s.Owner)
	owner.Permissions[perm.OrderEdit] = ops.Grant{Scope: ops.ScopeSelf, WindowDays: new(0)}
	got := s.HTTP(t, &owner, "get_order", map[string]any{"id": open["id"], "include_actions": true})
	if got.Status != 200 || actionFields(t, got.Body)["edit"] != false {
		t.Fatal(got)
	}
	today := s.call("open_order", s.opening(s.line(1, 2, 3)), 200)
	got = s.HTTP(t, &owner, "get_order", map[string]any{"id": today["id"], "include_actions": true})
	if got.Status != 200 || actionFields(t, got.Body)["edit"] != true {
		t.Fatal(got)
	}
}

func TestOrderActionsHideBlockedAftersaleAndSealedDay(t *testing.T) {
	s := open(t)
	s.SetNow(dayAt("2026-10-01"))
	repair := s.paid(s.customerOrder(s.line(1, 2, 3)), payment("cash", "150"))
	s.call("create_aftersale", map[string]any{"order_id": repair["id"], "type": "repair", "reason": "修补"}, 200)
	actions := actionFields(t, s.call("get_order", map[string]any{"id": repair["id"], "include_actions": true}, 200))
	if actions["change_staff"] != false || actions["void"] != true {
		t.Fatalf("repair aftersale should block only staff change: %v", actions)
	}

	refunded := s.paid(s.customerOrder(s.line(1, 2, 3)), payment("cash", "150"))
	refund := s.call("create_aftersale", map[string]any{"order_id": refunded["id"], "type": "partial_refund", "reason": "退款", "refund_lines": []any{payment("cash", "40")}}, 200)
	s.call("approve_aftersale", map[string]any{"id": refund["id"], "deduct_performance": true, "deduct_commission": true}, 200)
	actions = actionFields(t, s.call("get_order", map[string]any{"id": refunded["id"], "include_actions": true}, 200))
	if actions["change_staff"] != false || actions["void"] != false {
		t.Fatalf("approved refund aftersale should block change staff and void: %v", actions)
	}

	sealed := s.paid(s.customerOrder(s.line(1, 2, 3)), payment("cash", "150"))
	s.SetNow(dayAt("2026-10-02"))
	s.call("close_day", map[string]any{"date": "2026-10-01", "cash_counted": "0", "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0"}, 200)
	s.call("seal_day", map[string]any{"date": "2026-10-01"}, 200)
	actions = actionFields(t, s.call("get_order", map[string]any{"id": sealed["id"], "include_actions": true}, 200))
	if actions["void"] != false || actions["change_staff"] != true {
		t.Fatalf("sealed original day should block void but allow today-based staff change: %v", actions)
	}
}

func TestOrderActionsQueryCountStable(t *testing.T) {
	s := open(t)
	s.SetNow(time.Date(2026, 3, 10, 12, 0, 0, 0, settings.Location))
	day := settings.Date(s.Now()).Format(time.DateOnly)
	line := s.checkoutLine()
	s.paid(s.customerOrder(line), payment("cash", "100"))
	for range 4 {
		s.paid(s.customerOrder(line), payment("cash", "100"))
	}
	s.void(s.paid(s.customerOrder(line), payment("cash", "100")))
	s.AssertQueryCountEqual(t, "list_orders",
		orders.ListOrdersInput{BusinessDate: day, Limit: 1, IncludeActions: true},
		orders.ListOrdersInput{BusinessDate: day, Limit: 100, IncludeActions: true},
		func(round int, r optest.Result) {
			if len(r.Body["items"].([]any)) != []int{1, 6}[round] {
				t.Fatal(r)
			}
			for _, raw := range r.Body["items"].([]any) {
				if _, ok := raw.(map[string]any)["actions"].(map[string]any); !ok {
					t.Fatal("list_orders omitted actions", raw)
				}
			}
		})
}
