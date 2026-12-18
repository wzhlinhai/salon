package aftersales_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/payrollmonth"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 月末最后一秒发起的部分退款审批卡在原单行锁上，跨月后工资月已锁定：拿到锁后复查锁月，退款、卡流水和业绩冲回都不落库。
func TestApproveAftersaleRechecksMonthAfterOrderLock(t *testing.T) {
	f := open(t)
	day := settings.Date(time.Now())
	m := time.Date(day.Year(), day.Month()-4, 1, 0, 0, 0, 0, time.UTC)
	for _, table := range []string{"stores", "staff"} {
		if _, err := f.Pool.Exec(t.Context(), "UPDATE "+table+" SET created_at=$1", m.Add(12*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	last := payrollmonth.Of(m).Last()
	tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	cutoff, err := settings.BusinessDayDeadline(t.Context(), dbgen.New(tx), f.Res.StoreID, last)
	dbtest.Rollback(t, tx)
	if err != nil {
		t.Fatal(err)
	}
	f.SetNow(cutoff.Add(-time.Hour))
	order := f.paidOrder(payment("cash", "100"))
	created := f.create(id(order["id"]), "partial_refund", "跨月退款", payment("cash", "30"))
	aid := id(created["id"])
	f.SetNow(cutoff.Add(-time.Second))
	held := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	dbtest.Exec(t, held, "SELECT id FROM orders WHERE id=$1 FOR NO KEY UPDATE", order["id"])
	caller := f.MustCaller(f.Owner)
	approved := make(chan optest.Result, 1)
	go func() { approved <- f.HTTP(t, &caller, "approve_aftersale", map[string]any{"id": aid}) }()
	optest.AssertWaiting(t, f.Pool, approved, 1)
	f.SetNow(cutoff.Add(time.Second))
	f.Call(t, f.Owner, "lock_payroll_month", map[string]any{"month": month(m)}, 200)
	before := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "aftersales", "aftersale_events", "aftersale_refunds", "orders", "order_payments", "cards", "card_ledger", "performance_entries", "ai_inbox_events", "ai_outbox", "audit_log")
	dbtest.Commit(t, held)
	result := optest.WaitResult(t, approved, http.StatusConflict)
	if want := month(m) + " 已经锁定，不能再记账，请按新营业日重试"; result.Detail() != want {
		t.Fatalf("detail = %q want %q", result.Detail(), want)
	}
	if after := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "aftersales", "aftersale_events", "aftersale_refunds", "orders", "order_payments", "cards", "card_ledger", "performance_entries", "ai_inbox_events", "ai_outbox", "audit_log"); after != before {
		t.Fatal("被拒的审批写入了售后、退款或业绩记录")
	}
	// 对照：同一时刻、同一操作在新店里不锁月时成功，排除权限、窗口、审批人、卡状态等其他规则返回同样提示的可能。
	c2 := open(t)
	for _, table := range []string{"stores", "staff"} {
		if _, err := c2.Pool.Exec(t.Context(), "UPDATE "+table+" SET created_at=$1", m.Add(12*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	c2.SetNow(cutoff.Add(-time.Hour))
	order2 := c2.paidOrder(payment("cash", "100"))
	created2 := c2.create(id(order2["id"]), "partial_refund", "对照退款", payment("cash", "30"))
	if r := c2.Call(t, c2.Owner, "approve_aftersale", map[string]any{"id": created2["id"]}, 200); r.Body["status"] != "approved" {
		t.Fatal(r)
	}
}

func month(m time.Time) string { return m.Format("2006-01") }
