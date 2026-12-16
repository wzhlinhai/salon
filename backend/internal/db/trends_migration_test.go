package db_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

var trendTables = []string{"trend_keywords", "trend_accounts", "trend_snapshots", "trend_articles", "trend_calls", "trend_collections", "trend_briefs"}

// 00107：七张行业趋势表都有行级隔离，审计日志认两种新的目标类；往下迁移时表和这两类日志一起去掉。
func TestTrendsMigrationRoundTrip(t *testing.T) {
	s := optest.OpenShop(t)
	requireTableRLS(t, s.Pool, trendTables...)
	assertAuditMigrationDown(t, s, 103, trendTables, []string{"trend_keyword", "trend_account"}, nil)
}
