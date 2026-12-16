package db_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestPayrollConstraints(t *testing.T) {
	s := optest.OpenShop(t)
	other := secondTenant(t, s.Pool)

	salary := `INSERT INTO staff_base_salaries(tenant_id,store_id,staff_id,effective_month,mode,amount,saved_by) VALUES($1,$2,$3,'2099-01-01','base',1,$4)`
	adjustment := `INSERT INTO payroll_adjustments(tenant_id,store_id,staff_id,month,name,amount,note,created_by) VALUES($1,$2,$3,'2099-01-01','项目',1,'备注',$4)`
	assertTenantUnique(t, s.Pool, "staff_base_salaries", "payroll_adjustments")
	for _, tc := range []struct{ name, sql string }{
		{"salary month first", strings.Replace(salary, "2099-01-01", "2099-01-02", 1)},
		{"salary mode", strings.Replace(salary, "'base'", "'other'", 1)},
		{"salary nonnegative", strings.Replace(salary, "'base',1", "'base',-1", 1)},
		{"adjustment month first", strings.Replace(adjustment, "2099-01-01", "2099-01-02", 1)},
		{"adjustment name required", strings.Replace(adjustment, "'项目'", "''", 1)},
		{"adjustment name length", strings.Replace(adjustment, "'项目'", "'"+strings.Repeat("名", 21)+"'", 1)},
		{"adjustment nonzero", strings.Replace(adjustment, "'项目',1", "'项目',0", 1)},
		{"adjustment note length", strings.Replace(adjustment, "'备注'", "'"+strings.Repeat("注", 101)+"'", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "", tc.sql, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, s.Res.OwnerID)
		})
	}
	for _, sql := range []string{salary, adjustment} {
		dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, sql, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, s.Res.OwnerID)
		for _, tc := range []struct {
			code                           string
			tenant, store, employee, actor uuid.UUID
		}{
			{"23503", s.Res.TenantID, other.StoreID, s.Res.OwnerID, s.Res.OwnerID},
			{"23503", s.Res.TenantID, s.Res.StoreID, other.OwnerID, s.Res.OwnerID},
			{"23503", s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, other.OwnerID},
			{"42501", other.TenantID, other.StoreID, other.OwnerID, other.OwnerID},
		} {
			requireExecPgErr(t, s.Pool, s.Res.TenantID, tc.code, "", sql, tc.tenant, tc.store, tc.employee, tc.actor)
		}
	}
	for _, table := range []string{"staff_base_salaries", "payroll_adjustments"} {
		if n := dbtest.Count(t, s.Pool, other.TenantID, table, ""); n != 0 {
			t.Fatal(table, n)
		}
	}
	assertDeniedAppExecs(t, s.Pool, s.Res.TenantID,
		"UPDATE staff_base_salaries SET amount=2", "DELETE FROM staff_base_salaries", "UPDATE payroll_adjustments SET amount=2")
	// DELETE 权限与租户过滤都实际执行。
	for _, tc := range []struct {
		tenant uuid.UUID
		want   int64
	}{{other.TenantID, 0}, {s.Res.TenantID, 1}} {
		tx := dbtest.AppTx(t, s.Pool, tc.tenant)
		tag, err := tx.Exec(t.Context(), "DELETE FROM payroll_adjustments")
		dbtest.Rollback(t, tx)
		if err != nil || tag.RowsAffected() != tc.want {
			t.Fatal(tag, err)
		}
	}
}

func TestPayrollMigrationDown(t *testing.T) {
	assertAuditMigrationDown(t, optest.OpenShop(t), 33, []string{"staff_base_salaries", "payroll_adjustments"}, []string{"base_salary", "payroll_adjustment"}, []string{"commission_scheme"})
}

func TestPayrollRequiredColumns(t *testing.T) {
	assertRequiredColumns(t, optest.OpenShop(t).Pool, map[string][]string{
		"staff_base_salaries": {"tenant_id", "store_id", "id", "staff_id", "effective_month", "mode", "amount", "saved_by", "saved_at"},
		"payroll_adjustments": {"tenant_id", "store_id", "id", "staff_id", "month", "name", "amount", "note", "created_by", "created_at"},
	})
}
