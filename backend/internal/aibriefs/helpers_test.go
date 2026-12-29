package aibriefs_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func open(t *testing.T) *optest.Shop {
	t.Helper()
	return optest.OpenShop(t)
}

func at(date string, hour, min int) time.Time {
	d, err := time.ParseInLocation("2006-01-02", date, settings.Location)
	if err != nil {
		panic(err)
	}
	return time.Date(d.Year(), d.Month(), d.Day(), hour, min, 0, 0, settings.Location)
}

func inTenant[T any](t *testing.T, shop *optest.Shop, fn func(q *dbgen.Queries) (T, error)) T {
	t.Helper()
	var out T
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		out, err = fn(q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func createDigestOrderDay(t *testing.T, shop *optest.Shop, day string) string {
	t.Helper()
	item := uuid.MustParse(shop.Call(t, shop.Owner, "create_item", map[string]any{
		"name": "汇总项目", "price": "100.00", "discountable": true,
		"labor_fee_amount": nil, "labor_fee_percent": nil, "positions": []any{}, "level_prices": []any{},
	}, 200).Body["id"].(string))
	customer := uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "汇总顾客", "phone": "13800138000"}, 200).Body["customer"].(map[string]any)["id"].(string))
	shop.SetNow(at(day, 12, 0))
	order := shop.Call(t, shop.Owner, "open_order", map[string]any{
		"customer_id": customer, "gender": "female", "designated": false,
		"items": []any{map[string]any{"item_id": item, "staff": []any{}}},
	}, 200)
	orderID := order.Body["id"].(string)
	shop.Call(t, shop.Owner, "checkout_orders", map[string]any{
		"orders": []any{map[string]any{"order_id": orderID, "payments": []any{map[string]any{"method": "cash", "amount": "100.00"}}}},
	}, 200)
	return orderID
}

func createDigestBusinessDay(t *testing.T, shop *optest.Shop, day string, cash string) string {
	t.Helper()
	orderID := createDigestOrderDay(t, shop, day)
	shop.SetNow(at(day, 8, 0).AddDate(0, 0, 1))
	shop.Call(t, shop.Owner, "close_day", map[string]any{
		"date": day, "cash_counted": cash, "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0", "note": nil,
	}, 200)
	return orderID
}
