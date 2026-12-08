package db_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 00102 让 ai_memory_files 的路径约束认 core.md；回滚时 core.md 的文件和版本一起清掉，约束回到只认原来的路径。
func TestAIMemoryCoreMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	var inboxID uuid.UUID
	err := db.InTenant(t.Context(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(t.Context(), q, s.Res.StoreID, nil)
		inboxID = inbox.ID
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	insert := func() error {
		_, err := s.Pool.Exec(t.Context(), `INSERT INTO ai_memory_files (tenant_id, store_id, inbox_id, path, content, updated_at, source) VALUES ($1, $2, $3, 'core.md', '- 规则（topics/a.md）', now(), 'auto')`,
			s.Res.TenantID, s.Res.StoreID, inboxID)
		return err
	}
	if err := insert(); err != nil {
		t.Fatalf("after up: core.md rejected: %v", err)
	}
	dbtest.MigrateDownTo(t, s.Pool, 101)
	var rows int
	if err := s.Pool.QueryRow(t.Context(), `SELECT count(*) FROM ai_memory_files WHERE path = 'core.md'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("after down: core.md rows = %d (%v), want none", rows, err)
	}
	if err := insert(); err == nil {
		t.Fatal("after down: core.md was accepted")
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if err := insert(); err != nil {
		t.Fatalf("after re-up: core.md rejected: %v", err)
	}
}
