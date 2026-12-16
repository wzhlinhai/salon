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
)

func TestAICustomerCodesMigrationUpAndDown(t *testing.T) {
	assertTableMigration(t, 85, "ai_customer_codes", []string{"INSERT"}, nil)
}

func TestAICustomerCodesNeedExactlyOneOwner(t *testing.T) {
	s := optest.OpenShop(t)
	customerID := uuid.New()
	dbtest.ExecTenant(t, s.Pool, s.Res.TenantID,
		`INSERT INTO customers (id,tenant_id,store_id,name,phone,created_by) VALUES ($1,$2,$3,'测试顾客甲','13800000001',$4)`,
		customerID, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if _, err := tx.Exec(t.Context(), `INSERT INTO ai_customer_codes (tenant_id, store_id, customer_id, code) VALUES ($1, $2, $3, '顾客A')`, s.Res.TenantID, s.Res.StoreID, customerID); err == nil {
		t.Fatal("a code without a session or conversation was accepted")
	}
}

func TestAICustomerCodesAreHiddenFromOtherTenants(t *testing.T) {
	s := optest.OpenShop(t)
	customerID := uuid.New()
	dbtest.ExecTenant(t, s.Pool, s.Res.TenantID,
		`INSERT INTO customers (id,tenant_id,store_id,name,phone,created_by) VALUES ($1,$2,$3,'测试顾客甲','13800000001',$4)`,
		customerID, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID)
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
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_customer_codes", ""); n != 1 {
		t.Fatalf("own tenant sees %d codes, want 1", n)
	}
	other := secondTenant(t, s.Pool)
	if n := dbtest.Count(t, s.Pool, other.TenantID, "ai_customer_codes", ""); n != 0 {
		t.Fatalf("another tenant sees %d codes, want 0", n)
	}
}
