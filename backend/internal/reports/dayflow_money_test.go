package reports_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dayflow"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

// 连库覆盖 dayflow 的每一种来源至少一笔，跨两个营业日：日结的 preview_day_close 与营业报表的 get_business_report 取到同一份资金。
func TestDayMoneyFlowsCoversEverySourceAcrossTwoDays(t *testing.T) {
	f := open(t)
	customer := f.customer("口径顾客", "13800000011", nil)

	day1 := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)

	// 11-02：结账（现金+卡本金/赠送金拆分）、售卡（开卡）、挂账还款、退卡、售后退款（现金+退回卡本金）。
	f.now("2026-11-02", 12)
	card := f.openCard(customer, f.stored, "200.00", "20.00", payment("cash", "200"))
	paid := f.checkout(f.order(customer, []uuid.UUID{f.staffA}, true, "female", f.item), f.cardPayment(id(card["id"]), "50"), payment("cash", "50"))
	// 开卡售卖本身是一笔 sale；赎回一张当天前开的卡走卡退款。
	refundCard := f.openCard(customer, f.stored, "80.00", "0", payment("cash", "80"))
	quote := f.call("preview_card_refund", map[string]any{"card_id": refundCard["id"]}, 200)
	f.call("refund_card", map[string]any{"card_id": refundCard["id"], "amount": quote["amount"], "method": "cash"}, 200)
	// 一笔部分现金退款（售后退款来源）。
	refund := f.call("create_aftersale", map[string]any{"order_id": paid["id"], "type": "partial_refund", "reason": "现金退款", "refund_lines": []any{payment("cash", "10.00")}}, 200)
	f.call("approve_aftersale", map[string]any{"id": refund["id"]}, 200)
	// 一笔尚未批准的售后单不算资金流（只查 approved 的售后退款）。
	f.call("create_aftersale", map[string]any{"order_id": paid["id"], "type": "partial_refund", "reason": "待批退款", "refund_lines": []any{payment("cash", "5.00")}}, 200)
	// 挂账后当天还款。
	debtPaid := f.checkout(f.order(customer, []uuid.UUID{f.staffB}, false, "male", f.loose), payment("debt", "40"))
	debtID := id(paymentOf(t, debtPaid, "debt")["debt_id"])
	f.call("repay_debt", map[string]any{"debt_id": debtID, "amount": "15.00", "method": "wechat"}, 200)

	// 11-03：当天结账 + 当天撤单（void 来源，含拆卡）。
	f.now("2026-11-03", 12)
	toVoid := f.checkout(f.order(customer, []uuid.UUID{f.staffA}, false, "female", f.item, f.goods), f.cardPayment(id(card["id"]), "30"), payment("cash", "120"))
	f.call("void_order", map[string]any{"order_id": toVoid["id"], "reason": "录错"}, 200)
	f.checkout(f.order(customer, []uuid.UUID{f.staffB}, true, "male", f.goods), payment("unionpay", "50"))

	// 连库读原始行（同一个租户只读事务），确认六个来源都在、覆盖两个营业日。
	tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	rows, err := dayflow.LoadRows(t.Context(), dbgen.New(tx), f.Res.StoreID, day1, day2)
	dbtest.Rollback(t, tx)
	if err != nil {
		t.Fatal(err)
	}
	found := map[dayflow.Source]map[string]bool{}
	for _, row := range rows {
		day := row.Day.Format(time.DateOnly)
		if found[row.Source] == nil {
			found[row.Source] = map[string]bool{}
		}
		found[row.Source][day] = true
	}
	want := map[dayflow.Source]string{
		dayflow.SourceCheckout: "2026-11-02", dayflow.SourceDebtRepayment: "2026-11-02", dayflow.SourceSale: "2026-11-02",
		dayflow.SourceCardRefund: "2026-11-02", dayflow.SourceAftersaleRefund: "2026-11-02", dayflow.SourceVoid: "2026-11-03",
	}
	for source, day := range want {
		if !found[source][day] {
			t.Fatalf("source %s missing on %s: %v", source, day, found[source])
		}
	}
	if len(found) != len(want) {
		t.Fatalf("sources = %v", found)
	}

	// 日结预览和营业报表在同一份资金口径下逐字段一致，且两天都有数据。
	report := f.call("get_business_report", map[string]any{"from": "2026-11-02", "to": "2026-11-03", "granularity": "day"}, 200)
	for _, raw := range report["rows"].([]any) {
		row := raw.(map[string]any)
		day := row["period"].(string)
		closing := f.call("preview_day_close", map[string]any{"date": day}, 200)
		for _, pair := range [][2]string{{"on_site", "on_site"}, {"non_site", "non_site"}} {
			rowLines, _ := json.Marshal(row[pair[0]])
			closingLines, _ := json.Marshal(closing[pair[1]])
			if string(rowLines) != string(closingLines) {
				t.Fatalf("%s %s: report %s vs closing %s", day, pair[0], rowLines, closingLines)
			}
		}
	}
	// 报表与服务端只读接口取到的日资金流也一致。
	tx = dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	rows, err = dayflow.LoadRows(t.Context(), dbgen.New(tx), f.Res.StoreID, day1, day2)
	dbtest.Rollback(t, tx)
	if err != nil {
		t.Fatal(err)
	}
	days, err := dayflow.Build(rows, []time.Time{day1, day2})
	if err != nil {
		t.Fatal(err)
	}
	byDay := map[string]dayflow.Day{}
	for _, d := range days {
		byDay[d.Date] = d
	}
	first := byDay["2026-11-02"]
	if first.SalesRevenue.String() != "280.00" || first.DebtRepayment.String() != "15.00" || first.AftersaleRefund.String() != "10.00" {
		// 售卡：200 开卡 + 80 退卡前另一张开卡 = 280 正收款；退卡 80 记负在卡退款，不作为销售小计。
		t.Fatalf("day1 subtotals = %+v", first)
	}
	var cash, cardPrincipal string
	for _, m := range first.OnSite {
		if m.Method == "cash" {
			cash = m.Amount.String()
		}
	}
	for _, m := range first.NonSite {
		if m.Method == "card_principal" {
			cardPrincipal = m.Amount.String()
		}
	}
	// 现金 = 开卡 200 + 结账 50 - 退卡 80 - 售后退款 10 + 开卡 80 = 240；卡本金净额 = 50 - 0 售后退卡本金（本次只退现金） = 50。
	if cash != "240.00" || cardPrincipal != "50.00" {
		t.Fatalf("day1 cash=%s card_principal=%s; day=%+v", cash, cardPrincipal, first)
	}
}
