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

func TestAIMemoryMetaMigrationBackfillChecksAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	dbtest.MigrateDownTo(t, s.Pool, 78)
	inbox := uuid.New()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_inboxes(tenant_id,store_id,id,staff_id) VALUES($1,$2,$3,$4)`, s.Res.TenantID, s.Res.StoreID, inbox, s.Res.OwnerID)
	for path, content := range map[string]string{"instructions.md": "规矩", "index.md": "索引", "reported.md": "已告知", "notes/a.md": "做法", "progress/p.md": "进行中"} {
		dbtest.Exec(t, tx, `INSERT INTO ai_memory_files(tenant_id,store_id,inbox_id,path,content,updated_at) VALUES($1,$2,$3,$4,$5,now())`, s.Res.TenantID, s.Res.StoreID, inbox, path, content)
	}
	dbtest.Commit(t, tx)

	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	type meta struct {
		kind    *string
		source  string
		durable bool
	}
	practice, progress, unknown, none := "practice", "progress", "weird", (*string)(nil)
	want := map[string]meta{
		"instructions.md": {none, "manual", true}, "index.md": {none, "chat", true}, "reported.md": {none, "chat", true},
		"notes/a.md": {&practice, "chat", true}, "progress/p.md": {&progress, "chat", false},
	}
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	rows, err := tx.Query(t.Context(), `SELECT path, kind, source, durable FROM ai_memory_files WHERE inbox_id = $1`, inbox)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for rows.Next() {
		var path string
		var got meta
		if err := rows.Scan(&path, &got.kind, &got.source, &got.durable); err != nil {
			t.Fatal(err)
		}
		w := want[path]
		if (got.kind == nil) != (w.kind == nil) || (got.kind != nil && *got.kind != *w.kind) || got.source != w.source || got.durable != w.durable {
			t.Fatalf("%s backfilled as kind %v source %s durable %v", path, got.kind, got.source, got.durable)
		}
		seen++
	}
	rows.Close()
	dbtest.Rollback(t, tx)
	if seen != len(want) {
		t.Fatalf("backfilled %d rows, want %d", seen, len(want))
	}

	insert := `INSERT INTO ai_memory_files(tenant_id,store_id,inbox_id,path,content,updated_at,kind,source,durable) VALUES($1,$2,$3,$4,'x',now(),$5,$6,$7)`
	for name, tc := range map[string]struct {
		path, constraint, source string
		kind                     *string
		durable                  bool
	}{
		"note without kind":       {"notes/n1.md", "ai_memory_files_kind_check", "chat", nil, true},
		"note with progress kind": {"notes/n2.md", "ai_memory_files_kind_check", "chat", &progress, true},
		"note with unknown kind":  {"notes/n3.md", "ai_memory_files_kind_check", "chat", &unknown, true},
		"progress as practice":    {"progress/q1.md", "ai_memory_files_kind_check", "chat", &practice, false},
		"progress durable":        {"progress/q2.md", "ai_memory_files_kind_check", "chat", &progress, true},
		"progress without kind":   {"progress/q3.md", "ai_memory_files_kind_check", "chat", nil, false},
		"instructions with kind":  {"instructions.md", "ai_memory_files_kind_check", "manual", &practice, true},
		"unknown source":          {"notes/n4.md", "ai_memory_files_source_check", "robot", &practice, true},
	} {
		other := uuid.New()
		tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
		dbtest.Exec(t, tx, `INSERT INTO ai_inboxes(tenant_id,store_id,id) VALUES($1,$2,$3)`, s.Res.TenantID, s.Res.StoreID, other)
		_, err := tx.Exec(t.Context(), insert, s.Res.TenantID, s.Res.StoreID, other, tc.path, tc.kind, tc.source, tc.durable)
		dbtest.Rollback(t, tx)
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "23514" || pe.ConstraintName != tc.constraint {
			t.Fatalf("%s: %v", name, err)
		}
	}
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_model_calls(tenant_id,store_id,called_at,model,run_kind,latency_ms,ok) VALUES($1,$2,$3,'m','memory',1,true)`, s.Res.TenantID, s.Res.StoreID, time.Now())
	dbtest.Commit(t, tx)

	dbtest.MigrateDownTo(t, s.Pool, 78)
	var columns, calls, files int
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if err := tx.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM information_schema.columns WHERE table_name = 'ai_memory_files' AND column_name IN ('kind','source','durable')), (SELECT count(*) FROM ai_model_calls WHERE run_kind = 'memory'), (SELECT count(*) FROM ai_memory_files WHERE inbox_id = $1)`, inbox).Scan(&columns, &calls, &files); err != nil {
		t.Fatal(err)
	}
	if columns != 0 || calls != 0 || files != len(want) {
		t.Fatalf("after down: columns=%d memory calls=%d files=%d", columns, calls, files)
	}
	_, err = tx.Exec(t.Context(), `INSERT INTO ai_model_calls(tenant_id,store_id,called_at,model,run_kind,latency_ms,ok) VALUES($1,$2,now(),'m','memory',1,true)`, s.Res.TenantID, s.Res.StoreID)
	dbtest.Rollback(t, tx)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23514" || pe.ConstraintName != "ai_model_calls_run_kind_check" {
		t.Fatalf("memory run_kind after down = %v", err)
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
}
