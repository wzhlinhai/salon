package db_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

func TestAIMemoryNightlyMigrationUpAndDown(t *testing.T) {
	pool := dbtest.NewPool(t)
	cols := [][2]string{{"ai_memory_files", "written_event_id"}, {"ai_inboxes", "memory_consolidated_until"}}
	assertMigrationRoundTrip(t, pool, 99,
		func() {
			for _, c := range cols {
				if !columnExists(t, pool, c[0], c[1]) {
					t.Fatalf("%s.%s missing", c[0], c[1])
				}
				requireColumnPriv(t, pool, c[0], c[1], "UPDATE")
			}
		},
		func() {
			for _, c := range cols {
				if columnExists(t, pool, c[0], c[1]) {
					t.Fatalf("%s.%s still exists after down", c[0], c[1])
				}
			}
		},
	)
}
