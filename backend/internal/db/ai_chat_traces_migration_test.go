package db_test

import "testing"

func TestAIChatTracesMigrationUpAndDown(t *testing.T) {
	assertTableMigration(t, 98, "ai_chat_traces", []string{"INSERT", "DELETE"}, nil)
}
