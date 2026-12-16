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
	if err := db.InTenant(t.Context(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(t.Context(), q, s.Res.StoreID, nil)
		inboxID = inbox.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	insert := func() error {
		_, err := s.Pool.Exec(t.Context(), `INSERT INTO ai_memory_files (tenant_id, store_id, inbox_id, path, content, updated_at, source) VALUES ($1, $2, $3, 'core.md', '- 规则（topics/a.md）', now(), 'auto')`,
			s.Res.TenantID, s.Res.StoreID, inboxID)
		return err
	}
	assertMigrationRoundTrip(t, s.Pool, 101,
		func() {
			if err := insert(); err != nil {
				t.Fatalf("core.md rejected: %v", err)
			}
		},
		func() {
			if rows := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_memory_files", "path = 'core.md'"); rows != 0 {
				t.Fatalf("after down: core.md rows = %d, want none", rows)
			}
			if err := insert(); err == nil {
				t.Fatal("after down: core.md was accepted")
			}
		},
	)
}
