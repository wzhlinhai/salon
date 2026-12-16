package db_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 00103：ai_timers 的 repeat 多了 hourly，新表 ai_alert_states 有行级隔离，往下迁移时每小时的定时器先删掉再收紧检查。
func TestAIAlertsMigrationRoundTrip(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := t.Context()
	requireTableRLS(t, shop.Pool, "ai_alert_states")
	var inbox uuid.UUID
	if err := shop.Pool.QueryRow(ctx, `INSERT INTO ai_inboxes (tenant_id,store_id) VALUES ($1,$2) RETURNING id`, shop.Res.TenantID, shop.Res.StoreID).Scan(&inbox); err != nil {
		t.Fatal(err)
	}
	if _, err := shop.Pool.Exec(ctx, `INSERT INTO ai_timers (tenant_id,store_id,inbox_id,kind,periodic_key,repeat,due_at,status,created_at)
		VALUES ($1,$2,$3,'periodic','ai_alert_check','hourly',now(),'scheduled',now())`, shop.Res.TenantID, shop.Res.StoreID, inbox); err != nil {
		t.Fatalf("hourly timer must be allowed: %v", err)
	}
	dbtest.MigrateDownTo(t, shop.Pool, 102)
	if left := dbtest.Count(t, shop.Pool, shop.Res.TenantID, "ai_timers", "repeat = 'hourly'"); left != 0 {
		t.Fatalf("hourly timers after down = %d", left)
	}
	if tableExists(t, shop.Pool, "ai_alert_states") {
		t.Fatal("ai_alert_states must be gone after down")
	}
}
