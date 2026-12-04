package staff

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// TestCanGrantIgnoresChannelRedaction 证明授权上限只看调用者本人有没有这项权限：
// AI 通道上 Has(FullPhone) 恒为 false（只管打码），但本人有 customer.full_phone 的店长仍能授予含它的角色（工单 #503）。
func TestCanGrantIgnoresChannelRedaction(t *testing.T) {
	role := map[ops.Permission]ops.Grant{ops.FullPhone: {}}
	for _, ch := range []ops.Channel{ops.ChannelHTTP, ops.ChannelAI} {
		with := ops.Caller{Channel: ch, Permissions: map[ops.Permission]ops.Grant{ops.FullPhone: {}}}
		if !canGrant(with, false, role) {
			t.Errorf("channel %v: caller with full_phone cannot grant a role containing it", ch)
		}
		without := ops.Caller{Channel: ch, Permissions: map[ops.Permission]ops.Grant{"customer.view": {}}}
		if canGrant(without, false, role) {
			t.Errorf("channel %v: caller without full_phone can grant a role containing it", ch)
		}
	}
}
