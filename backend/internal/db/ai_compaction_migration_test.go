package db_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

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
	for _, sql := range []string{
		`INSERT INTO ai_conversation_messages(tenant_id,store_id,conversation_id,role,content,first_kept_ordinal,draft_ids,created_at) VALUES($1,$2,$3,'user','x',1,'{}',now())`,
		`INSERT INTO ai_conversation_messages(tenant_id,store_id,conversation_id,role,content,draft_ids,created_at) VALUES($1,$2,$3,'compaction','x','{}',now())`,
	} {
		requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "ai_conversation_messages_first_kept_check", sql, s.Res.TenantID, s.Res.StoreID, conversation)
	}

	dbtest.MigrateDownTo(t, s.Pool, 72)
	rows := dbtest.QueryScalar[int](t, s.Pool, s.Res.TenantID,
		`SELECT (SELECT count(*) FROM ai_conversation_messages WHERE conversation_id = $1) + (SELECT count(*) FROM ai_model_calls WHERE run_kind = 'compaction')`, conversation)
	if rows != 1 {
		t.Fatalf("after down: %d rows left, want only the raw message", rows)
	}
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "ai_conversation_messages_role_check",
		`INSERT INTO ai_conversation_messages(tenant_id,store_id,conversation_id,role,content,draft_ids,created_at) VALUES($1,$2,$3,'compaction','x','{}',now())`, s.Res.TenantID, s.Res.StoreID, conversation)
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "ai_model_calls_run_kind_check",
		`INSERT INTO ai_model_calls(tenant_id,store_id,called_at,model,run_kind,latency_ms,ok) VALUES($1,$2,now(),'m','compaction',1,true)`, s.Res.TenantID, s.Res.StoreID)
	migrateUp(t, s.Pool)
}
