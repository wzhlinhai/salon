package db_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestPayrollAutoLockConstraints(t *testing.T) {
	s := optest.OpenShop(t)
	dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, `INSERT INTO commission_settlements(tenant_id,store_id,id,month,settled_by) VALUES($1,$2,$3,'2099-01-01',NULL)`, s.Res.TenantID, s.Res.StoreID, uuid.New())
	dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, `INSERT INTO audit_log(tenant_id,store_id,action,target_kind,target_id) VALUES($1,$2,'auto_lock','payroll_month',$3)`, s.Res.TenantID, s.Res.StoreID, uuid.New())
	customer := uuid.MustParse(s.CallOK(t, "create_customer", map[string]any{})["customer"].(map[string]any)["id"].(string))
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "audit_log_actor_check",
		`INSERT INTO audit_log(tenant_id,store_id,action,target_kind,target_id,actor_id,actor_customer_id) VALUES($1,$2,'both','payroll_month',$3,$4,$5)`, s.Res.TenantID, s.Res.StoreID, uuid.New(), s.Res.OwnerID, customer)
}

func TestPayrollAutoLockMigrationDown(t *testing.T) {
	s := optest.OpenShop(t)
	dbtest.MigrateDownTo(t, s.Pool, 61)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	_, err := tx.Exec(t.Context(), `INSERT INTO commission_settlements(tenant_id,store_id,id,month,settled_by) VALUES($1,$2,$3,'2099-01-01',NULL)`, s.Res.TenantID, s.Res.StoreID, uuid.New())
	dbtest.Rollback(t, tx)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23502" || pe.ColumnName != "settled_by" {
		t.Fatalf("null settled_by = %v", err)
	}
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "audit_log_actor_check",
		`INSERT INTO audit_log(tenant_id,store_id,action,target_kind,target_id) VALUES($1,$2,'auto_lock','payroll_month',$3)`, s.Res.TenantID, s.Res.StoreID, uuid.New())
	migrateUp(t, s.Pool)
}
