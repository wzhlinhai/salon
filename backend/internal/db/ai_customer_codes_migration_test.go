package db_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

func customerCodesState(t *testing.T, s *optest.Shop) (exists, rls, appCanInsert bool) {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(t.Context(), `SELECT to_regclass('ai_customer_codes') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		return false, false, false
	}
	if err := tx.QueryRow(t.Context(), `SELECT relrowsecurity FROM pg_class WHERE oid = 'ai_customer_codes'::regclass`).Scan(&rls); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `SELECT has_table_privilege('salon_app', 'ai_customer_codes', 'INSERT')`).Scan(&appCanInsert); err != nil {
		t.Fatal(err)
	}
	return exists, rls, appCanInsert
}

func TestAICustomerCodesMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	if exists, rls, canInsert := customerCodesState(t, s); !exists || !rls || !canInsert {
		t.Fatalf("after up: exists = %v, rls = %v, app can insert = %v", exists, rls, canInsert)
	}
	dbtest.MigrateDownTo(t, s.Pool, 85)
	if exists, _, _ := customerCodesState(t, s); exists {
		t.Fatal("ai_customer_codes still exists after down")
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if exists, rls, canInsert := customerCodesState(t, s); !exists || !rls || !canInsert {
		t.Fatalf("after up again: exists = %v, rls = %v, app can insert = %v", exists, rls, canInsert)
	}
}

func TestAICustomerCodesNeedExactlyOneOwner(t *testing.T) {
	s := optest.OpenShop(t)
	customerID := uuid.New()
	if _, err := s.Pool.Exec(t.Context(), `INSERT INTO customers (id,tenant_id,store_id,name,phone,created_by) VALUES ($1,$2,$3,'测试顾客甲','13800000001',$4)`,
		customerID, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID); err != nil {
		t.Fatal(err)
	}
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	_, err := tx.Exec(t.Context(), `INSERT INTO ai_customer_codes (tenant_id, store_id, customer_id, code) VALUES ($1, $2, $3, '顾客A')`, s.Res.TenantID, s.Res.StoreID, customerID)
	if err == nil {
		t.Fatal("a code without a session or conversation was accepted")
	}
}

func TestAICustomerCodesAreHiddenFromOtherTenants(t *testing.T) {
	s := optest.OpenShop(t)
	customerID := uuid.New()
	if _, err := s.Pool.Exec(t.Context(), `INSERT INTO customers (id,tenant_id,store_id,name,phone,created_by) VALUES ($1,$2,$3,'测试顾客甲','13800000001',$4)`,
		customerID, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID); err != nil {
		t.Fatal(err)
	}
	caller := ops.Caller{TenantID: s.Res.TenantID, StoreID: s.Res.StoreID, StaffID: s.Res.OwnerID}
	err := db.InTenant(t.Context(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		conversation, err := aiconversations.OpenConversation(t.Context(), q, caller, time.Now(), nil, "你好")
		if err != nil {
			return err
		}
		return q.InsertAICustomerCode(t.Context(), dbgen.InsertAICustomerCodeParams{
			TenantID: s.Res.TenantID, StoreID: s.Res.StoreID, ConversationID: &conversation.ID, CustomerID: customerID, Code: "顾客A",
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := countCodes(t, s, s.Res.TenantID); n != 1 {
		t.Fatalf("own tenant sees %d codes, want 1", n)
	}
	other, err := staff.Bootstrap(t.Context(), s.Pool, staff.BootstrapInput{
		TenantName: "第二家", StoreName: "第二家", OwnerName: "李老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := countCodes(t, s, other.TenantID); n != 0 {
		t.Fatalf("another tenant sees %d codes, want 0", n)
	}
}

func countCodes(t *testing.T, s *optest.Shop, tenantID uuid.UUID) int {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, tenantID)
	defer dbtest.Rollback(t, tx)
	var n int
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM ai_customer_codes`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
