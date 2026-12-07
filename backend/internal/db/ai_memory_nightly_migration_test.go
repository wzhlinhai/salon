package db_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// memoryNightlyColumns 报告夜间整理（#600）加的两列在不在，以及 salon_app 能不能改它们。
func memoryNightlyColumns(t *testing.T, s *optest.Shop) (written, until, appCanWrite bool) {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	column := func(table, name string) bool {
		var found bool
		if err := tx.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = $1 AND column_name = $2)`, table, name).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	written, until = column("ai_memory_files", "written_event_id"), column("ai_inboxes", "memory_consolidated_until")
	if !written || !until {
		return written, until, false
	}
	if err := tx.QueryRow(t.Context(), `SELECT has_column_privilege('salon_app', 'ai_memory_files', 'written_event_id', 'UPDATE') AND has_column_privilege('salon_app', 'ai_inboxes', 'memory_consolidated_until', 'UPDATE')`).Scan(&appCanWrite); err != nil {
		t.Fatal(err)
	}
	return written, until, appCanWrite
}

func TestAIMemoryNightlyMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	if written, until, canWrite := memoryNightlyColumns(t, s); !written || !until || !canWrite {
		t.Fatalf("after up: written_event_id = %v, memory_consolidated_until = %v, app can write = %v", written, until, canWrite)
	}
	dbtest.MigrateDownTo(t, s.Pool, 99)
	if written, until, _ := memoryNightlyColumns(t, s); written || until {
		t.Fatalf("after down: written_event_id = %v, memory_consolidated_until = %v, want both gone", written, until)
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if written, until, canWrite := memoryNightlyColumns(t, s); !written || !until || !canWrite {
		t.Fatalf("after re-up: written_event_id = %v, memory_consolidated_until = %v, app can write = %v", written, until, canWrite)
	}
}
