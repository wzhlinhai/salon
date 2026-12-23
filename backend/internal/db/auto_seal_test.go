package db_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestAutoSealConstraints(t *testing.T) {
	s := optest.OpenShop(t)
	dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, `INSERT INTO closing_events(tenant_id,store_id,business_date,kind,at) VALUES($1,$2,'2026-10-01','seal',now())`, s.Res.TenantID, s.Res.StoreID)
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "closing_events_unseal_actor_check",
		`INSERT INTO closing_events(tenant_id,store_id,business_date,kind,reason,at) VALUES($1,$2,'2026-10-01','unseal','改账',now())`, s.Res.TenantID, s.Res.StoreID)
}

func TestAutoSealMigrationDown(t *testing.T) {
	s := optest.OpenShop(t)
	dbtest.MigrateDownTo(t, s.Pool, 124)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	_, err := tx.Exec(t.Context(), `INSERT INTO closing_events(tenant_id,store_id,business_date,kind,at) VALUES($1,$2,'2026-10-01','seal',now())`, s.Res.TenantID, s.Res.StoreID)
	dbtest.Rollback(t, tx)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23502" || pe.ColumnName != "actor_id" {
		t.Fatalf("null actor_id = %v", err)
	}
	migrateUp(t, s.Pool)
}
