package db_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestAIMessageAttachmentsMigrationUpAndDown(t *testing.T) {
	assertTableMigration(t, 0, "ai_message_attachments", nil, nil)
}

// 行级安全：别的租户看不到本租户的附件，也插不进去。
func TestAIMessageAttachmentsAreTenantIsolated(t *testing.T) {
	const insert = `INSERT INTO ai_message_attachments (tenant_id, store_id, staff_id, kind, name, body, added_at) VALUES ($1, $2, $3, 'file', 'a.txt', '字', now())`
	s := optest.OpenShop(t)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, insert, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID)
	dbtest.Commit(t, tx)
	other := secondTenant(t, s.Pool)
	if n := dbtest.Count(t, s.Pool, other.TenantID, "ai_message_attachments", ""); n != 0 {
		t.Fatalf("another tenant sees %d attachments", n)
	}
	tx = dbtest.AppTx(t, s.Pool, other.TenantID)
	defer dbtest.Rollback(t, tx)
	if _, err := tx.Exec(t.Context(), insert, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID); err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("inserting for another tenant: err = %v", err)
	}
}
