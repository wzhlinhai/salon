package db_test

import "testing"

func TestAIDirectActionsMigrationUpAndDown(t *testing.T) {
	// 记录只能加、只能改撤回相关的几列，不能删。
	assertTableMigration(t, 105, "ai_direct_actions", []string{"INSERT"}, []string{"DELETE"})
}
