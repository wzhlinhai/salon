package db_test

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

func analysisImagesState(t *testing.T, s *optest.Shop) (exists, rls bool) {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(t.Context(), `SELECT to_regclass('ai_analysis_images') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		return false, false
	}
	if err := tx.QueryRow(t.Context(), `SELECT relrowsecurity FROM pg_class WHERE oid = 'ai_analysis_images'::regclass`).Scan(&rls); err != nil {
		t.Fatal(err)
	}
	return exists, rls
}

func TestAIAnalysisImagesMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	if exists, rls := analysisImagesState(t, s); !exists || !rls {
		t.Fatalf("after up: exists = %v, rls = %v", exists, rls)
	}
	// 往回退到这张表消失为止（不写死版本号：并行分支合并后迁移号会变，后面也可能再有迁移）。
	for steps := 0; ; steps++ {
		if exists, _ := analysisImagesState(t, s); !exists {
			break
		}
		if steps == 50 {
			t.Fatal("ai_analysis_images still exists after 50 down steps")
		}
		if err := db.MigrateDown(t.Context(), s.Pool); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if exists, rls := analysisImagesState(t, s); !exists || !rls {
		t.Fatalf("after up again: exists = %v, rls = %v", exists, rls)
	}
}

func seedAnalysisConversation(t *testing.T, pool *pgxpool.Pool, res staff.BootstrapResult) {
	t.Helper()
	ctx := t.Context()
	tx := dbtest.AppTx(t, pool, res.TenantID)
	if _, err := tx.Exec(ctx, `INSERT INTO ai_conversations (id, tenant_id, store_id, staff_id, title, created_at, updated_at) VALUES ('00000000-0000-7000-8000-000000000001', $1, $2, $3, '分析', now(), now())`, res.TenantID, res.StoreID, res.OwnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ai_analysis_images (tenant_id, store_id, conversation_id, title, png, created_at) VALUES ($1, $2, '00000000-0000-7000-8000-000000000001', '图', '\x89504e47', now())`, res.TenantID, res.StoreID); err != nil {
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
}

// 行级安全：别的租户的事务看不到本租户的图，也插不进去。
func TestAIAnalysisImagesAreTenantIsolated(t *testing.T) {
	s := optest.OpenShop(t)
	ctx := t.Context()
	seedAnalysisConversation(t, s.Pool, s.Res)
	other, err := staff.Bootstrap(ctx, s.Pool, staff.BootstrapInput{TenantName: "别店", StoreName: "别店", OwnerName: "别老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password"})
	if err != nil {
		t.Fatal(err)
	}
	tx := dbtest.AppTx(t, s.Pool, other.TenantID)
	defer dbtest.Rollback(t, tx)
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM ai_analysis_images`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("another tenant sees %d images, err = %v", n, err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO ai_analysis_images (tenant_id, store_id, conversation_id, title, png, created_at) VALUES ($1, $2, '00000000-0000-7000-8000-000000000001', '偷', '\x89504e47', now())`, s.Res.TenantID, s.Res.StoreID)
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("inserting for another tenant: err = %v", err)
	}
}

// 迁移 00096：ai_analyses 表带行级安全，ai_analysis_images 有 analysis_id 列；往回退后两者都消失，再升上来恢复。
func TestAIAnalysesMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	state := func() (table, rls, column bool) {
		tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
		defer dbtest.Rollback(t, tx)
		if err := tx.QueryRow(t.Context(), `SELECT to_regclass('ai_analyses') IS NOT NULL`).Scan(&table); err != nil {
			t.Fatal(err)
		}
		if table {
			if err := tx.QueryRow(t.Context(), `SELECT relrowsecurity FROM pg_class WHERE oid = 'ai_analyses'::regclass`).Scan(&rls); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'ai_analysis_images' AND column_name = 'analysis_id')`).Scan(&column); err != nil {
			t.Fatal(err)
		}
		return table, rls, column
	}
	if table, rls, column := state(); !table || !rls || !column {
		t.Fatalf("after up: table = %v, rls = %v, column = %v", table, rls, column)
	}
	for steps := 0; ; steps++ {
		if table, _, _ := state(); !table {
			break
		}
		if steps == 50 {
			t.Fatal("ai_analyses still exists after 50 down steps")
		}
		if err := db.MigrateDown(t.Context(), s.Pool); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, column := state(); column {
		t.Fatal("analysis_id still exists after the down migration")
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if table, rls, column := state(); !table || !rls || !column {
		t.Fatalf("after up again: table = %v, rls = %v, column = %v", table, rls, column)
	}
}
