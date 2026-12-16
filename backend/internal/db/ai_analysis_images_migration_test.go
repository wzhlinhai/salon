package db_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestAIAnalysisImagesMigrationUpAndDown(t *testing.T) {
	assertTableMigration(t, 0, "ai_analysis_images", nil, nil)
}

// 行级安全：别的租户的事务看不到本租户的图，也插不进去。
func TestAIAnalysisImagesAreTenantIsolated(t *testing.T) {
	s := optest.OpenShop(t)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_conversations (id, tenant_id, store_id, staff_id, title, created_at, updated_at) VALUES ('00000000-0000-7000-8000-000000000001', $1, $2, $3, '分析', now(), now())`, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID)
	dbtest.Exec(t, tx, `INSERT INTO ai_analysis_images (tenant_id, store_id, conversation_id, title, png, created_at) VALUES ($1, $2, '00000000-0000-7000-8000-000000000001', '图', '\x89504e47', now())`, s.Res.TenantID, s.Res.StoreID)
	dbtest.Commit(t, tx)

	other := secondTenant(t, s.Pool)
	if n := dbtest.Count(t, s.Pool, other.TenantID, "ai_analysis_images", ""); n != 0 {
		t.Fatalf("another tenant sees %d images", n)
	}
	tx = dbtest.AppTx(t, s.Pool, other.TenantID)
	defer dbtest.Rollback(t, tx)
	_, err := tx.Exec(t.Context(), `INSERT INTO ai_analysis_images (tenant_id, store_id, conversation_id, title, png, created_at) VALUES ($1, $2, '00000000-0000-7000-8000-000000000001', '偷', '\x89504e47', now())`, s.Res.TenantID, s.Res.StoreID)
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("inserting for another tenant: err = %v", err)
	}
}

// 迁移 00096：ai_analyses 表带行级安全，ai_analysis_images 有 analysis_id 列；往回退后两者都消失，再升上来恢复。
func TestAIAnalysesMigrationUpAndDown(t *testing.T) {
	pool := dbtest.NewPool(t)
	checkUp := func() {
		requireTableRLS(t, pool, "ai_analyses")
		if !columnExists(t, pool, "ai_analysis_images", "analysis_id") {
			t.Fatal("analysis_id missing")
		}
	}
	checkUp()
	migrateDownUntilTableGone(t, pool, "ai_analyses")
	if columnExists(t, pool, "ai_analysis_images", "analysis_id") {
		t.Fatal("analysis_id still exists after the down migration")
	}
	migrateUp(t, pool)
	checkUp()
}
