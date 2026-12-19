package orders_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// #723：每个动作 × 权限有无 × 窗口内外 × 本人/他人 × 已封账 × 售后状态，同时断言 actionsFor 结论与写操作结果一致。
func TestOrderActionsMatchWriteRules(t *testing.T) {
	type actionCase struct {
		name    string
		action  string
		writeOp string
		perm    ops.Permission
		paid    bool
		args    func(o map[string]any, itemID, item uuid.UUID, emp uuid.UUID) any
	}
	acts := []actionCase{
		{"add_item", "add_item", "add_order_item", perm.OrderCreate, false, func(o map[string]any, _ uuid.UUID, item uuid.UUID, emp uuid.UUID) any {
			return map[string]any{"order_id": o["id"], "item": orders.OrderItemInput{ItemID: item, Staff: []orders.OrderItemStaffInput{{Slot: 1, StaffID: emp}}}}
		}},
		{"edit_remove", "edit", "remove_order_item", perm.OrderEdit, false, func(o map[string]any, itemID, _ uuid.UUID, _ uuid.UUID) any {
			return map[string]any{"order_id": o["id"], "order_item_id": itemID}
		}},
		{"edit_restore", "edit", "restore_order_item", perm.OrderEdit, false, func(o map[string]any, itemID, _ uuid.UUID, _ uuid.UUID) any {
			return map[string]any{"order_id": o["id"], "order_item_id": itemID}
		}},
		{"edit_staff", "edit", "set_order_item_staff", perm.OrderEdit, false, func(o map[string]any, itemID, _ uuid.UUID, emp uuid.UUID) any {
			return map[string]any{"order_id": o["id"], "order_item_id": itemID, "staff": []orders.OrderItemStaffInput{{Slot: 1, StaffID: emp}, {Slot: 2, StaffID: emp}, {Slot: 3, StaffID: emp}}}
		}},
		{"reprice", "reprice", "reprice_order_item", perm.OrderReprice, false, func(o map[string]any, itemID, _ uuid.UUID, _ uuid.UUID) any {
			return map[string]any{"order_id": o["id"], "order_item_id": itemID, "price": "88.00", "reason": "测试改价"}
		}},
		{"change_staff", "change_staff", "set_paid_items_staff", perm.OrderEdit, true, func(o map[string]any, _ uuid.UUID, _ uuid.UUID, emp uuid.UUID) any {
			items := []orders.SetPaidItemStaffChange{}
			for _, raw := range lines(o) {
				it := raw.(map[string]any)
				positions := it["positions"].([]any)
				changed := []orders.OrderItemStaffInput{}
				for _, p := range positions {
					slot := int16(p.(map[string]any)["slot"].(float64))
					changed = append(changed, orders.OrderItemStaffInput{Slot: slot, StaffID: emp})
				}
				items = append(items, orders.SetPaidItemStaffChange{OrderItemID: id(it["id"]), Staff: changed})
			}
			return map[string]any{"order_id": o["id"], "items": items}
		}},
		{"void", "void", "void_order", perm.OrderVoid, true, func(o map[string]any, _ uuid.UUID, _ uuid.UUID, _ uuid.UUID) any {
			return map[string]any{"order_id": o["id"], "reason": "测试撤单"}
		}},
	}
	ownerCaller := func(s *fixture) ops.Caller { return s.MustCaller(s.Owner) }
	callers := []struct {
		name   string
		mutate func(s *fixture) ops.Caller
	}{
		{"owner", ownerCaller},
		{"no_permission", func(s *fixture) ops.Caller {
			c := ownerCaller(s)
			c.Permissions = map[ops.Permission]ops.Grant{perm.OrderCreate: {Scope: ops.ScopeStore}}
			return c
		}},
		{"other_self", func(s *fixture) ops.Caller {
			c := ownerCaller(s)
			c.StaffID = uuid.New()
			c.Permissions = map[ops.Permission]ops.Grant{
				perm.OrderCreate: {Scope: ops.ScopeSelf}, perm.OrderEdit: {Scope: ops.ScopeSelf},
				perm.OrderReprice: {Scope: ops.ScopeSelf}, perm.OrderVoid: {Scope: ops.ScopeSelf},
			}
			return c
		}},
		{"window_out", func(s *fixture) ops.Caller {
			c := ownerCaller(s)
			c.Permissions = map[ops.Permission]ops.Grant{
				perm.OrderCreate: {Scope: ops.ScopeStore, WindowDays: new(0)}, perm.OrderEdit: {Scope: ops.ScopeStore, WindowDays: new(0)},
				perm.OrderReprice: {Scope: ops.ScopeStore, WindowDays: new(0)}, perm.OrderVoid: {Scope: ops.ScopeStore, WindowDays: new(0)},
			}
			return c
		}},
	}
	scenarios := []string{"plain", "sealed", "aftersale_repair", "aftersale_refund"}
	for _, a := range acts {
		for _, cc := range callers {
			for _, sc := range scenarios {
				if (sc == "aftersale_repair" || sc == "aftersale_refund") && !a.paid {
					continue // 售后只挂在已结账单上
				}
				t.Run(a.name+"/"+cc.name+"/"+sc, func(t *testing.T) {
					s := open(t)
					s.SetNow(dayAt("2026-10-01"))
					emp2, _ := s.Hire("第二位", "003", "emp2"+uuid.NewString()[:6])
					useEmp := s.employee
					if a.name == "change_staff" {
						useEmp = emp2
					}
					var target map[string]any
					if a.paid {
						target = s.paid(s.customerOrder(s.line(1, 2, 3)), payment("cash", "150.00"))
					} else {
						target = s.customerOrder(s.line(1, 2, 3))
					}
					// edit_restore 需要一个已去掉的项目。
					itemID := id(lines(target)[0].(map[string]any)["id"])
					if a.name == "edit_restore" {
						s.call("remove_order_item", map[string]any{"order_id": target["id"], "order_item_id": itemID}, 200)
					}
					if sc == "aftersale_repair" || sc == "aftersale_refund" {
						args := map[string]any{"order_id": target["id"], "type": "repair", "reason": "测试售后"}
						if sc == "aftersale_refund" {
							args["type"] = "partial_refund"
							args["refund_lines"] = []any{payment("cash", "40.00")}
						}
						af := s.call("create_aftersale", args, 200)
						if sc == "aftersale_refund" {
							s.call("approve_aftersale", map[string]any{"id": af["id"], "deduct_performance": true, "deduct_commission": false}, 200)
						}
					}
					if sc == "sealed" {
						// 挂单不能被封账日覆盖（封账拒绝未结挂单），但动作判定/写闸门在已封账日时仍应一致；直接写入封账记录模拟历史封账日。
						dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, `INSERT INTO store_sealings(tenant_id,store_id,sealed_through) VALUES($1,$2,$3) ON CONFLICT (tenant_id,store_id) DO UPDATE SET sealed_through=EXCLUDED.sealed_through`, s.Res.TenantID, s.Res.StoreID, "2026-10-01")
						// 封账发生在次日：改人看今天（未封）可改，其它动作看原单营业日（已封）隐藏。
						s.SetNow(dayAt("2026-10-02"))
					}
					if cc.name == "window_out" {
						s.SetNow(dayAt("2026-10-03"))
					}
					caller := cc.mutate(s)
					r := s.HTTP(t, &caller, "get_order", map[string]any{"id": target["id"], "include_actions": true})
					if r.Status != 200 {
						t.Fatalf("get_order: %v", r)
					}
					button := actionFields(t, r.Body)[a.action].(bool)
					// 断言按钮结论的具体期望：去掉任一条件（窗口/范围/权限/封账/售后/状态）都会使这里与写操作同时失败。
					want := true
					switch cc.name {
					case "other_self", "window_out":
						want = false
					case "no_permission":
						want = a.name == "add_item" // 页面读 get_order 与 add_item 同需 OrderCreate，其余动作缺权限
					}
					if want {
						switch sc {
						case "sealed":
							want = a.name == "change_staff" // 改人看今天的封账（次日未封），其余看原单营业日
						case "aftersale_repair":
							want = a.name == "void"
						case "aftersale_refund":
							want = false
						}
					}
					if want != button {
						t.Fatalf("%s/%s/%s: actionsFor %s=%v want %v", a.name, cc.name, sc, a.action, button, want)
					}
					w := s.HTTP(t, &caller, a.writeOp, a.args(target, itemID, s.item, useEmp))
					if !button {
						// 拒绝类同时断言状态码和提示文字，按共享判定的检查顺序（权限→封账/锁月→窗口→本人范围→售后）确定来源。
						wantStatus, wantDetail := 403, "permission denied"
						noPerm := cc.name == "no_permission" && !(a.name == "add_item")
						switch {
						case noPerm:
							wantStatus, wantDetail = 403, "permission denied"
						case sc == "sealed" && a.name != "change_staff":
							// 改人动作看今天（次日未封），封账不挡；other_self/window_out 由范围/窗口/403 拒。
							wantStatus, wantDetail = 409, "该营业日已封账（2026-10-01）"
						case cc.name == "other_self" || cc.name == "window_out":
							wantStatus, wantDetail = 403, "permission denied"
						case sc == "aftersale_repair":
							wantStatus, wantDetail = 409, "这张单有售后单，不能再改做的人"
						case sc == "aftersale_refund":
							if a.name == "change_staff" || a.name == "edit_staff" || a.name == "edit_remove" || a.name == "edit_restore" {
								wantStatus, wantDetail = 409, "这张单有售后单，不能再改做的人"
							} else {
								wantStatus, wantDetail = 409, "有已生效的退款售后单，不能撤单"
							}
						}
						if w.Status != wantStatus || w.Detail() != wantDetail {
							t.Fatalf("button=false: write %s status=%d detail=%q want %d %q", a.writeOp, w.Status, w.Detail(), wantStatus, wantDetail)
						}
						return
					}
					// 按钮可见：写操作必须越过动作判定进入业务逻辑并成功（合法参数）。
					if want && w.Status != 200 {
						t.Fatalf("want allow but write %s status=%d detail=%q", a.writeOp, w.Status, w.Detail())
					}
				})
			}
		}
	}
}

