package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestAICompactionMigrationDown(t *testing.T) {
	s := optest.OpenShop(t)
	conversation := uuid.New()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_conversations(tenant_id,store_id,id,staff_id,title,created_at,updated_at) VALUES($1,$2,$3,$4,'压缩',now(),now())`, s.Res.TenantID, s.Res.StoreID, conversation, s.Res.OwnerID)
	dbtest.Exec(t, tx, `INSERT INTO ai_conversation_messages(tenant_id,store_id,conversation_id,role,content,draft_ids,created_at) VALUES($1,$2,$3,'user','原文','{}',now())`, s.Res.TenantID, s.Res.StoreID, conversation)
	dbtest.Exec(t, tx, `INSERT INTO ai_conversation_messages(tenant_id,store_id,conversation_id,role,content,first_kept_ordinal,draft_ids,created_at) VALUES($1,$2,$3,'compaction','摘要',1,'{}',now())`, s.Res.TenantID, s.Res.StoreID, conversation)
	dbtest.Exec(t, tx, `INSERT INTO ai_model_calls(tenant_id,store_id,called_at,model,run_kind,latency_ms,ok) VALUES($1,$2,$3,'m','compaction',1,true)`, s.Res.TenantID, s.Res.StoreID, time.Now())
	dbtest.Commit(t, tx)
	// 压缩记录和 first_kept_ordinal 必须同时有：其它角色带它、压缩记录不带它都不行。
	for name, sql := range map[string]string{
		"user with first kept":    `INSERT INTO ai_conversation_messages(tenant_id,store_id,conversation_id,role,content,first_kept_ordinal,draft_ids,created_at) VALUES($1,$2,$3,'user','x',1,'{}',now())`,
		"compaction without kept": `INSERT INTO ai_conversation_messages(tenant_id,store_id,conversation_id,role,content,draft_ids,created_at) VALUES($1,$2,$3,'compaction','x','{}',now())`,
	} {
		tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
		_, err := tx.Exec(t.Context(), sql, s.Res.TenantID, s.Res.StoreID, conversation)
		dbtest.Rollback(t, tx)
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "23514" || pe.ConstraintName != "ai_conversation_messages_first_kept_check" {
			t.Fatalf("%s: %v", name, err)
		}
	}

	dbtest.MigrateDownTo(t, s.Pool, 72)
	var rows int
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if err := tx.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ai_conversation_messages WHERE conversation_id = $1) + (SELECT count(*) FROM ai_model_calls WHERE run_kind = 'compaction')`, conversation).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("after down: %d rows left, want only the raw message", rows)
	}
	_, err := tx.Exec(t.Context(), `INSERT INTO ai_conversation_messages(tenant_id,store_id,conversation_id,role,content,draft_ids,created_at) VALUES($1,$2,$3,'compaction','x','{}',now())`, s.Res.TenantID, s.Res.StoreID, conversation)
	dbtest.Rollback(t, tx)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23514" || pe.ConstraintName != "ai_conversation_messages_role_check" {
		t.Fatalf("compaction role after down = %v", err)
	}
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	_, err = tx.Exec(t.Context(), `INSERT INTO ai_model_calls(tenant_id,store_id,called_at,model,run_kind,latency_ms,ok) VALUES($1,$2,now(),'m','compaction',1,true)`, s.Res.TenantID, s.Res.StoreID)
	dbtest.Rollback(t, tx)
	if !errors.As(err, &pe) || pe.Code != "23514" || pe.ConstraintName != "ai_model_calls_run_kind_check" {
		t.Fatalf("compaction run_kind after down = %v", err)
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
}
