package db_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

var trendTables = []string{"trend_keywords", "trend_accounts", "trend_snapshots", "trend_articles", "trend_calls", "trend_collections", "trend_briefs"}

// 00107：七张行业趋势表都有行级隔离，审计日志认两种新的目标类；往下迁移时表和这两类日志一起去掉。
func TestTrendsMigrationRoundTrip(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := context.Background()
	for _, table := range trendTables {
		var rls bool
		if err := shop.Pool.QueryRow(ctx, `SELECT relrowsecurity FROM pg_class WHERE relname = $1`, table).Scan(&rls); err != nil || !rls {
			t.Fatalf("%s row security = %v, err = %v", table, rls, err)
		}
	}
	for _, kind := range []string{"trend_keyword", "trend_account"} {
		if _, err := shop.Pool.Exec(ctx, `INSERT INTO audit_log (tenant_id,store_id,action,target_kind,target_id,actor_id) VALUES ($1,$2,'x',$3,$4,$5)`,
			shop.Res.TenantID, shop.Res.StoreID, kind, uuid.New(), shop.Res.OwnerID); err != nil {
			t.Fatalf("audit kind %s must be allowed: %v", kind, err)
		}
	}
	dbtest.MigrateDownTo(t, shop.Pool, 103)
	var left int
	if err := shop.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE target_kind IN ('trend_keyword','trend_account')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("trend audit rows after down = %d, err = %v", left, err)
	}
	for _, table := range trendTables {
		if _, err := shop.Pool.Exec(ctx, `SELECT 1 FROM `+table); err == nil {
			t.Fatalf("%s must be gone after down", table)
		}
	}
	if _, err := shop.Pool.Exec(ctx, `INSERT INTO audit_log (tenant_id,store_id,action,target_kind,target_id,actor_id) VALUES ($1,$2,'x','trend_keyword',$3,$4)`,
		shop.Res.TenantID, shop.Res.StoreID, uuid.New(), shop.Res.OwnerID); err == nil {
		t.Fatal("trend_keyword audit kind must be rejected after down")
	}
}
