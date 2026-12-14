package cards

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/money"
)

func TestTransferSourceBalanceMustMatchCardKind(t *testing.T) {
	amount, err := money.FromFen(100)
	if err != nil {
		t.Fatal(err)
	}
	in := &TransferCardBalanceInput{Principal: amount, Bonus: amount}
	to := &Card{Kind: StoredValue}
	// 相同的两项余额在储值卡和套餐上合法，在历史次卡上只能核对后更正。
	for _, kind := range []string{StoredValue, Package, CountCard} {
		from := &Card{Kind: kind, Principal: amount, Bonus: amount}
		err := checkTransferCards(from, to, in)
		if kind == CountCard {
			if err == nil || err.Error() != "次卡本金和赠送金必须为零" {
				t.Fatalf("count card: %v", err)
			}
		} else if err != nil {
			t.Fatal(kind, err)
		}
	}
}
