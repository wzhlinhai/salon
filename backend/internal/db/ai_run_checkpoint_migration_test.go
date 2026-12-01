package db_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// runEventIDsState 报告 ai_sessions.run_event_ids 列在不在，以及 salon_app 能不能改它。
func runEventIDsState(t *testing.T, s *optest.Shop) (exists, appCanUpdate bool) {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'ai_sessions' AND column_name = 'run_event_ids')`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		return false, false
	}
	if err := tx.QueryRow(t.Context(), `SELECT has_column_privilege('salon_app', 'ai_sessions', 'run_event_ids', 'UPDATE')`).Scan(&appCanUpdate); err != nil {
		t.Fatal(err)
	}
	return exists, appCanUpdate
}

func TestAIRunCheckpointMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	if exists, canUpdate := runEventIDsState(t, s); !exists || !canUpdate {
		t.Fatalf("after up: column exists = %v, app can update = %v", exists, canUpdate)
	}
	dbtest.MigrateDownTo(t, s.Pool, 76)
	if exists, _ := runEventIDsState(t, s); exists {
		t.Fatal("run_event_ids still exists after down")
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if exists, canUpdate := runEventIDsState(t, s); !exists || !canUpdate {
		t.Fatalf("after up again: column exists = %v, app can update = %v", exists, canUpdate)
	}
}
