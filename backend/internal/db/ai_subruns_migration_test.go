package db_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// subRunsState 报告 ai_subruns 表在不在、有没有开行级安全、salon_app 能不能插入，以及 ai_model_calls 有没有 subrun_id 列。
func subRunsState(t *testing.T, s *optest.Shop) (exists, rls, appCanInsert, callsColumn bool) {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(t.Context(), `SELECT to_regclass('ai_subruns') IS NOT NULL, EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'ai_model_calls' AND column_name = 'subrun_id')`).Scan(&exists, &callsColumn); err != nil {
		t.Fatal(err)
	}
	if !exists {
		return false, false, false, callsColumn
	}
	if err := tx.QueryRow(t.Context(), `SELECT relrowsecurity, has_table_privilege('salon_app', 'ai_subruns', 'INSERT') FROM pg_class WHERE oid = 'ai_subruns'::regclass`).Scan(&rls, &appCanInsert); err != nil {
		t.Fatal(err)
	}
	return exists, rls, appCanInsert, callsColumn
}

func sqlCode(err error) (code, constraint string) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code, pe.ConstraintName
	}
	return "", ""
}

func TestAISubRunsMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	if exists, rls, canInsert, column := subRunsState(t, s); !exists || !rls || !canInsert || !column {
		t.Fatalf("after up: exists = %v, rls = %v, app can insert = %v, subrun_id column = %v", exists, rls, canInsert, column)
	}
	dbtest.MigrateDownTo(t, s.Pool, 79)
	if exists, _, _, column := subRunsState(t, s); exists || column {
		t.Fatalf("after down: ai_subruns exists = %v, subrun_id column = %v", exists, column)
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if exists, rls, canInsert, column := subRunsState(t, s); !exists || !rls || !canInsert || !column {
		t.Fatalf("after up again: exists = %v, rls = %v, app can insert = %v, subrun_id column = %v", exists, rls, canInsert, column)
	}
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
		name, constraint string
		sql              string
		args             []any
	}{
		{"same call twice under one owner", "ai_subruns_session_call", insert, []any{s.Res.TenantID, s.Res.StoreID, session, "call-1", "running"}},
		{"unknown status", "ai_subruns_status_check", insert, []any{s.Res.TenantID, s.Res.StoreID, session, "call-2", "paused"}},
		{"no owner", "ai_subruns_owner_check", `INSERT INTO ai_subruns(tenant_id,store_id,parent_tool_call_id,task,created_at,updated_at) VALUES($1,$2,'call-3','查',now(),now())`, []any{s.Res.TenantID, s.Res.StoreID}},
	} {
		dbtest.Exec(t, tx, "SAVEPOINT before_case")
		_, err := tx.Exec(t.Context(), tc.sql, tc.args...)
		if _, constraint := sqlCode(err); constraint != tc.constraint {
			t.Fatalf("%s: err = %v, want constraint %s", tc.name, err, tc.constraint)
		}
		dbtest.Exec(t, tx, "ROLLBACK TO SAVEPOINT before_case")
	}
}

func TestAISubRunsDelegateRunKindAndDownDropsItsCalls(t *testing.T) {
	s := optest.OpenShop(t)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_model_calls(tenant_id,store_id,called_at,model,run_kind,latency_ms,ok) VALUES($1,$2,now(),'m','delegate',1,true)`, s.Res.TenantID, s.Res.StoreID)
	dbtest.Commit(t, tx)

	dbtest.MigrateDownTo(t, s.Pool, 79)
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	var calls int
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM ai_model_calls WHERE run_kind = 'delegate'`).Scan(&calls); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("delegate calls after down = %d", calls)
	}
	_, err := tx.Exec(t.Context(), `INSERT INTO ai_model_calls(tenant_id,store_id,called_at,model,run_kind,latency_ms,ok) VALUES($1,$2,now(),'m','delegate',1,true)`, s.Res.TenantID, s.Res.StoreID)
	dbtest.Rollback(t, tx)
	if code, constraint := sqlCode(err); code != "23514" || constraint != "ai_model_calls_run_kind_check" {
		t.Fatalf("delegate run_kind after down = %v", err)
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
}
