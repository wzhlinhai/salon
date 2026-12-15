package closing_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

func closeWithZeroCash(t *testing.T, f *fixture, day string) {
	t.Helper()
	f.call("close_day", map[string]any{"date": day, "cash_counted": "0", "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0"})
}

// 还款请求在封账前排队、封账后拿到欠款行锁时，不能再把还款写进已封账营业日。
func TestRepayDebtRejectsSealedBusinessDay(t *testing.T) {
	f := open(t)
	const day = "2026-11-01"
	f.now(day, 12)
	order := f.order(day, f.customer, "40.00")
	f.checkout(order, payment("debt", "40"))
	debts := f.call("list_customer_debts", map[string]any{"customer_id": f.customer})
	debtID := debts["items"].([]any)[0].(map[string]any)["id"]

	f.now("2026-11-02", 1)
	closeWithZeroCash(t, f, day)
	seal(t, f, day)
	// 模拟排队后才拿到锁的旧请求：env.Now 仍是封账前，缓存的一天不能替它开路。
	f.SetNow(at("2026-11-02", 0).Add(-time.Second))
	before := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "debts", "debt_repayments", "audit_log")
	r := f.HTTP(t, new(f.MustCaller(f.Owner)), "repay_debt", map[string]any{"debt_id": debtID, "amount": "10", "method": "cash"})
	if r.Status != http.StatusConflict || r.Detail() != "该营业日已封账（"+day+"）" {
		t.Fatalf("repay_debt = %d %v", r.Status, r.Body)
	}
	if after := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "debts", "debt_repayments", "audit_log"); after != before {
		t.Fatal("封账后的还款或审计记录发生了变化")
	}
}

func redPacketSale(f *fixture) map[string]any {
	return map[string]any{
		"customer_id": f.customer, "kind": "sold", "face_value": "100", "price": "80", "expires_on": "2027-01-01",
		"sales_staff_ids": []any{f.Res.OwnerID}, "payments": []any{payment("cash", "80")},
	}
}

// 发红包的营业日必须同时通过封账护栏；封账后用旧的 env.Now 补发，收款和业绩都不能落库。
func TestIssueRedPacketRejectsSealedBusinessDay(t *testing.T) {
	f := open(t)
	const day = "2026-11-01"
	f.now("2026-11-02", 1)
	closeWithZeroCash(t, f, day)
	seal(t, f, day)
	f.SetNow(at("2026-11-02", 0).Add(-time.Second))
	before := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "red_packets", "red_packet_sales", "sale_payments", "performance_entries", "audit_log")
	r := f.HTTP(t, new(f.MustCaller(f.Owner)), "issue_red_packet", redPacketSale(f))
	if r.Status != http.StatusConflict || r.Detail() != "该营业日已封账（"+day+"）" {
		t.Fatalf("issue_red_packet = %d %v", r.Status, r.Body)
	}
	if after := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "red_packets", "red_packet_sales", "sale_payments", "performance_entries", "audit_log"); after != before {
		t.Fatal("封账后的红包、收款或业绩发生了变化")
	}
}

// 已锁定的结算月同样不能再新增卖红包的收款和业绩。
func TestIssueRedPacketRejectsLockedPayrollMonth(t *testing.T) {
	f := open(t)
	const day = "2026-11-01"
	f.now(day, 12)
	if _, err := f.Pool.Exec(t.Context(), `INSERT INTO commission_settlements (tenant_id,store_id,month,settled_by,settled_at) VALUES ($1,$2,'2026-11-01',$3,now())`,
		f.Res.TenantID, f.Res.StoreID, f.Res.OwnerID); err != nil {
		t.Fatal(err)
	}
	before := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "red_packets", "red_packet_sales", "sale_payments", "performance_entries", "audit_log")
	r := f.HTTP(t, new(f.MustCaller(f.Owner)), "issue_red_packet", redPacketSale(f))
	want := "2026-11 已经锁定，不能再记账，请按新营业日重试"
	if r.Status != http.StatusConflict || r.Detail() != want {
		t.Fatalf("issue_red_packet = %d %v", r.Status, r.Body)
	}
	if after := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "red_packets", "red_packet_sales", "sale_payments", "performance_entries", "audit_log"); after != before {
		t.Fatal("锁月后的红包、收款或业绩发生了变化")
	}
}
