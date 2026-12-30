package customers_test

import (
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// walkIn 开一张不选顾客的单，返回单和自动建的未识别顾客。
func (f *overviewFixture) walkIn(offset int, pay bool, lines ...overviewLine) (map[string]any, uuid.UUID) {
	f.t.Helper()
	order := f.orderWith("", f.date(offset), lines, false)
	if pay {
		f.checkout(order, 100*len(lines))
		f.setOrderDate(aID(order), f.date(offset))
	}
	return order, idOf(order["customer_id"])
}

func TestIdentifyCustomerNewPhone(t *testing.T) {
	s := open(t)
	c := s.create(map[string]any{"gender": "female"})
	got := s.call("identify_customer", map[string]any{"id": c["id"], "phone": "138 0013-1234", "name": "陈小姐"}, 200)
	assertEqual(t, got["id"], c["id"])
	assertEqual(t, got["phone"], "13800131234")
	assertEqual(t, got["name"], "陈小姐")
	assertEqual(t, got["unidentified"], false)
	entry := s.call("list_audit_log", map[string]any{"target_id": c["id"]}, 200)["entries"].([]any)[0].(map[string]any)
	assertEqual(t, entry["action"], "identify_customer")

	// 不填称呼不清掉原来的名字；空字串同样。
	named := s.create(map[string]any{"name": "王小姐"})
	assertEqual(t, s.call("identify_customer", map[string]any{"id": named["id"], "phone": "13800131235", "name": ""}, 200)["name"], "王小姐")
}

func TestIdentifyCustomerJoinsExisting(t *testing.T) {
	f := overviewShop(t)
	order, stranger := f.walkIn(0, false, overviewLine{item: f.itemA, staff: []uuid.UUID{f.staffA}})
	keep := f.create(map[string]any{"name": "老顾客", "phone": "13600136000"})
	got := f.call("identify_customer", map[string]any{"id": stranger, "phone": "136 0013 6000", "existing_id": keep["id"], "name": "不该改名"}, 200)
	assertEqual(t, got["id"], keep["id"])
	assertEqual(t, got["name"], "老顾客")
	assertEqual(t, f.call("get_order", map[string]any{"id": order["id"]}, 200)["customer_id"], keep["id"])
	assertEqual(t, f.get(stranger)["merged_into"], keep["id"])
	for _, id := range []any{keep["id"], stranger} {
		entries := f.call("list_audit_log", map[string]any{"target_id": id}, 200)["entries"].([]any)
		assertEqual(t, entries[0].(map[string]any)["action"], "identify_customer")
	}
}

func TestIdentifyCustomerRejects(t *testing.T) {
	s := open(t)
	stranger := s.create(map[string]any{})
	another := s.create(map[string]any{})
	keep := s.create(map[string]any{"name": "甲", "phone": "13600136000"})
	other := s.create(map[string]any{"name": "乙", "phone": "13600136001"})
	aliases := func(id any, prefix string, n int) {
		names := make([]any, n)
		for i := range names {
			names[i] = fmt.Sprintf("%s%02d", prefix, i)
		}
		s.call("set_customer_aliases", map[string]any{"id": id, "aliases": names}, 200)
	}
	crowded := s.create(map[string]any{})
	aliases(crowded["id"], "散", 6)
	aliases(other["id"], "熟", 6)
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"号码已有档案但没核对", map[string]any{"id": stranger["id"], "phone": keep["phone"]}, "这个手机号已属于另一位顾客，可以合并这两位顾客"},
		{"号码和归入的人对不上", map[string]any{"id": stranger["id"], "phone": keep["phone"], "existing_id": other["id"]}, "手机号和要归入的顾客对不上，请重新核对"},
		{"归入的也没有号码", map[string]any{"id": stranger["id"], "phone": keep["phone"], "existing_id": another["id"]}, "手机号和要归入的顾客对不上，请重新核对"},
		{"已有号码的不能借此合并", map[string]any{"id": other["id"], "phone": keep["phone"], "existing_id": keep["id"]}, "该顾客已有手机号，修改请找有权限的人"},
		{"已有号码的不能借此换号", map[string]any{"id": other["id"], "phone": "13600136009"}, "该顾客已有手机号，修改请找有权限的人"},
		{"归入自己", map[string]any{"id": stranger["id"], "phone": keep["phone"], "existing_id": stranger["id"]}, "不能合并同一位顾客"},
		{"号码不对", map[string]any{"id": stranger["id"], "phone": "136", "existing_id": keep["id"]}, "请输入有效的中国大陆手机号"},
		{"别名超限", map[string]any{"id": crowded["id"], "phone": other["phone"], "existing_id": other["id"]}, "合并后别名超过 10 个，请先整理别名"},
	} {
		before := snapshot(t, s)
		if r := s.call("identify_customer", tc.args, 409); r["detail"] != tc.want {
			t.Fatalf("%s: %v", tc.name, r)
		}
		assertEqual(t, snapshot(t, s), before)
	}
}

