package orders_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// open_order 在封账前发出、等顾客锁期间跨过营业日终点并完成封账：拿到锁后按重新读到的营业日查封账，单和规则快照都不落库。
func TestOpenOrderRechecksSealedDayAfterCustomerLock(t *testing.T) {
	s := open(t)
	d1 := dayAt("2026-10-01")
	s.SetNow(d1)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	cutoff, err := settings.BusinessDayDeadline(t.Context(), dbgen.New(tx), s.Res.StoreID, settings.Date(d1))
	if err != nil {
		t.Fatal(err)
	}
	dbtest.Rollback(t, tx)
	// 在营业日终点前一秒发起开单；锁住顾客行模拟请求在等另一个事务的顾客锁。
	s.SetNow(cutoff.Add(-time.Second))
	held := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, held, "SELECT id FROM customers WHERE id=$1 FOR NO KEY UPDATE", s.customer)
	caller := s.MustCaller(s.Owner)
	in := orders.OpenOrderInput{CustomerID: &s.customer, Gender: "female", Items: []orders.OrderItemInput{s.line(1)}}
	opened := make(chan optest.Result, 1)
	go func() { opened <- s.HTTP(t, &caller, "open_order", in) }()
	optest.AssertWaiting(t, s.Pool, opened, 1)
	// 时间跨过营业日终点；新营业日已开始，旧营业日先日结再封账。
	s.SetNow(cutoff.Add(time.Second))
	s.call("close_day", map[string]any{"date": "2026-10-01", "cash_counted": "0", "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0"}, 200)
	s.call("seal_day", map[string]any{"date": "2026-10-01"}, 200)
	before := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "orders", "order_items", "order_item_positions", "settings_snapshots", "audit_log")
	dbtest.Commit(t, held)
	result := optest.WaitResult(t, opened, http.StatusConflict)
	if want := "该营业日已封账（2026-10-01）"; result.Detail() != want {
		t.Fatalf("detail = %q want %q", result.Detail(), want)
	}
	if after := dbtest.Snapshot(t, s.Pool, s.Res.TenantID, "orders", "order_items", "order_item_positions", "settings_snapshots", "audit_log"); after != before {
		t.Fatal("被拒的开单写入了单、项目或规则快照")
	}
	// 同一请求用锁后的新营业日重试即可成功，单据归入 10-02。
	retry := s.Call(t, s.Owner, "open_order", in, 200).Body
	if retry["business_date"] != "2026-10-02" {
		t.Fatal(retry)
	}
}
