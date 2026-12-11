package db_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 00103：ai_timers 的 repeat 多了 hourly，新表 ai_alert_states 有行级隔离，往下迁移时每小时的定时器先删掉再收紧检查。
func TestAIAlertsMigrationRoundTrip(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := context.Background()
	var rls bool
	if err := shop.Pool.QueryRow(ctx, `SELECT relrowsecurity FROM pg_class WHERE relname = 'ai_alert_states'`).Scan(&rls); err != nil || !rls {
		t.Fatalf("ai_alert_states row security = %v, err = %v", rls, err)
	}
	var inbox uuid.UUID
	if err := shop.Pool.QueryRow(ctx, `INSERT INTO ai_inboxes (tenant_id,store_id) VALUES ($1,$2) RETURNING id`, shop.Res.TenantID, shop.Res.StoreID).Scan(&inbox); err != nil {
		t.Fatal(err)
	}
	if _, err := shop.Pool.Exec(ctx, `INSERT INTO ai_timers (tenant_id,store_id,inbox_id,kind,periodic_key,repeat,due_at,status,created_at)
		VALUES ($1,$2,$3,'periodic','ai_alert_check','hourly',now(),'scheduled',now())`, shop.Res.TenantID, shop.Res.StoreID, inbox); err != nil {
		t.Fatalf("hourly timer must be allowed: %v", err)
	}
	dbtest.MigrateDownTo(t, shop.Pool, 102)
	var left int
	if err := shop.Pool.QueryRow(ctx, `SELECT count(*) FROM ai_timers WHERE repeat = 'hourly'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("hourly timers after down = %d, err = %v", left, err)
	}
	if _, err := shop.Pool.Exec(ctx, `SELECT 1 FROM ai_alert_states`); err == nil {
		t.Fatal("ai_alert_states must be gone after down")
	}
}
