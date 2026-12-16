package db_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestCustomerLoginMigrationDown(t *testing.T) {
	t.Run("refuses with customer login data", func(t *testing.T) {
		s := optest.OpenShop(t)
		customerID := uuid.MustParse(s.CallOK(t, "create_customer", map[string]any{"phone": "13800130040"})["customer"].(map[string]any)["id"].(string))
		dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, `INSERT INTO customer_logins (tenant_id,store_id,openid,customer_id) VALUES ($1,$2,'down-guard',$3)`, s.Res.TenantID, s.Res.StoreID, customerID)
		dbtest.MigrateDownTo(t, s.Pool, 52)
		if err := db.MigrateDown(t.Context(), s.Pool); err == nil || !strings.Contains(err.Error(), "无法回滚 00052") {
			t.Fatalf("down error = %v", err)
		}
		if got := version(t, s.Pool); got != 52 {
			t.Fatalf("version = %d, want 52", got)
		}
	})

	t.Run("succeeds without data", func(t *testing.T) {
		s := optest.OpenShop(t)
		dbtest.MigrateDownTo(t, s.Pool, 51)
		if tableExists(t, s.Pool, "customer_logins") {
			t.Fatal("customer_logins still exists after down")
		}
		if got := version(t, s.Pool); got != 51 {
			t.Fatalf("version = %d, want 51", got)
		}
	})
}