func TestIdentifyCustomerPermissions(t *testing.T) {
	s := open(t)
	staffID, token := s.Hire("范围员工", "002", "identify-scope")
	mine := s.create(map[string]any{})
	notMine := s.create(map[string]any{})
	hidden := s.create(map[string]any{"name": "别人的", "phone": "13900132224"})
	known := s.create(map[string]any{"name": "自己的", "phone": "13900132225"})
	s.call("assign_customer_responsible", map[string]any{"customer_ids": []any{mine["id"], known["id"]}, "staff_id": staffID}, 200)
	with := func(grants map[ops.Permission]ops.Grant) *ops.Caller {
		c := s.MustCaller(token)
		c.Permissions = grants
		return &c
	}
	self := ops.Grant{Scope: ops.ScopeSelf}
	scoped := with(map[ops.Permission]ops.Grant{perm.CustomerView: self, perm.CustomerEdit: {}})
	for _, tc := range []struct {
		name   string
		caller *ops.Caller
		args   map[string]any
		status int
		detail string
	}{
		{"没有查看权限", with(map[ops.Permission]ops.Grant{perm.CustomerEdit: {}}), map[string]any{"id": mine["id"], "phone": "13700131234"}, 403, "permission denied"},
		{"没有修改权限", with(map[ops.Permission]ops.Grant{perm.CustomerView: self}), map[string]any{"id": mine["id"], "phone": "13700131234"}, 403, "permission denied"},
		{"别人名下的散客", scoped, map[string]any{"id": notMine["id"], "phone": "13700131234"}, 404, "not found"},
		{"归入看不到的顾客", scoped, map[string]any{"id": mine["id"], "phone": hidden["phone"], "existing_id": hidden["id"]}, 404, "not found"},
		{"号码是看不到的顾客的", scoped, map[string]any{"id": mine["id"], "phone": hidden["phone"]}, 409, "这个手机号已有档案，但不在你能查看的范围内"},
	} {
		before := snapshot(t, s)
		if r := s.HTTP(t, tc.caller, "identify_customer", tc.args); r.Status != tc.status || r.Detail() != tc.detail {
			t.Fatalf("%s: got %d %v", tc.name, r.Status, r.Body)
		}
		assertEqual(t, snapshot(t, s), before)
	}
	// 不需要合并权限；没有完整手机号权限的人拿到的是打码号码。
	r := s.HTTP(t, scoped, "identify_customer", map[string]any{"id": mine["id"], "phone": known["phone"], "existing_id": known["id"]})
	if r.Status != 200 || r.Body["id"] != known["id"] || r.Body["phone"] != "139****2225" {
		t.Fatalf("scoped identify: %d %v", r.Status, r.Body)
	}
}

