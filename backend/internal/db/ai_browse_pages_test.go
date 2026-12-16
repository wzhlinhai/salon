package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

// ai_browse_pages（#560）按租户隔离：别的租户看不到、写不进，也不能把计数挂到别的租户的门店下。
func TestAIBrowsePagesIsTenantIsolated(t *testing.T) {
	f := newFixture(t)
	day := pgtype.Date{Time: time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC), Valid: true}
	if err := inTenant(t, f, f.tenantA, func(ctx context.Context, q *dbgen.Queries) error {
		_, err := q.CountAIBrowsePage(ctx, dbgen.CountAIBrowsePageParams{TenantID: f.tenantA, StoreID: f.storeA, BusinessDate: day, PageLimit: 5})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if got := dbtest.Count(t, f.pool, f.tenantA, "ai_browse_pages", ""); got != 1 {
		t.Fatalf("租户 A 看到 %d 行，want 1", got)
	}
	if got := dbtest.Count(t, f.pool, f.tenantB, "ai_browse_pages", ""); got != 0 {
		t.Fatalf("租户 B 看到租户 A 的 %d 行，want 0", got)
	}

	// 租户 B 往租户 A 的门店下写计数：行级安全拒绝。
	err := inTenant(t, f, f.tenantB, func(ctx context.Context, q *dbgen.Queries) error {
		_, err := q.CountAIBrowsePage(ctx, dbgen.CountAIBrowsePageParams{TenantID: f.tenantA, StoreID: f.storeA, BusinessDate: day, PageLimit: 5})
		return err
	})
	requirePgErr(t, err, "42501", "")
	// 租户 B 用自己的租户号、挂在租户 A 的门店下（换一天，免得撞上 A 那一行的主键）：复合外键拒绝。
	otherDay := pgtype.Date{Time: day.Time.AddDate(0, 0, 1), Valid: true}
	err = inTenant(t, f, f.tenantB, func(ctx context.Context, q *dbgen.Queries) error {
		_, err := q.CountAIBrowsePage(ctx, dbgen.CountAIBrowsePageParams{TenantID: f.tenantB, StoreID: f.storeA, BusinessDate: otherDay, PageLimit: 5})
		return err
	})
	requirePgErr(t, err, "23503", "")
}
