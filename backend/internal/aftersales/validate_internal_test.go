package aftersales

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// validateRefundLines 的拒绝分支（不经过 HTTP schema）：现场方式可退、挂账/团购等非现场方式不是退款方式，返回 ToolError 带可读提示。
func TestValidateRefundLinesRejectsNonOnSiteMethods(t *testing.T) {
	state := &refundState{cardPaid: map[uuid.UUID]money.Total{}, cardRefunded: map[uuid.UUID]money.Total{}}
	state.base = (money.Total{}).AddProduct(moneyAmount(t, "100.00"), 1)
	state.remaining = state.base
	for _, method := range []string{"cash", "unionpay", "wechat", "alipay"} {
		if _, err := validateRefundLines("full_refund", []RefundLine{{Method: method, Amount: moneyAmount(t, "100.00")}}, state); err != nil {
			t.Fatalf("%s on-site refund rejected: %v", method, err)
		}
	}
	for _, method := range []string{"debt", "groupbuy", "red_packet", "count"} {
		_, err := validateRefundLines("full_refund", []RefundLine{{Method: method, Amount: moneyAmount(t, "100.00")}}, state)
		var te *ops.ToolError
		if !errors.As(err, &te) || !strings.Contains(err.Error(), "退款方式只能是现金、银联、微信、支付宝或卡本金") {
			t.Fatalf("%s: err = %v, want ToolError with readable method message", method, err)
		}
		if ops.StatusOf(err) != 422 {
			t.Fatalf("%s status = %d, want 422 (ToolError)", method, ops.StatusOf(err))
		}
	}
}

func moneyAmount(t *testing.T, s string) money.Amount {
	t.Helper()
	var a money.Amount
	if err := a.Scan(s); err != nil {
		t.Fatal(err)
	}
	return a
}
