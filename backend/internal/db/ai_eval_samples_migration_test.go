package db_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// 00106：抽样用例表和已抽营业日表都有行级隔离；同一门店同一来源只能存一条；往下迁移两张表一起删。
func TestAIEvalSamplesMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	exists := func() bool {
		var ok bool
		if err := s.Pool.QueryRow(t.Context(), `SELECT to_regclass('ai_eval_samples') IS NOT NULL AND to_regclass('ai_eval_sample_days') IS NOT NULL`).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !exists() {
		t.Fatal("tables missing after up")
	}
	for _, table := range []string{"ai_eval_samples", "ai_eval_sample_days"} {
		var rls bool
		if err := s.Pool.QueryRow(t.Context(), `SELECT relrowsecurity FROM pg_class WHERE oid = $1::regclass`, table).Scan(&rls); err != nil || !rls {
			t.Fatalf("%s row security = %v, err = %v", table, rls, err)
		}
	}
	dbtest.MigrateDownTo(t, s.Pool, 103) // 104、105 号给别的在途工单留着，往下一步就到 103
	if exists() {
		t.Fatal("tables still exist after down")
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if !exists() {
		t.Fatal("tables missing after up again")
	}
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
	other, err := staff.Bootstrap(t.Context(), s.Pool, staff.BootstrapInput{
		TenantName: "第二家", StoreName: "第二家", OwnerName: "李老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	tx := dbtest.AppTx(t, s.Pool, other.TenantID)
	defer dbtest.Rollback(t, tx)
	var n int
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM ai_eval_samples`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("another tenant sees %d samples, err = %v", n, err)
	}
}
