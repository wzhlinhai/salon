package db_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestAliasesMigrationUpAndDown(t *testing.T) {
	assertTableMigration(t, 103, "aliases", []string{"INSERT"}, nil)
}

func TestAliasesConstraintsAndTenantIsolation(t *testing.T) {
	s := optest.OpenShop(t)
	customerID := uuid.New()
	dbtest.ExecTenant(t, s.Pool, s.Res.TenantID,
		`INSERT INTO customers (id,tenant_id,store_id,name,phone,created_by) VALUES ($1,$2,$3,'测试顾客甲','13800000001',$4)`,
		customerID, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID)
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
	other := secondTenant(t, s.Pool)
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "aliases", ""); n != 1 {
		t.Fatalf("own tenant sees %d aliases, want 1", n)
	}
	if n := dbtest.Count(t, s.Pool, other.TenantID, "aliases", ""); n != 0 {
		t.Fatalf("another tenant sees %d aliases, want 0", n)
	}
}