// #723 决定 3：列表查询条数不随行数/不同营业日增长。list_open_orders 的 include_actions 跨补录日、不同营业日也不应多查库。
func TestOrderActionsOpenListQueryCountAcrossDates(t *testing.T) {
	s := open(t)
	s.SetNow(dayAt("2026-10-02"))
	// 普通单（10-01/10-02）与补录单（09-30，按纸单日期）。
	s.customerOrder(s.line(1, 2, 3))
	s.SetNow(dayAt("2026-10-03"))
	s.customerOrder(s.line(1, 2, 3))
	paper := "2026-10-01"
	bf := s.opening(s.line(1, 2, 3))
	bf.PaperDate = &paper
	s.call("open_order", bf, 200)
	// list_open_orders 没有 limit：用计数 App 比较「1 张未结单」与「3 张不同营业日/补录日单」的查询数（不随行数/营业日变化）。
	s2 := open(t)
	s2.SetNow(dayAt("2026-10-02"))
	s2.customerOrder(s2.line(1, 2, 3))
	app1, counter1 := s2.CountingApp(t)
	caller1 := s2.Owner
	r := app1.Call(t, caller1, "list_open_orders", orders.ListOpenOrdersInput{IncludeActions: true}, 200)
	one := counter1.Count()
	// 再开两张不同营业日/补录日的单后同一调用计数不变。
	s2.SetNow(dayAt("2026-10-03"))
	s2.customerOrder(s2.line(1, 2, 3))
	paper2 := "2026-10-01"
	bf2 := s2.opening(s2.line(1, 2, 3))
	bf2.PaperDate = &paper2
	s2.call("open_order", bf2, 200)
	counter1.Reset()
	r = app1.Call(t, caller1, "list_open_orders", orders.ListOpenOrdersInput{IncludeActions: true}, 200)
	if len(r.Body["items"].([]any)) != 3 {
		t.Fatalf("three-date open list: %v", r)
	}
	three := counter1.Count()
	if one != three {
		t.Fatalf("list_open_orders query count grows with rows/dates: one=%d three=%d", one, three)
	}
}
