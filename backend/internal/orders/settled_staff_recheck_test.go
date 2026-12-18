package orders_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/payrollmonth"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// set_paid_item_staff 在月末发出、等单行锁期间跨月并锁定工资月：改人的业绩冲回记在当前营业日，拿到锁后必须先查锁月。
func TestSetPaidItemStaffRechecksMonthAfterOrderLock(t *testing.T) {
	s := open(t)
	day := settings.Date(time.Now())
	m := time.Date(day.Year(), day.Month()-4, 1, 0, 0, 0, 0, time.UTC)
	for _, table := range []string{"stores", "staff"} {
		if _, err := s.Pool.Exec(t.Context(), "UPDATE "+table+" SET created_at=$1", m.Add(12*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	last := payrollmonth.Of(m).Last()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	cutoff, err := settings.BusinessDayDeadline(t.Context(), dbgen.New(tx), s.Res.StoreID, last)
	dbtest.Rollback(t, tx)
	if err != nil {
		t.Fatal(err)
	}
	s.SetNow(cutoff.Add(-time.Hour))
	o := s.paid(s.customerOrder(s.line(1, 2, 3)), payment("cash", "150"))
	replacement, _ := s.Hire("跨月接替", "038", "settled-cross-month")
	in := paidStaffInput(id(o["id"]), id(firstLine(o)["id"]), orders.OrderItemStaffInput{Slot: 1, StaffID: replacement}, orders.OrderItemStaffInput{Slot: 2, StaffID: s.employee}, orders.OrderItemStaffInput{Slot: 3, StaffID: s.employee})
	s.SetNow(cutoff.Add(-time.Second))
	held := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, held, "SELECT id FROM orders WHERE id=$1 FOR NO KEY UPDATE", o["id"])
	caller := s.MustCaller(s.Owner)
	changed := make(chan optest.Result, 1)
	go func() { changed <- s.HTTP(t, &caller, "set_paid_item_staff", in) }()
	optest.AssertWaiting(t, s.Pool, changed, 1)
	s.SetNow(cutoff.Add(time.Second))
	s.call("lock_payroll_month", map[string]any{"month": m.Format("2006-01")}, 200)
	before := s.settledStaffSnapshot()
	dbtest.Commit(t, held)
	result := optest.WaitResult(t, changed, http.StatusConflict)
	if want := m.Format("2006-01") + " 已经锁定，不能再记账，请按新营业日重试"; result.Detail() != want {
		t.Fatalf("detail = %q want %q", result.Detail(), want)
	}
	if after := s.settledStaffSnapshot(); after != before {
		t.Fatal("被拒的改人写入了岗位、业绩或审计记录")
	}
	// 对照：同一时刻、同一操作在新店里不锁月时成功，证明拒绝来自锁月检查而非权限、窗口或员工状态等别的规则。
	c2 := open(t)
	for _, table := range []string{"stores", "staff"} {
		if _, err := c2.Pool.Exec(t.Context(), "UPDATE "+table+" SET created_at=$1", m.Add(12*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	c2.SetNow(cutoff.Add(-time.Hour))
	o2 := c2.paid(c2.customerOrder(c2.line(1, 2, 3)), payment("cash", "150"))
	replacement2, _ := c2.Hire("对照接替", "039", "settled-control")
	in2 := paidStaffInput(id(o2["id"]), id(firstLine(o2)["id"]), orders.OrderItemStaffInput{Slot: 1, StaffID: replacement2}, orders.OrderItemStaffInput{Slot: 2, StaffID: c2.employee}, orders.OrderItemStaffInput{Slot: 3, StaffID: c2.employee})
	if r := c2.Call(t, c2.Owner, "set_paid_item_staff", in2, 200); r.Body["id"] != o2["id"] {
		t.Fatal(r)
	}
}
