package performance_test

import (
	"slices"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/performance"
)

// 分组名单只来自业绩分组表：现金组是 cash、unionpay、wechat、alipay、debt（不含 groupbuy、红包、卡、扣次），卡组只有卡本金和卡赠送金。
func TestMethodsInGroupFromSingleTable(t *testing.T) {
	if got, want := performance.MethodsInGroup("cash"), []string{"cash", "unionpay", "wechat", "alipay", "debt"}; !slices.Equal(got, want) {
		t.Fatalf("cash group = %v want %v", got, want)
	}
	if got, want := performance.MethodsInGroup("card"), []string{"card_principal", "card_bonus"}; !slices.Equal(got, want) {
		t.Fatalf("card group = %v want %v", got, want)
	}
	if got := performance.MethodsInGroup("unknown"); len(got) != 0 {
		t.Fatalf("unknown group = %v", got)
	}
}
