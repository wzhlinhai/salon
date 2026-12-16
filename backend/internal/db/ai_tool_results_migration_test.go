package db_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestAIToolResultsMigrationUpAndDown(t *testing.T) {
	assertTableMigration(t, 77, "ai_tool_results", []string{"INSERT"}, nil)
}

func TestAIToolResultsNeedExactlyOneOwner(t *testing.T) {
	s := optest.OpenShop(t)
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "ai_tool_results_owner_check",
		`INSERT INTO ai_tool_results (tenant_id, store_id, tool_call_id, content, created_at) VALUES ($1, $2, 'c1', 'x', now())`, s.Res.TenantID, s.Res.StoreID)
}
