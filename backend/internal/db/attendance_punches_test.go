package db_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

const punchInsert = `INSERT INTO punches(tenant_id,store_id,staff_id,at,business_date,source,reason,created_by,voided_by,voided_at,void_reason) VALUES($1,$2,$3,'2026-06-12 09:00+08','2026-06-12','manual','漏打',$4,NULL,NULL,NULL)`
const approvalInsert = `INSERT INTO attendance_approvals(tenant_id,store_id,staff_id,business_date,reason,approved_by,revoked_by,revoked_at) VALUES($1,$2,$3,'2026-06-12','出差',$4,NULL,NULL)`

func TestPunchConstraints(t *testing.T) {
	s := optest.OpenShop(t)
	other := secondTenant(t, s.Pool)
	for _, tc := range []struct{ name, sql string }{
		{"source", strings.Replace(punchInsert, "'manual'", "'unknown'", 1)},
		{"self reason", strings.Replace(punchInsert, "'manual'", "'self'", 1)},
		{"self creator", strings.Replace(strings.Replace(strings.Replace(punchInsert, "'manual'", "'self'", 1), "'漏打'", "''", 1), "$4,NULL", "(CASE WHEN $4::uuid IS NOT NULL THEN '"+other.OwnerID.String()+"'::uuid END),NULL", 1)},
		{"manual empty", strings.Replace(punchInsert, "'漏打'", "''", 1)},
		{"manual long", strings.Replace(punchInsert, "'漏打'", "'"+strings.Repeat("理", 101)+"'", 1)},
		{"void partial actor", strings.Replace(punchInsert, "NULL,NULL,NULL", "$4,NULL,NULL", 1)},
		{"void partial at", strings.Replace(punchInsert, "NULL,NULL,NULL", "NULL,'2026-06-13',NULL", 1)},
		{"void partial reason", strings.Replace(punchInsert, "NULL,NULL,NULL", "NULL,NULL,'错'", 1)},
		{"void self", strings.Replace(strings.Replace(strings.Replace(punchInsert, "'manual'", "'self'", 1), "'漏打'", "''", 1), "NULL,NULL,NULL", "$4,'2026-06-13','错'", 1)},
		{"void empty", strings.Replace(punchInsert, "NULL,NULL,NULL", "$4,'2026-06-13',''", 1)},
		{"void long", strings.Replace(punchInsert, "NULL,NULL,NULL", "$4,'2026-06-13','"+strings.Repeat("理", 101)+"'", 1)},
		{"approval empty", strings.Replace(approvalInsert, "'出差'", "''", 1)},
		{"approval long", strings.Replace(approvalInsert, "'出差'", "'"+strings.Repeat("理", 101)+"'", 1)},
		{"revoke actor", strings.Replace(approvalInsert, "NULL,NULL", "$4,NULL", 1)},
		{"revoke at", strings.Replace(approvalInsert, "NULL,NULL", "NULL,'2026-06-13'", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "", tc.sql, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, s.Res.OwnerID)
		})
	}
	for _, sql := range []string{punchInsert, approvalInsert} {
		dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, sql, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, s.Res.OwnerID)
		for i := 1; i <= 3; i++ {
			args := []any{s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, s.Res.OwnerID}
			args[i] = []uuid.UUID{other.TenantID, other.StoreID, other.OwnerID, other.OwnerID}[i]
			requireExecPgErr(t, s.Pool, s.Res.TenantID, "23503", "", strings.Replace(sql, "'2026-06-12'", "'2026-06-11'", 1), args...)
		}
		requireExecPgErr(t, s.Pool, s.Res.TenantID, "42501", "", sql, other.TenantID, other.StoreID, other.OwnerID, other.OwnerID)
	}
	for _, sql := range []string{
		strings.Replace(strings.Replace(punchInsert, "NULL,NULL,NULL", "$4,'2026-06-13','错'", 1), "'漏打',$4", "'漏打','"+s.Res.OwnerID.String()+"'", 1),
		strings.Replace(strings.Replace(approvalInsert, "NULL,NULL", "$4,'2026-06-13'", 1), "'出差',$4", "'出差','"+s.Res.OwnerID.String()+"'", 1),
	} {
		// 创建人与作废人分开，让外租户引用只落在可空外键。
		requireExecPgErr(t, s.Pool, s.Res.TenantID, "23503", "", sql, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, other.OwnerID)
	}
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "23505", "", approvalInsert, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, s.Res.OwnerID)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, "UPDATE attendance_approvals SET revoked_by=$1,revoked_at='2026-06-13'", s.Res.OwnerID)
	dbtest.Exec(t, tx, approvalInsert, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, s.Res.OwnerID)
	dbtest.Exec(t, tx, "UPDATE punches SET voided_by=$1,voided_at='2026-06-13',void_reason='错'", s.Res.OwnerID)
	dbtest.Rollback(t, tx)
	assertDeniedAppExecs(t, s.Pool, s.Res.TenantID,
		"DELETE FROM punches", "DELETE FROM attendance_approvals",
		"UPDATE punches SET at='2026-06-13'", "UPDATE punches SET source='self'", "UPDATE punches SET reason='改'", "UPDATE attendance_approvals SET reason='改'")
	for _, table := range []string{"punches", "attendance_approvals"} {
		if n := dbtest.Count(t, s.Pool, other.TenantID, table, ""); n != 0 {
			t.Fatal(table, n)
		}
	}
}

func TestPunchMigrationDown(t *testing.T) {
	assertAuditMigrationDown(t, optest.OpenShop(t), 36, []string{"punches", "attendance_approvals"}, []string{"punch", "attendance_approval"}, []string{"shift"})
}
