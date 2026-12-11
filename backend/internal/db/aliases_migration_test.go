package db_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

func aliasTableState(t *testing.T, s *optest.Shop) (exists, rls, appCanInsert bool) {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(t.Context(), `SELECT to_regclass('aliases') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		return false, false, false
	}
	if err := tx.QueryRow(t.Context(), `SELECT relrowsecurity FROM pg_class WHERE oid = 'aliases'::regclass`).Scan(&rls); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `SELECT has_table_privilege('salon_app', 'aliases', 'INSERT')`).Scan(&appCanInsert); err != nil {
		t.Fatal(err)
	}
	return exists, rls, appCanInsert
}

func TestAliasesMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	if exists, rls, canInsert := aliasTableState(t, s); !exists || !rls || !canInsert {
		t.Fatalf("after up: exists = %v, rls = %v, app can insert = %v", exists, rls, canInsert)
	}
	dbtest.MigrateDownTo(t, s.Pool, 103)
	if exists, _, _ := aliasTableState(t, s); exists {
		t.Fatal("aliases still exists after down")
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if exists, rls, canInsert := aliasTableState(t, s); !exists || !rls || !canInsert {
		t.Fatalf("after up again: exists = %v, rls = %v, app can insert = %v", exists, rls, canInsert)
	}
}

func TestAliasesConstraintsAndTenantIsolation(t *testing.T) {
	s := optest.OpenShop(t)
	customerID := uuid.New()
	if _, err := s.Pool.Exec(t.Context(), `INSERT INTO customers (id,tenant_id,store_id,name,phone,created_by) VALUES ($1,$2,$3,'测试顾客甲','13800000001',$4)`,
		customerID, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID); err != nil {
		t.Fatal(err)
	}
	insert := func(kind, alias string) error {
		_, err := s.Pool.Exec(t.Context(), `INSERT INTO aliases (tenant_id, store_id, kind, customer_id, alias) VALUES ($1,$2,$3,$4,$5)`,
			s.Res.TenantID, s.Res.StoreID, kind, customerID, alias)
		return err
	}
	if err := insert("customer", "张姐"); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"same alias again, any case": insert("customer", "张姐"),
		"kind and column disagree":   insert("item", "大波浪"),
		"padded alias":               insert("customer", " 张姐2 "),
		"empty alias":                insert("customer", ""),
		"one-rune alias":             insert("customer", "姐"),
		"too long alias":             insert("customer", "一二三四五六七八九十一二三四五六七八九十一"),
	} {
		if err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	other, err := staff.Bootstrap(t.Context(), s.Pool, staff.BootstrapInput{
		TenantName: "第二家", StoreName: "第二家", OwnerName: "李老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	count := func(tenantID uuid.UUID) (n int) {
		tx := dbtest.AppTx(t, s.Pool, tenantID)
		defer dbtest.Rollback(t, tx)
		if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM aliases`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(s.Res.TenantID); n != 1 {
		t.Fatalf("own tenant sees %d aliases, want 1", n)
	}
	if n := count(other.TenantID); n != 0 {
		t.Fatalf("another tenant sees %d aliases, want 0", n)
	}
}