func TestListUnidentifiedOrders(t *testing.T) {
	f := overviewShop(t)
	countBefore := f.call("get_customer_segments", map[string]any{}, 200)["unidentified"].(map[string]any)["orders"].(float64)
	if countBefore != 0 {
		t.Fatalf("fixture already has unidentified orders: %v", countBefore)
	}
	older, first := f.walkIn(-3, true, overviewLine{item: f.itemB, staff: []uuid.UUID{f.staffB}})
	newer, second := f.walkIn(-1, true, overviewLine{item: f.itemA, staff: []uuid.UUID{f.staffA, f.staffB}}, overviewLine{item: f.itemB, staff: []uuid.UUID{f.staffA}})
	f.walkIn(0, false, overviewLine{item: f.itemA, staff: []uuid.UUID{f.staffA}}) // 没结的不列
	voided, _ := f.walkIn(0, true, overviewLine{item: f.itemA, staff: []uuid.UUID{f.staffA}})
	f.exec("UPDATE orders SET status='voided' WHERE id=$1", aID(voided))
	f.exec(`WITH deal AS (
  INSERT INTO groupbuy_deals (tenant_id,store_id,platform,name,purchase_price,item_id,created_by) VALUES ($1,$2,'douyin','剪发券',100,$5,$3) RETURNING id)
INSERT INTO coupon_redemptions (tenant_id,store_id,platform,coupon_code,idempotency_key,status,redeemed_by,created_at,redeemed_at,deal_id,purchase_price,store_price,linked_at,order_id)
SELECT $1,$2,'douyin','walkin','walkin','redeemed',$3,now(),now(),deal.id,100,100,now(),$4 FROM deal`, f.Res.TenantID, f.Res.StoreID, f.Res.OwnerID, aID(older), f.itemB)

	page := f.call("list_unidentified_orders", map[string]any{}, 200)
	assertEqual(t, page["total"], float64(2))
	rows := page["items"].([]any)
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	top, bottom := rows[0].(map[string]any), rows[1].(map[string]any)
	assertEqual(t, []any{top["order_id"], top["customer_id"], top["business_date"], top["gender"], top["amount"], top["groupbuy"]},
		[]any{newer["id"], second.String(), f.date(-1).Format("2006-01-02"), "female", "200.00", false})
	assertEqual(t, top["items"], []any{"剪发", "护理"})
	assertEqual(t, top["staff"], []any{"发型师甲", "发型师乙"})
	assertEqual(t, []any{bottom["order_id"], bottom["customer_id"], bottom["amount"], bottom["groupbuy"]}, []any{older["id"], first.String(), "100.00", true})
	assertEqual(t, f.call("get_customer_segments", map[string]any{}, 200)["unidentified"], map[string]any{"orders": float64(2)})

	next := f.call("list_unidentified_orders", map[string]any{"limit": 1, "offset": 1}, 200)
	assertEqual(t, next["total"], float64(2))
	assertEqual(t, next["items"].([]any)[0].(map[string]any)["order_id"], older["id"])

	// 只看自己负责的顾客时，别人名下的散客单不列、不数。
	f.call("assign_customer_responsible", map[string]any{"customer_ids": []any{second}, "staff_id": f.staffB}, 200)
	caller := f.MustCaller(f.tokenB)
	caller.Permissions = map[ops.Permission]ops.Grant{perm.CustomerView: {Scope: ops.ScopeSelf}}
	mine := f.HTTP(t, &caller, "list_unidentified_orders", map[string]any{})
	if mine.Status != 200 || mine.Body["total"] != float64(1) || len(mine.Body["items"].([]any)) != 1 || mine.Body["items"].([]any)[0].(map[string]any)["order_id"] != newer["id"] {
		t.Fatalf("scoped list: %d %v", mine.Status, mine.Body)
	}
	assertEqual(t, f.HTTP(t, &caller, "get_customer_segments", map[string]any{}).Body["unidentified"], map[string]any{"orders": float64(1)})
	byStaff := f.call("list_unidentified_orders", map[string]any{"responsible_staff_id": f.staffA}, 200)
	assertEqual(t, byStaff["total"], float64(0))
	caller.Permissions = map[ops.Permission]ops.Grant{}
	if r := f.HTTP(t, &caller, "list_unidentified_orders", map[string]any{}); r.Status != 403 || r.Detail() != "permission denied" {
		t.Fatalf("no view: %d %v", r.Status, r.Body)
	}

	// 补上手机号就不再是散客单。
	f.call("identify_customer", map[string]any{"id": first, "phone": "13600136000"}, 200)
	assertEqual(t, f.call("list_unidentified_orders", map[string]any{}, 200)["total"], float64(1))
}

func TestListUnidentifiedOrdersQueryCount(t *testing.T) {
	f := overviewShop(t)
	for range 5 {
		f.walkIn(0, true, overviewLine{item: f.itemA, staff: []uuid.UUID{f.staffA}})
	}
	counter := &overviewQueryCounter{}
	app := optest.New(t, dbtest.TracedPool(t, f.Pool, counter))
	app.SetNow(f.today)
	caller := f.MustCaller(f.Owner)
	counts := []int64{}
	for _, limit := range []int{1, 5} {
		counter.all.Store(0)
		r := app.HTTP(t, &caller, "list_unidentified_orders", map[string]any{"limit": limit})
		if r.Status != 200 || len(r.Body["items"].([]any)) != limit {
			t.Fatalf("list: %d %v", r.Status, r.Body)
		}
		counts = append(counts, counter.all.Load())
	}
	if counts[0] != counts[1] {
		t.Fatalf("SQL count grew with rows: %v", counts)
	}
}

// 两个操作只供界面，AI 调用一律拒绝。
func TestUnidentifiedOpsAreNotForAI(t *testing.T) {
	s := open(t)
	c := s.create(map[string]any{})
	caller := s.MustCaller(s.Owner)
	for _, ch := range s.Channels() {
		if ch.Name == "http" || ch.Name == "HTTP" {
			continue
		}
		for op, args := range map[string]map[string]any{
			"identify_customer":        {"id": c["id"], "phone": "13800131234"},
			"list_unidentified_orders": {},
		} {
			if r := ch.Call(t, caller, op, args); r.Status == 200 && r.Err == nil {
				t.Fatalf("%s %s allowed: %v", ch.Name, op, r.Body)
			}
		}
	}
	assertEqual(t, s.get(c["id"])["phone"], nil)
}
