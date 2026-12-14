package closing_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 开卡在午夜前拿到共享护栏，等待顾客行锁时跨日；次日日结必须等开卡提交。
func TestCloseWaitsForCardOpening(t *testing.T) {
	f := open(t)
	const day = "2026-11-01"
	f.now(day, 12)
	f.openCard("23.00", "0.00", payment("cash", "23"))
	f.SetNow(at("2026-11-02", 0).Add(-time.Second))
	held := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	dbtest.Exec(t, held, "SELECT id FROM customers WHERE id=$1 FOR NO KEY UPDATE", f.customer)
	caller := f.MustCaller(f.Owner)
	opening := map[string]any{"customer_id": f.customer, "card_type_id": f.cardType, "principal": "100", "bonus": "0", "sales_staff_ids": []any{f.Res.OwnerID}, "payments": []any{payment("cash", "100")}}
	sale := make(chan optest.Result, 1)
	go func() { sale <- f.HTTP(t, &caller, "open_card", opening) }()
	optest.AssertWaiting(t, f.Pool, sale, 1)
	f.SetNow(at("2026-11-02", 0).Add(time.Second))
	closeInput := map[string]any{"date": day, "cash_counted": "123", "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0"}
	closing := make(chan optest.Result, 1)
	go func() { closing <- f.HTTP(t, &caller, "close_day", closeInput) }()
	optest.AssertWaiting(t, f.Pool, closing, 2)
	dbtest.Commit(t, held)
	optest.WaitResult(t, sale, 200)
	saved := optest.WaitResult(t, closing, 200).Body["system"].(map[string]any)
	seal(t, f, day)
	if cash := figure(t, saved, "on_site", "cash"); cash != "123.00" || cash != figure(t, preview(t, f, day), "on_site", "cash") {
		t.Fatalf("封账快照和实收不一致：%s", cash)
	}
}

func TestCardSalesRejectSealedBusinessDay(t *testing.T) {
	f := open(t)
	const day = "2026-11-01"
	f.now(day, 12)
	card := f.openCard("23.00", "0.00", payment("cash", "23"))
	f.now("2026-11-02", 1)
	f.call("close_day", map[string]any{"date": day, "cash_counted": "23", "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0"})
	seal(t, f, day)
	// 模拟排队后才拿到共享锁的旧请求，env.Now 仍然是前一天。
	f.SetNow(at("2026-11-02", 0).Add(-time.Second))
	before := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "cards", "card_ledger", "sale_payments", "performance_entries")
	for _, tc := range []struct {
		op string
		in map[string]any
	}{
		{"open_card", map[string]any{"customer_id": f.customer, "card_type_id": f.cardType}},
		{"recharge_card", map[string]any{"card_id": card["id"]}},
	} {
		tc.in["principal"] = "100"
		tc.in["bonus"] = "0"
		tc.in["sales_staff_ids"] = []any{f.Res.OwnerID}
		tc.in["payments"] = []any{payment("cash", "100")}
		r := f.HTTPWithToken(t, f.Owner, tc.op, tc.in)
		if r.Status != http.StatusConflict || r.Detail() != "该营业日已封账（"+day+"）" {
			t.Errorf("%s: %d %s", tc.op, r.Status, r.Detail())
		}
	}
	if dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "cards", "card_ledger", "sale_payments", "performance_entries") != before {
		t.Fatal("封账后的卡和收款已变化")
	}
}
