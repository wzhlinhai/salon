package db_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// chatTracesState 报告 ai_chat_traces（#597）在不在、有没有开行级安全，以及 salon_app 能不能插入和删除。
func chatTracesState(t *testing.T, s *optest.Shop) (exists, rls, appCanWrite bool) {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(t.Context(), `SELECT to_regclass('ai_chat_traces') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return false, false, false
	}
	if err := tx.QueryRow(t.Context(), `SELECT relrowsecurity FROM pg_class WHERE oid = 'ai_chat_traces'::regclass`).Scan(&rls); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `SELECT has_table_privilege('salon_app', 'ai_chat_traces', 'INSERT') AND has_table_privilege('salon_app', 'ai_chat_traces', 'DELETE')`).Scan(&appCanWrite); err != nil {
		t.Fatal(err)
	}
	return exists, rls, appCanWrite
}

func TestAIChatTracesMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	if exists, rls, canWrite := chatTracesState(t, s); !exists || !rls || !canWrite {
		t.Fatalf("after up: exists = %v, rls = %v, app can write = %v", exists, rls, canWrite)
	}
	dbtest.MigrateDownTo(t, s.Pool, 98)
	if exists, _, _ := chatTracesState(t, s); exists {
		t.Fatal("ai_chat_traces still exists after down")
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if exists, rls, canWrite := chatTracesState(t, s); !exists || !rls || !canWrite {
		t.Fatalf("after up again: exists = %v, rls = %v, app can write = %v", exists, rls, canWrite)
	}
}
