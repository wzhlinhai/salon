package ops_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func TestAIChannelNeverHasFullPhone(t *testing.T) {
	granted := map[ops.Permission]ops.Grant{ops.FullPhone: {}}
	if !(ops.Caller{StaffID: uuid.New(), Permissions: granted}).Has(ops.FullPhone) {
		t.Fatal("a staff member holding the permission lost it on the normal channel")
	}
	if (ops.Caller{StaffID: uuid.New(), Channel: ops.ChannelAI, Permissions: granted}).Has(ops.FullPhone) {
		t.Fatal("the AI channel has the full phone permission")
	}
}
