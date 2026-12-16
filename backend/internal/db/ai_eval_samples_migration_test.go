package db_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 00105：抽样用例表和已抽营业日表都有行级隔离；同一门店同一来源只能存一条；往下迁移两张表一起删。
func TestAIEvalSamplesMigrationUpAndDown(t *testing.T) {
	pool := dbtest.NewPool(t)
	tables := []string{"ai_eval_samples", "ai_eval_sample_days"}
	assertMigrationRoundTrip(t, pool, 104, // 往下一步：只撤本迁移（104 是 #618 的别名表）
		func() { requireTableRLS(t, pool, tables...) },
		func() {
			for _, table := range tables {
				if tableExists(t, pool, table) {
					t.Fatalf("%s still exists after down", table)
				}
			}
		},
	)
}

func TestAIEvalSamplesRejectDuplicateSourcesAndHideFromOtherTenants(t *testing.T) {
	s := optest.OpenShop(t)
	source := uuid.New()
	insert := `INSERT INTO ai_eval_samples (tenant_id, store_id, source_kind, source_id, signal, sampled_on, question, created_at) VALUES ($1,$2,'chat_turn',$3,'tool_error','2026-11-27','问题',now())`
	if _, err := s.Pool.Exec(t.Context(), insert, s.Res.TenantID, s.Res.StoreID, source); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(t.Context(), insert, s.Res.TenantID, s.Res.StoreID, source); err == nil {
		t.Fatal("the same source was stored twice")
	}
	other := secondTenant(t, s.Pool)
	if n := dbtest.Count(t, s.Pool, other.TenantID, "ai_eval_samples", ""); n != 0 {
		t.Fatalf("another tenant sees %d samples", n)
	}
}
