package db_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

func TestAIRunCheckpointMigrationUpAndDown(t *testing.T) {
	pool := dbtest.NewPool(t)
	assertMigrationRoundTrip(t, pool, 76,
		func() {
			if !columnExists(t, pool, "ai_sessions", "run_event_ids") {
				t.Fatal("ai_sessions.run_event_ids missing")
			}
			requireColumnPriv(t, pool, "ai_sessions", "run_event_ids", "UPDATE")
		},
		func() {
			if columnExists(t, pool, "ai_sessions", "run_event_ids") {
				t.Fatal("run_event_ids still exists after down")
			}
		},
	)
}
