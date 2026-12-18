package payroll_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/payrollmonth"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func monthEndCutoff(t *testing.T, s *optest.Shop, day time.Time) time.Time {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	cutoff, err := settings.BusinessDayDeadline(t.Context(), dbgen.New(tx), s.Res.StoreID, day)
	dbtest.Rollback(t, tx)
	if err != nil {
		t.Fatal(err)
	}
	return cutoff
}

// 月末当天开普通单，或在下月初补录同一张纸单。日期按门店的营业日切换。
func monthEndOrder(t *testing.T, s *optest.Shop, m time.Time, paper bool) (any, time.Time) {
	t.Helper()
	day := payrollmonth.Of(m).Last()
	cutoff := monthEndCutoff(t, s, day)
	s.SetNow(cutoff.Add(-time.Hour))
	schemeAt(t, s, m, 1, "10")
	pos := s.Call(t, s.Owner, "create_position", map[string]any{"name": "发型师"}, 200).Body["id"]
	item := s.Call(t, s.Owner, "create_item", map[string]any{
		"name": "剪发", "kind": "service", "price": "100", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions":    []any{map[string]any{"position_id": pos, "required": false, "share_percent": 100}},
		"level_prices": []any{}, "member_prices": []any{},
	}, 200).Body["id"]
	customer := s.Call(t, s.Owner, "create_customer", map[string]any{"name": "月末顾客", "phone": "13800138010"}, 200).Body["customer"].(map[string]any)["id"]
	input := map[string]any{
		"gender": "female", "designated": false, "customer_id": customer,
		"items": []any{map[string]any{"item_id": item, "staff": []any{map[string]any{"slot": 1, "staff_id": s.Res.OwnerID}}}},
	}
	if paper {
		s.SetNow(cutoff.Add(time.Second))
		input["paper_date"] = day.Format(time.DateOnly)
	}
	order := s.Call(t, s.Owner, "open_order", input, 200).Body
	if order["business_date"] != day.Format(time.DateOnly) || order["backfill"] != paper {
		t.Fatal(order)
	}
	return order["id"], cutoff
}

func monthEndPayment(id any) map[string]any {
	return map[string]any{"orders": []any{map[string]any{"order_id": id, "payments": []any{map[string]any{"method": "cash", "amount": "100"}}}}}
}

// 请求在月末发起，等到订单行锁时上月已经结算；不能把业绩写进冻结的月份。
func TestCheckoutRechecksMonthAfterOrderLock(t *testing.T) {
	s, m := pastShop(t)
	id, cutoff := monthEndOrder(t, s, m, false)
	s.SetNow(cutoff.Add(-time.Second))
	held := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, held, "SELECT id FROM orders WHERE id=$1 FOR NO KEY UPDATE", id)
	caller := s.MustCaller(s.Owner)
	checkout := make(chan optest.Result, 1)
	go func() { checkout <- s.HTTP(t, &caller, "checkout_orders", monthEndPayment(id)) }()
	optest.AssertWaiting(t, s.Pool, checkout, 1)
	s.SetNow(cutoff.Add(time.Second))
	s.Call(t, s.Owner, "lock_payroll_month", map[string]any{"month": month(m)}, 200)
	dbtest.Commit(t, held)
	result := optest.WaitResult(t, checkout, http.StatusConflict)
	if result.Detail() != month(m)+" 已经锁定，不能再记账，请按新营业日重试" {
		t.Fatal(result)
	}
	if order := s.Call(t, s.Owner, "get_order", map[string]any{"id": id}, 200).Body; order["status"] != "open" {
		t.Fatal(order)
	}
	// 普通挂单可在新月正常重试，业绩归入本月，旧表不变。
	s.Call(t, s.Owner, "checkout_orders", monthEndPayment(id), 200)
	assertMoney(t, payrollView(t, s, m)["totals"].(map[string]any), map[string]string{"commission_total": "0.00"})
	assertMoney(t, payrollView(t, s, m.AddDate(0, 1, 0))["totals"].(map[string]any), map[string]string{"commission_total": "10.00"})
}

func TestPayrollWaitsForPosting(t *testing.T) {
	s, m := pastShop(t)
	id, cutoff := monthEndOrder(t, s, m, false)
	held, err := s.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(t.Context()) }()
	dbtest.Exec(t, held, "LOCK TABLE checkouts IN SHARE MODE")
	checkout := make(chan optest.Result, 1)
	caller := s.MustCaller(s.Owner)
	go func() { checkout <- s.HTTP(t, &caller, "checkout_orders", monthEndPayment(id)) }()
	optest.AssertWaiting(t, s.Pool, checkout, 1)
	s.SetNow(cutoff.Add(time.Second))
	locked := make(chan optest.Result, 1)
	go func() { locked <- s.HTTP(t, &caller, "lock_payroll_month", map[string]any{"month": month(m)}) }()
	optest.AssertWaiting(t, s.Pool, locked, 2)
	dbtest.Commit(t, held)
	optest.WaitResult(t, checkout, 200)
	book := optest.WaitResult(t, locked, 200)
	assertMoney(t, book.Body["totals"].(map[string]any), map[string]string{"commission_total": "10.00"})
}

