package ops_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

type repairSafeInput struct {
	Limit           int    `json:"limit,omitempty" minimum:"1" maximum:"100"`
	IncludeInactive bool   `json:"include_inactive,omitempty"`
	Status          string `json:"status,omitempty" enum:"open,paid"`
	Date            string `json:"date,omitempty" format:"date"`
	Note            string `json:"note,omitempty"`
}

type repairRedLineInput struct {
	ID         int          `json:"id,omitempty"`
	OrderID    uuid.UUID    `json:"order_id,omitempty" format:"uuid"`
	CustomerID uuid.UUID    `json:"customer_id,omitempty" format:"uuid"`
	CustomerNo int          `json:"customer_no,omitempty"`
	CardID     uuid.UUID    `json:"card_id,omitempty" format:"uuid"`
	CardNo     int          `json:"card_no,omitempty"`
	Price      int          `json:"price,omitempty"`
	Amount     money.Amount `json:"amount,omitempty"`
	Balance    int          `json:"balance,omitempty"`
	Discount   int          `json:"discount,omitempty"`
	Fee        int          `json:"fee,omitempty"`
	Phone      string       `json:"phone,omitempty" pattern:"^1[0-9]{10}$"`
}

func TestToolCallRepairHealsSafeUnambiguousFormats(t *testing.T) {
	reg := newRegistry(t)
	var got repairSafeInput
	ops.Register(reg, ops.Operation[repairSafeInput, out]{
		Name: "list_safe_items", Summary: "查询", Kind: ops.Read, Permission: ops.LoggedIn, AI: ops.AIDirect, Phased: true,
		Handle: func(_ context.Context, _ ops.Env, in *repairSafeInput) (*out, error) {
			got = *in
			return &out{}, nil
		},
	})
	caller := ops.Caller{TenantID: uuid.New(), StoreID: uuid.New(), StaffID: uuid.New()}

	raw := json.RawMessage("\xef\xbb\xbf```json\n{\n  \"limit\": \"25\",\n  \"include_inactive\": \"true\",\n  \"status\": \" open \",\n  \"date\": \" 2026-11-05 \",\n  \"note\": \"keep, } untouched\",\n}\n```")
	if _, err := reg.CallTool(context.Background(), caller, "list_safe_items", raw); err != nil {
		t.Fatalf("CallTool failed on repairable syntax/scalars: %v", err)
	}
	if got.Limit != 25 || !got.IncludeInactive || got.Status != "open" || got.Date != "2026-11-05" || got.Note != "keep, } untouched" {
		t.Fatalf("got = %+v", got)
	}

	// 模糊写法（非 true/false、小数串或带单位数字串）不做猜测，严格拒绝。
	for name, bad := range map[string]string{
		"bool_yes":      `{"include_inactive":"yes"}`,
		"bool_one":      `{"include_inactive":"1"}`,
		"int_decimal":   `{"limit":"25.0"}`,
		"int_unit":      `{"limit":"25条"}`,
		"int_leading_0": `{"limit":"025"}`,
		"enum_case":     `{"status":"OPEN"}`,
		"broken_json":   `{"limit":25`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := reg.CallTool(context.Background(), caller, "list_safe_items", json.RawMessage(bad))
			var toolErr *ops.ToolError
			if !errors.As(err, &toolErr) {
				t.Fatalf("bad=%s: err = %v, want *ops.ToolError", bad, err)
			}
		})
	}
}

// 绝对红线：任何金额（price/amount/balance/discount/fee）、卡号/卡编号（card_no/card_id）、
// 顾客编号/手机号（customer_id/customer_no/phone）或业务主键（id/order_id）畸形时绝不自动规整或类型转换，必须严格拒绝。
func TestToolCallRepairNeverModifiesMoneyCardCustomerOrPrimaryKeys(t *testing.T) {
	reg := newRegistry(t)
	called := false
	ops.Register(reg, ops.Operation[repairRedLineInput, out]{
		Name: "check_red_lines", Summary: "检查红线", Kind: ops.Read, Permission: ops.LoggedIn, AI: ops.AIDirect, Phased: true,
		Handle: func(_ context.Context, _ ops.Env, _ *repairRedLineInput) (*out, error) {
			called = true
			return &out{}, nil
		},
	})
	caller := ops.Caller{TenantID: uuid.New(), StoreID: uuid.New(), StaffID: uuid.New()}
	validUUID := uuid.NewString()

	cases := map[string]string{
		"money_price_string":          `{"price":"100"}`,
		"money_amount_number":         `{"amount":100}`,
		"money_amount_spaces":         `{"amount":" 100.00 "}`,
		"money_amount_currency":       `{"amount":"¥100"}`,
		"money_balance_string":        `{"balance":"500"}`,
		"money_discount_string":       `{"discount":"20"}`,
		"money_fee_string":            `{"fee":"10"}`,
		"card_no_string":              `{"card_no":"88001"}`,
		"card_id_spaces":              `{"card_id":" ` + validUUID + ` "}`,
		"customer_id_spaces":          `{"customer_id":" ` + validUUID + ` "}`,
		"customer_no_string":          `{"customer_no":"10086"}`,
		"phone_spaces":                `{"phone":" 13800138000 "}`,
		"primary_key_id_string":       `{"id":"42"}`,
		"primary_key_order_id_spaces": `{"order_id":" ` + validUUID + ` "}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			called = false
			_, err := reg.CallTool(context.Background(), caller, "check_red_lines", json.RawMessage(payload))
			var toolErr *ops.ToolError
			if !errors.As(err, &toolErr) {
				t.Fatalf("payload=%s: err = %v, want *ops.ToolError (must reject malformed sensitive field)", payload, err)
			}
			if called {
				t.Fatalf("payload=%s: handler must not be called", payload)
			}
		})
	}
}
