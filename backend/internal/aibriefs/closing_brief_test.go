package aibriefs_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func buildClosingFacts(t *testing.T, shop *optest.Shop, businessDate, now time.Time) *aibriefs.ClosingBriefFacts {
	t.Helper()
	return inTenant(t, shop, func(q *dbgen.Queries) (*aibriefs.ClosingBriefFacts, error) {
		return aibriefs.BuildClosingBriefFacts(context.Background(), q, shop.Res.StoreID, businessDate, now)
	})
}

func closingBusinessDate(t *testing.T) time.Time {
	t.Helper()
	return at("2026-11-27", 10, 0)
}

func TestClosingBriefNoBusiness(t *testing.T) {
	shop := open(t)
	now := closingBusinessDate(t)
	if facts := buildClosingFacts(t, shop, now, now); facts != nil {
		t.Fatalf("facts = %+v", facts)
	}
}

func TestClosingBriefNotClosed(t *testing.T) {
	shop := open(t)
	createDigestOrderDay(t, shop, "2026-11-26")
	now := closingBusinessDate(t)
	facts := buildClosingFacts(t, shop, now, now)
	if facts == nil || !facts.HadBusiness || facts.Closed || facts.BusinessDate != "2026-11-26" {
		t.Fatalf("facts = %+v", facts)
	}
}

func TestClosingBriefDifference(t *testing.T) {
	shop := open(t)
	createDigestBusinessDay(t, shop, "2026-11-26", "90.00")
	now := closingBusinessDate(t)
	facts := buildClosingFacts(t, shop, now, now)
	if facts == nil || !facts.Closed || len(facts.Differences) != 1 || facts.Differences[0].Amount.String() != "-10.00" {
		t.Fatalf("facts = %+v", facts)
	}
}

func TestClosingBriefClosedClean(t *testing.T) {
	shop := open(t)
	createDigestBusinessDay(t, shop, "2026-11-26", "100.00")
	now := closingBusinessDate(t)
	if facts := buildClosingFacts(t, shop, now, now); facts != nil {
		t.Fatalf("facts = %+v", facts)
	}
}

func TestClosingBriefVoidCount(t *testing.T) {
	shop := open(t)
	order := createDigestOrderDay(t, shop, "2026-11-26")
	shop.SetNow(at("2026-11-26", 13, 0))
	shop.Call(t, shop.Owner, "void_order", map[string]any{"order_id": order, "reason": "测试"}, 200)
	shop.SetNow(at("2026-11-27", 8, 0))
	shop.Call(t, shop.Owner, "close_day", map[string]any{
		"date": "2026-11-26", "cash_counted": "0", "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0", "note": nil,
	}, 200)
	now := closingBusinessDate(t)
	facts := buildClosingFacts(t, shop, now, now)
	if facts == nil || facts.VoidCount != 1 {
		t.Fatalf("facts = %+v", facts)
	}
}

func insertDigestUnrecordedCardSale(t *testing.T, shop *optest.Shop, cardID uuid.UUID, day string, amount string) {
	t.Helper()
	dbtest.ExecTenant(t, shop.Pool, shop.Res.TenantID, `INSERT INTO card_ledger (tenant_id,store_id,card_id,kind,principal_before,principal_delta,principal_after,bonus_before,bonus_delta,bonus_after,business_date,actor_id)
		SELECT $1::uuid,$2::uuid,$3::uuid,'open',l.principal_after,$4::numeric,l.principal_after+$4::numeric,l.bonus_after,0,l.bonus_after,$5::date,$6::uuid
		FROM card_ledger l WHERE l.card_id=$3::uuid ORDER BY l.at DESC, l.id DESC LIMIT 1`,
		shop.Res.TenantID, shop.Res.StoreID, cardID, amount, day, shop.Res.OwnerID)
}

