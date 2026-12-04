package perm_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// 工单 #491：AI 通道的「永远没有完整手机号」按 ops.FullPhone 判断，它必须就是权限表里的 customer.full_phone。
func TestFullPhonePermissionIsTheOneTheAIChannelDenies(t *testing.T) {
	if perm.CustomerFullPhone != ops.FullPhone || string(ops.FullPhone) != "customer.full_phone" {
		t.Fatalf("perm.CustomerFullPhone = %q, ops.FullPhone = %q", perm.CustomerFullPhone, ops.FullPhone)
	}
}
