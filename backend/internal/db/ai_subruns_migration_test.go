package db_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestAISubRunsMigrationUpAndDown(t *testing.T) {
	pool := dbtest.NewPool(t)
	assertMigrationRoundTrip(t, pool, 79,
		func() {
			requireTableRLS(t, pool, "ai_subruns")
			requireTablePriv(t, pool, "ai_subruns", "INSERT", true)
			if !columnExists(t, pool, "ai_model_calls", "subrun_id") {
				t.Fatal("ai_model_calls.subrun_id missing")
			}
		},
		func() {
			if tableExists(t, pool, "ai_subruns") || columnExists(t, pool, "ai_model_calls", "subrun_id") {
				t.Fatal("ai_subruns or subrun_id still exists after down")
			}
		},
	)
}

func TestAISubRunsConstraints(t *testing.T) {
	s := optest.OpenShop(t)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	inbox, session := uuid.New(), uuid.New()
	dbtest.Exec(t, tx, `INSERT INTO ai_inboxes(tenant_id,store_id,id) VALUES($1,$2,$3)`, s.Res.TenantID, s.Res.StoreID, inbox)
	dbtest.Exec(t, tx, `INSERT INTO ai_sessions(tenant_id,store_id,id,inbox_id,status,created_at,updated_at) VALUES($1,$2,$3,$4,'active',now(),now())`, s.Res.TenantID, s.Res.StoreID, session, inbox)
	insert := `INSERT INTO ai_subruns(tenant_id,store_id,session_id,parent_tool_call_id,task,status,created_at,updated_at) VALUES($1,$2,$3,$4,'查',$5,now(),now())`
	dbtest.Exec(t, tx, insert, s.Res.TenantID, s.Res.StoreID, session, "call-1", "running")

	for _, tc := range []struct {
		constraint, sql string
		args            []any
	}{
		{"ai_subruns_session_call", insert, []any{s.Res.TenantID, s.Res.StoreID, session, "call-1", "running"}},
		{"ai_subruns_status_check", insert, []any{s.Res.TenantID, s.Res.StoreID, session, "call-2", "paused"}},
		{"ai_subruns_owner_check", `INSERT INTO ai_subruns(tenant_id,store_id,parent_tool_call_id,task,created_at,updated_at) VALUES($1,$2,'call-3','查',now(),now())`, []any{s.Res.TenantID, s.Res.StoreID}},
	} {
		dbtest.Exec(t, tx, "SAVEPOINT before_case")
		_, err := tx.Exec(t.Context(), tc.sql, tc.args...)
		requirePgErr(t, err, "", tc.constraint)
		dbtest.Exec(t, tx, "ROLLBACK TO SAVEPOINT before_case")
	}
}

func TestAISubRunsDelegateRunKindAndDownDropsItsCalls(t *testing.T) {
	s := optest.OpenShop(t)
	insertCall := `INSERT INTO ai_model_calls(tenant_id,store_id,called_at,model,run_kind,latency_ms,ok) VALUES($1,$2,now(),'m','delegate',1,true)`
	dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, insertCall, s.Res.TenantID, s.Res.StoreID)

	dbtest.MigrateDownTo(t, s.Pool, 79)
	if calls := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_model_calls", "run_kind = 'delegate'"); calls != 0 {
		t.Fatalf("delegate calls after down = %d", calls)
	}
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "ai_model_calls_run_kind_check", insertCall, s.Res.TenantID, s.Res.StoreID)
	migrateUp(t, s.Pool)
}