func TestOpenPaperOrderBlocksMonthUntilPaid(t *testing.T) {
	s, m := pastShop(t)
	id, cutoff := monthEndOrder(t, s, m, true)
	target := payrollmonth.Of(m)
	args := map[string]any{"month": month(m)}
	want := month(m) + " 还有未结账的补录单，请先结账"
	optest.RequireRejected(t, s.HTTPWithToken(t, s.Owner, "lock_payroll_month", args), 409, want)
	if preview, err := s.DraftPreview(t, s.Owner, "lock_payroll_month", args); preview != nil || err == nil || !strings.Contains(err.(string), want) {
		t.Fatal(preview, err)
	}
	for _, ch := range s.Channels() {
		row := monthRow(t, entries(t, ch.Call(t, s.MustCaller(s.Owner), "list_payroll_months", map[string]any{})), target)
		if row["lockable"] != false || row["has_open_backfill"] != true {
			t.Fatal(row)
		}
	}
	due := cutoff.AddDate(0, 0, 15)
	autoLock(t, s, due)
	if settlementAt(t, s, target) != nil {
		t.Fatal("补录单未结账就自动锁定了工资")
	}
	s.Call(t, s.Owner, "checkout_orders", monthEndPayment(id), 200)
	row := monthRow(t, entries(t, s.Call(t, s.Owner, "list_payroll_months", map[string]any{}, 200)), target)
	if row["lockable"] != true || row["has_open_backfill"] == true {
		t.Fatal(row)
	}
	autoLock(t, s, due)
	if settlementAt(t, s, target) == nil {
		t.Fatal("结账后未恢复自动锁定")
	}
	assertMoney(t, payrollView(t, s, m)["totals"].(map[string]any), map[string]string{"commission_total": "10.00"})
	day := target.Last().Format(time.DateOnly)
	s.Call(t, s.Owner, "close_day", map[string]any{"date": day, "cash_counted": "100", "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0"}, 200)
	s.Call(t, s.Owner, "seal_day", map[string]any{"date": day}, 200)
	s.SetNow(cutoff.AddDate(0, 0, 1))
	s.Call(t, s.Owner, "seal_day", map[string]any{"date": target.Last().AddDate(0, 0, 1).Format(time.DateOnly)}, 200)
}

func TestCardSaleAfterMonthLockCannotAddCommission(t *testing.T) {
	s, m := pastShop(t)
	last := payrollmonth.Of(m).Last()
	cutoff := monthEndCutoff(t, s, last)
	s.SetNow(cutoff.Add(-time.Hour))
	schemeAt(t, s, m, 1, "10")
	customer := s.Call(t, s.Owner, "create_customer", map[string]any{"name": "月末开卡顾客", "phone": "13800138030"}, 200).Body["customer"].(map[string]any)["id"]
	cardType := s.Call(t, s.Owner, "create_card_type", map[string]any{"name": "月末储值卡", "kind": "stored_value", "validity_kind": "none"}, 200).Body["id"]
	sale := map[string]any{"customer_id": customer, "card_type_id": cardType, "principal": "100", "bonus": "0", "sales_staff_ids": []any{s.Res.OwnerID}, "payments": []any{map[string]any{"method": "cash", "amount": "100"}}}
	card := s.Call(t, s.Owner, "open_card", sale, 200).Body
	s.SetNow(cutoff.Add(time.Second))
	s.Call(t, s.Owner, "lock_payroll_month", map[string]any{"month": month(m)}, 200)
	s.SetNow(cutoff.Add(-time.Second))
	want := month(m) + " 已经锁定，不能再记账，请按新营业日重试"
	before := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "cards", "card_ledger", "sale_payments", "performance_entries")
	optest.RequireRejected(t, s.HTTPWithToken(t, s.Owner, "open_card", sale), 409, want)
	topUp := map[string]any{"card_id": card["id"], "principal": "100", "bonus": "0", "sales_staff_ids": sale["sales_staff_ids"], "payments": sale["payments"]}
	optest.RequireRejected(t, s.HTTPWithToken(t, s.Owner, "recharge_card", topUp), 409, want)
	if dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "cards", "card_ledger", "sale_payments", "performance_entries") != before {
		t.Fatal("锁月后增加了销售记录")
	}
}

// void_order 在月末发出、等单行锁期间跨月并锁定工资月：拿到锁后按新的营业日查锁月，撤单整体拒绝、不写冲回。
func TestVoidOrderRechecksMonthAfterOrderLock(t *testing.T) {
	s, m := pastShop(t)
	id, cutoff := monthEndOrder(t, s, m, false)
	s.SetNow(cutoff.Add(-time.Second))
	s.Call(t, s.Owner, "checkout_orders", monthEndPayment(id), 200)
	held := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, held, "SELECT id FROM orders WHERE id=$1 FOR NO KEY UPDATE", id)
	caller := s.MustCaller(s.Owner)
	voided := make(chan optest.Result, 1)
	go func() {
		voided <- s.HTTP(t, &caller, "void_order", map[string]any{"order_id": id, "reason": "跨月撤单"})
	}()
	optest.AssertWaiting(t, s.Pool, voided, 1)
	s.SetNow(cutoff.Add(time.Second))
	s.Call(t, s.Owner, "lock_payroll_month", map[string]any{"month": month(m)}, 200)
	// 锁定本身也会记审计；在它之后拍快照，只对比被拒的撤单有没有写东西。
	before := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "orders", "order_voids", "order_payments", "performance_entries", "checkouts", "audit_log")
	dbtest.Commit(t, held)
	result := optest.WaitResult(t, voided, http.StatusConflict)
	if want := month(m) + " 已经锁定，不能再记账，请按新营业日重试"; result.Detail() != want {
		t.Fatalf("detail = %q want %q", result.Detail(), want)
	}
	if after := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "orders", "order_voids", "order_payments", "performance_entries", "checkouts", "audit_log"); after != before {
		t.Fatal("被拒的撤单改动了单据、冲回或审计记录")
	}
	// 放锁后用原来的撤单能正常完成，确认上面的拒绝不是别的规则挡住。
	s.Call(t, s.Owner, "void_order", map[string]any{"order_id": id, "reason": "跨月撤单"}, 200)
}
