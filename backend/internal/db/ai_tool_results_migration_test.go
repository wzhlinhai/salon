package db_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// toolResultsState 报告 ai_tool_results 表在不在、有没有开行级安全，以及 salon_app 能不能插入。
func toolResultsState(t *testing.T, s *optest.Shop) (exists, rls, appCanInsert bool) {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(t.Context(), `SELECT to_regclass('ai_tool_results') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		return false, false, false
	}
	if err := tx.QueryRow(t.Context(), `SELECT relrowsecurity FROM pg_class WHERE oid = 'ai_tool_results'::regclass`).Scan(&rls); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `SELECT has_table_privilege('salon_app', 'ai_tool_results', 'INSERT')`).Scan(&appCanInsert); err != nil {
		t.Fatal(err)
	}
	return exists, rls, appCanInsert
}

func TestAIToolResultsMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	if exists, rls, canInsert := toolResultsState(t, s); !exists || !rls || !canInsert {
		t.Fatalf("after up: exists = %v, rls = %v, app can insert = %v", exists, rls, canInsert)
	}
	dbtest.MigrateDownTo(t, s.Pool, 77)
	if exists, _, _ := toolResultsState(t, s); exists {
		t.Fatal("ai_tool_results still exists after down")
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if exists, rls, canInsert := toolResultsState(t, s); !exists || !rls || !canInsert {
		t.Fatalf("after up again: exists = %v, rls = %v, app can insert = %v", exists, rls, canInsert)
	}
}

func TestAIToolResultsNeedExactlyOneOwner(t *testing.T) {
	s := optest.OpenShop(t)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	_, err := tx.Exec(t.Context(), `INSERT INTO ai_tool_results (tenant_id, store_id, tool_call_id, content, created_at) VALUES ($1, $2, 'c1', 'x', now())`, s.Res.TenantID, s.Res.StoreID)
	if err == nil || !strings.Contains(err.Error(), "ai_tool_results_owner_check") {
		t.Fatalf("a tool result without session or conversation: err = %v", err)
	}
}