func TestClosingBriefUnrecorded(t *testing.T) {
	shop := open(t)
	createDigestBusinessDay(t, shop, "2026-11-26", "110.00")
	cardType := uuid.MustParse(shop.Call(t, shop.Owner, "create_card_type", map[string]any{"name": "汇总储值", "kind": "stored_value", "validity_kind": "none"}, 200).Body["id"].(string))
	customer := uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "汇总卡顾客", "phone": "13800138001"}, 200).Body["customer"].(map[string]any)["id"].(string))
	shop.SetNow(at("2026-11-26", 13, 0))
	cardID := uuid.MustParse(shop.Call(t, shop.Owner, "open_card", map[string]any{
		"customer_id": customer, "card_type_id": cardType, "principal": "10.00", "bonus": "0.00",
		"sales_staff_ids": []any{shop.Res.OwnerID}, "payments": []any{map[string]any{"method": "cash", "amount": "10.00"}},
	}, 200).Body["id"].(string))
	insertDigestUnrecordedCardSale(t, shop, cardID, "2026-11-26", "50.00")
	now := closingBusinessDate(t)
	facts := buildClosingFacts(t, shop, now, now)
	if facts == nil || facts.Unrecorded.Count != 1 || facts.Unrecorded.Amount.String() != "50.00" {
		t.Fatalf("facts = %+v", facts)
	}
}

func insertDigestAudit(t *testing.T, shop *optest.Shop, action string, atTime time.Time) {
	t.Helper()
	dbtest.ExecTenant(t, shop.Pool, shop.Res.TenantID, `INSERT INTO audit_log (tenant_id,store_id,action,target_kind,target_id,actor_id,at) VALUES ($1,$2,$3,'shift',$4,$5,$6)`,
		shop.Res.TenantID, shop.Res.StoreID, action, uuid.New(), shop.Res.OwnerID, pgtype.Timestamptz{Time: atTime, Valid: true})
}

func TestClosingBriefActionCounts(t *testing.T) {
	for _, action := range []string{"adjust_card", "reprice_order_item", "remove_order_item", "set_paid_item_staff"} {
		t.Run(action, func(t *testing.T) {
			shop := open(t)
			createDigestBusinessDay(t, shop, "2026-11-26", "100.00")
			insertDigestAudit(t, shop, action, at("2026-11-26", 15, 0))
			now := closingBusinessDate(t)
			facts := buildClosingFacts(t, shop, now, now)
			if facts == nil {
				t.Fatal("facts missing")
			}
			got := map[string]int{"adjust_card": facts.Actions.AdjustCard, "reprice_order_item": facts.Actions.RepriceOrderItem, "remove_order_item": facts.Actions.RemoveOrderItem, "set_paid_item_staff": facts.Actions.SetPaidItemStaff}
			if got[action] != 1 {
				t.Fatalf("actions = %+v", facts.Actions)
			}
		})
	}
}

func TestClosingBriefBusinessDayBoundary(t *testing.T) {
	shop := open(t)
	shop.SetNow(at("2026-11-25", 12, 0))
	shop.Call(t, shop.Owner, "change_setting", map[string]any{"key": "business_day_end", "value": "03:00", "effective_from": "2026-11-26"}, 200)
	createDigestOrderDay(t, shop, "2026-11-26")
	insertDigestAudit(t, shop, "adjust_card", at("2026-11-27", 1, 0))
	insertDigestAudit(t, shop, "reprice_order_item", at("2026-11-27", 4, 0))
	now := closingBusinessDate(t)
	facts := buildClosingFacts(t, shop, now, now)
	if facts == nil || facts.Actions.AdjustCard != 1 || facts.Actions.RepriceOrderItem != 0 {
		t.Fatalf("actions = %+v", facts)
	}
}

// 给模型的事实里不带为零的次数和金额，日期写成「11月26日」。
func TestClosingBriefJSONOmitsZeros(t *testing.T) {
	shop := open(t)
	createDigestBusinessDay(t, shop, "2026-11-26", "90.00")
	now := closingBusinessDate(t)
	raw, err := json.Marshal(buildClosingFacts(t, shop, now, now))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"business_date":"11月26日","had_business":true,"closed":true,"differences":[{"method":"cash","label":"现金","amount":"-10.00"}]}`
	if string(raw) != want {
		t.Fatalf("facts = %s", raw)
	}
}
