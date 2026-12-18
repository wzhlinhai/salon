package dayflow_test

import (
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/dayflow"
	"github.com/wzhlinhai/salon/backend/internal/money"
)

func day(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

func amounts(list []dayflow.MethodAmount) map[string]string {
	out := map[string]string{}
	for _, m := range list {
		out[m.Method] = m.Amount.String()
	}
	return out
}

func row(source dayflow.Source, d, method, amount string) dayflow.Row {
	return dayflow.Row{Source: source, Day: day(d), Method: method, Amount: amount}
}

// 正负号和归类只在 dayflow：每种来源的符号、空日、不认识的收款方式排序后追加到非现场。
func TestBuildSignsAndUnknownMethods(t *testing.T) {
	rows := []dayflow.Row{
		row(dayflow.SourceCheckout, "2026-11-01", "cash", "100.00"),
		row(dayflow.SourceCheckout, "2026-11-01", "card_principal", "30.00"),
		row(dayflow.SourceCheckout, "2026-11-01", "card_bonus", "10.00"),
		row(dayflow.SourceDebtRepayment, "2026-11-01", "wechat", "20.00"),
		row(dayflow.SourceSale, "2026-11-01", "alipay", "15.00"),
		row(dayflow.SourceCardRefund, "2026-11-01", "unionpay", "5.00"),
		row(dayflow.SourceAftersaleRefund, "2026-11-01", "cash", "7.00"),
		row(dayflow.SourceAftersaleRefund, "2026-11-01", "card_principal", "3.00"),
		row(dayflow.SourceVoid, "2026-11-01", "cash", "2.00"),
		row(dayflow.SourceVoid, "2026-11-01", "card_bonus", "1.00"),
		row(dayflow.SourceCheckout, "2026-11-01", "zzz_future", "4.00"),
		row(dayflow.SourceSale, "2026-11-01", "aaa_future", "6.00"),
	}
	got, err := dayflow.Build(rows, []time.Time{day("2026-11-01"), day("2026-11-02")})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("days = %d", len(got))
	}
	on := amounts(got[0].OnSite)
	if on["cash"] != "91.00" || on["unionpay"] != "-5.00" || on["wechat"] != "20.00" || on["alipay"] != "15.00" || len(on) != 4 {
		t.Fatalf("on_site = %v", got[0].OnSite)
	}
	off := amounts(got[0].NonSite)
	if off["card_principal"] != "27.00" || off["card_bonus"] != "9.00" || off["count"] != "0.00" || off["debt"] != "0.00" || off["groupbuy"] != "0.00" || off["red_packet"] != "0.00" {
		t.Fatalf("non_site = %v", got[0].NonSite)
	}
	var labels []string
	for _, m := range got[0].NonSite {
		labels = append(labels, m.Method)
	}
	wantOrder := []string{"card_principal", "card_bonus", "count", "red_packet", "debt", "groupbuy", "aaa_future", "zzz_future"}
	if len(labels) != len(wantOrder) {
		t.Fatalf("non_site methods = %v", labels)
	}
	for i := range wantOrder {
		if labels[i] != wantOrder[i] {
			t.Fatalf("non_site order = %v want %v", labels, wantOrder)
		}
	}
	// 售卡收款小计对所有 sale 行相加（与原报表 BusinessSalePayments 的合计一致），包括不认识的收款方式；还款、售后退款同样按全来源合计。
	if got[0].SalesRevenue.String() != "21.00" || got[0].DebtRepayment.String() != "20.00" || got[0].AftersaleRefund.String() != "10.00" {
		t.Fatalf("subtotals = %q %q %q", got[0].SalesRevenue, got[0].DebtRepayment, got[0].AftersaleRefund)
	}
	// 空日：全零，现场与非现场方式齐全。
	empty := got[1]
	for _, m := range append(append([]dayflow.MethodAmount{}, empty.OnSite...), empty.NonSite...) {
		if m.Amount.String() != "0.00" {
			t.Fatalf("empty day %s = %s", m.Method, m.Amount)
		}
	}
	if len(empty.OnSite) != 4 || len(empty.NonSite) != 6 {
		t.Fatalf("empty day methods = %d/%d", len(empty.OnSite), len(empty.NonSite))
	}
	if empty.SalesRevenue.String() != "0.00" || empty.DebtRepayment.String() != "0.00" || empty.AftersaleRefund.String() != "0.00" {
		t.Fatal(empty)
	}
}

// 售后退卡本金记在非现场的卡本金，不进现场现金；月内跨营业日各自汇总。
func TestBuildAftersaleCardPrincipalStaysNonSite(t *testing.T) {
	rows := []dayflow.Row{
		row(dayflow.SourceAftersaleRefund, "2026-11-01", "card_principal", "12.34"),
		row(dayflow.SourceAftersaleRefund, "2026-11-02", "card_bonus", "1.00"),
		row(dayflow.SourceCheckout, "2026-11-02", "cash", "0.01"),
	}
	got, err := dayflow.Build(rows, []time.Time{day("2026-11-01"), day("2026-11-02")})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].OnSite[0].Method != "cash" || got[0].OnSite[0].Amount.String() != "0.00" {
		t.Fatalf("aftersale card principal leaked into on_site: %v", got[0].OnSite)
	}
	if amounts(got[0].NonSite)["card_principal"] != "-12.34" {
		t.Fatalf("card principal = %v", got[0].NonSite)
	}
	if got[1].SalesRevenue.String() != "0.00" || got[1].AftersaleRefund.String() != "1.00" || amounts(got[1].NonSite)["card_bonus"] != "-1.00" || amounts(got[1].OnSite)["cash"] != "0.01" {
		t.Fatalf("day2 = %+v", got[1])
	}
	var zero money.Change
	if zero.String() != "0.00" {
		t.Fatal(zero)
	}
}
