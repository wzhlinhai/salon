package db_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestCommissionConstraints(t *testing.T) {
	s := optest.OpenShop(t)
	assertTenantUnique(t, s.Pool, "commission_scheme_versions")
	foreignTenant, foreignStore := dbtest.NewTenant(t, s.Pool, "外租户")
	tx := dbtest.AppTx(t, s.Pool, foreignTenant)
	var foreignStaff uuid.UUID
	if err := tx.QueryRow(t.Context(), "INSERT INTO staff(tenant_id,store_id,name,number) VALUES($1,$2,'外人','001') RETURNING id", foreignTenant, foreignStore).Scan(&foreignStaff); err != nil {
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	insert := `INSERT INTO commission_scheme_versions(tenant_id,store_id,version,effective_from,scheme,saved_by) VALUES($1,$2,$3,'2099-01-01','{}',$4)`
	dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, insert, s.Res.TenantID, s.Res.StoreID, 1, s.Res.OwnerID)
	for _, tc := range []struct {
		name, code           string
		tenant, store, actor uuid.UUID
		version              int
	}{
		{"positive version", "23514", s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, 0},
		{"unique version", "23505", s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, 1},
		{"store tenant FK", "23503", s.Res.TenantID, foreignStore, s.Res.OwnerID, 2},
		{"staff tenant FK", "23503", s.Res.TenantID, s.Res.StoreID, foreignStaff, 2},
		{"tenant RLS", "42501", foreignTenant, foreignStore, foreignStaff, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireExecPgErr(t, s.Pool, s.Res.TenantID, tc.code, "", insert, tc.tenant, tc.store, tc.version, tc.actor)
		})
	}
	if n := dbtest.Count(t, s.Pool, foreignTenant, "commission_scheme_versions", ""); n != 0 {
		t.Fatal(n)
	}
	assertDeniedAppExecs(t, s.Pool, s.Res.TenantID, "UPDATE commission_scheme_versions SET version=2", "DELETE FROM commission_scheme_versions")
	assertAuditMigrationDown(t, s, 31, []string{"commission_scheme_versions"}, []string{"commission_scheme"}, nil)
}
