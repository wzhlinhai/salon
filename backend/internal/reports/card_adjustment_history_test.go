package reports_test

import (
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

func (f *fixture) cardReportBoth(from, to string) map[string]any {
	f.t.Helper()
	caller := f.MustCaller(f.Owner)
	var first map[string]any
	for _, ch := range f.Channels() {
		r := ch.Call(f.t, caller, "get_card_report", map[string]any{"from": from, "to": to})
		if r.Status != 200 {
			f.t.Fatal(ch.Name, r)
		}
		if first != nil && !reflect.DeepEqual(first, r.Body) {
			f.t.Fatal("HTTP and AI card reports differ")
		}
		first = r.Body
	}
	assertCardTotals(f.t, first["rows"].([]any), first["totals"].(map[string]any))
	return first
}

func TestCardReportTypeAdjustmentsAndUpgrades(t *testing.T) {
	f := open(t)
	customer := f.customer("顾客甲", "13800000031", nil)
	newType := func(name string) uuid.UUID {
		return id(f.call("create_card_type", map[string]any{"name": name, "kind": "stored_value", "validity_kind": "none"}, 200)["id"])
	}
	b, c := newType("B类"), newType("C类")
	f.now("2026-11-02", 12)
	card := f.openCard(customer, f.stored, "100.00", "0", payment("cash", "100.00"))
	before := f.cardReportBoth("2026-11-02", "2026-11-02")
	adjust := func(to uuid.UUID) {
		f.call("adjust_card", map[string]any{"card_id": card["id"], "card_type_id": to, "reason": "更正类型"}, 200)
	}
	f.now("2026-11-03", 12)
	adjust(b)
	if after := f.cardReportBoth("2026-11-02", "2026-11-02"); !reflect.DeepEqual(before, after) {
		t.Errorf("adjustment rewrote the opening day: %v", after)
	}
	f.now("2026-11-04", 12)
	f.call("upgrade_card", map[string]any{"card_id": card["id"], "to_type_id": c, "principal": "10.00", "bonus": "0", "sales_staff_ids": []any{f.Res.OwnerID}, "payments": []any{payment("cash", "10.00")}}, 200)
	f.now("2026-11-05", 12)
	adjust(b)
	f.now("2026-11-06", 12)
	f.call("recharge_card", map[string]any{"card_id": card["id"], "principal": "50.00", "bonus": "0", "sales_staff_ids": []any{f.Res.OwnerID}, "payments": []any{payment("cash", "50.00")}}, 200)
	for _, tc := range []struct{ day, name, balance string }{
		{"2026-11-02", "储值卡", "100.00"},
		{"2026-11-03", "B类", "100.00"},
		{"2026-11-04", "C类", "110.00"},
		{"2026-11-05", "B类", "110.00"},
		{"2026-11-06", "B类", "160.00"},
	} {
		rows := f.cardReportBoth(tc.day, tc.day)["rows"].([]any)
		row := cardRowByName(rows, tc.name)
		if row == nil || row["ending_balance"] != tc.balance {
			t.Errorf("%s ending by type = %v, want %s %s", tc.day, rows, tc.name, tc.balance)
		}
	}
	// 同一营业日内改卡种，消费和退卡仍归各自发生时的类型。
	f.checkout(f.order(customer, []uuid.UUID{f.staffA}, true, "female", f.item), f.cardPayment(id(card["id"]), "100.00"))
	adjust(c)
	quote := f.call("preview_card_refund", map[string]any{"card_id": card["id"]}, 200)
	f.call("refund_card", map[string]any{"card_id": card["id"], "method": "cash", "amount": quote["amount"]}, 200)
	rows := f.cardReportBoth("2026-11-02", "2026-11-06")["rows"].([]any)
	aRow, bRow, cRow := cardRowByName(rows, "储值卡"), cardRowByName(rows, "B类"), cardRowByName(rows, "C类")
	if aRow["open_principal"] != "100.00" || bRow["recharge_principal"] != "50.00" || bRow["consumed_principal"] != "100.00" || cRow["refund_amount"] != "60.00" || cRow["refund_count"] != float64(1) {
		t.Fatal(rows)
	}
}

func TestCardReportCountTypeAdjustment(t *testing.T) {
	f := open(t)
	customer := f.customer("顾客乙", "13800000032", nil)
	b := id(f.call("create_card_type", map[string]any{"name": "新版次卡", "kind": "count", "validity_kind": "none", "items": []any{map[string]any{"item_id": f.item, "paid_count": 10, "gift_count": 0, "unit_price": "30.00"}}}, 200)["id"])
	card := f.openCard(customer, f.count, "0", "0", payment("cash", "300"))
	order := f.order(customer, []uuid.UUID{f.staffA}, true, "female", f.item)
	f.checkout(order, f.countPayment(id(card["id"]), id(f.line(order, 0)["id"]), "100.00"))
	f.now("2026-11-03", 12)
	f.call("adjust_card", map[string]any{"card_id": card["id"], "card_type_id": b, "reason": "换卡种"}, 200)
	old := f.cardReportBoth("2026-11-02", "2026-11-02")["rows"].([]any)
	row := cardRowByName(old, "次卡")
	if row["count_used"] != float64(1) || row["count_amount"] != "100.00" || row["ending_counts"] != float64(9) {
		t.Errorf("wrong original card type: %v", old)
	}
	rows := f.cardReportBoth("2026-11-02", "2026-11-03")["rows"].([]any)
	original := cardRowByName(rows, "次卡")
	changed := cardRowByName(rows, "新版次卡")
	if original["count_used"] != float64(1) || original["ending_counts"] != float64(0) || changed["ending_counts"] != float64(9) || changed["count_used"] != float64(0) {
		t.Fatal(rows)
	}
}

func TestCardReportGiftOnlyAndNoLedger(t *testing.T) {
	f := open(t)
	customer := f.customer("顾客丙", "13800000033", nil)
	// 没有流水的卡不能凭当前卡种产生一笔开卡，零收款的赠送卡则有开卡流水。
	tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO cards (tenant_id,store_id,customer_id,card_type_id,opened_at,created_by)
        VALUES ($1,$2,$3,$4,clock_timestamp(),$5)`, f.Res.TenantID, f.Res.StoreID, customer, f.stored, f.Res.OwnerID)
	dbtest.Commit(t, tx)
	if rows := f.cardReportBoth("2026-11-02", "2026-11-03")["rows"].([]any); len(rows) != 0 {
		t.Fatal(rows)
	}
	card := f.openCard(customer, f.stored, "0", "10.00")
	typ := f.call("create_card_type", map[string]any{"name": "更正后", "kind": "stored_value", "validity_kind": "none"}, 200)
	f.now("2026-11-03", 12)
	f.call("adjust_card", map[string]any{"card_id": card["id"], "card_type_id": typ["id"], "reason": "更正类型"}, 200)
	f.call("adjust_card", map[string]any{"card_id": card["id"], "bonus": "15.00", "reason": "更正赠送金"}, 200)
	got := f.cardReportBoth("2026-11-02", "2026-11-03")
	rows := got["rows"].([]any)
	orig, changed := cardRowByName(rows, "储值卡"), cardRowByName(rows, "更正后")
	if orig["open_count"] != float64(1) || orig["open_principal"] != "0.00" || orig["open_bonus"] != "10.00" || changed["ending_balance"] != "15.00" {
		t.Fatal(rows)
	}
	for _, scope := range []string{"other store", "other tenant"} {
		caller := f.MustCaller(f.Owner)
		if scope == "other store" {
			caller.StoreID = uuid.New()
		} else {
			caller.TenantID = uuid.New()
		}
		for _, ch := range f.Channels() {
			result := ch.Call(t, caller, "get_card_report", map[string]any{"from": "2026-11-02", "to": "2026-11-03"})
			if result.Status != 200 || len(result.Body["rows"].([]any)) != 0 {
				t.Fatal(scope, ch.Name, result)
			}
		}
	}
}
