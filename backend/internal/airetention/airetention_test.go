package airetention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/airetention"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func count(t *testing.T, s *optest.Shop, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func exec(t *testing.T, s *optest.Shop, query string, args ...any) {
	t.Helper()
	if _, err := s.Pool.Exec(context.Background(), query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func TestPurgeAllStoresDeletesExpiredAndKeepsFresh(t *testing.T) {
	s := optest.OpenShop(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, settings.Location)
	tid, sid, owner := s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID
	cfg := airetention.DefaultConfig()
	cfg.MemoryVersions = 2
	cfg.BatchSize = 1 // verify batch loop runs multiple iterations

	// Setup an inbox, conversation, closed/active sessions.
	inboxID := uuid.New()
	convID := uuid.New()
	oldSession := uuid.New()
	freshSession := uuid.New()
	activeSession := uuid.New()
	exec(t, s, `INSERT INTO ai_inboxes (id, tenant_id, store_id, staff_id) VALUES ($1,$2,$3,$4)`, inboxID, tid, sid, owner)
	exec(t, s, `INSERT INTO ai_conversations (id, tenant_id, store_id, staff_id, title, created_at, updated_at) VALUES ($1,$2,$3,$4,'t',$5,$5)`, convID, tid, sid, owner, now.Add(-100*24*time.Hour))
	exec(t, s, `INSERT INTO ai_sessions (id, tenant_id, store_id, inbox_id, status, messages, created_at, updated_at) VALUES
		($1,$2,$3,$4,'closed','[]',$5,$5),
		($6,$2,$3,$4,'closed','[]',$7,$7),
		($8,$2,$3,$4,'active','[]',$5,$5)`,
		oldSession, tid, sid, inboxID, now.Add(-31*24*time.Hour),
		freshSession, now.Add(-10*24*time.Hour),
		activeSession,
	)

	// 1. ai_chat_traces (7d)
	exec(t, s, `INSERT INTO ai_chat_traces (id, tenant_id, store_id, conversation_id, run_id, ok, messages, created_at) VALUES
		($1,$2,$3,$4,$5,true,'[]',$6),
		($7,$2,$3,$4,$8,true,'[]',$9)`,
		uuid.New(), tid, sid, convID, uuid.New(), now.Add(-8*24*time.Hour),
		uuid.New(), uuid.New(), now.Add(-2*24*time.Hour),
	)

	// 2. ai_tool_calls (90d)
	exec(t, s, `INSERT INTO ai_tool_calls (id, tenant_id, store_id, called_at, run_kind, tool_name, channel, ok, error_kind, latency_ms, outcome) VALUES
		($1,$2,$3,$4,'chat','list_orders','ai_chat',true,'none',10,'read'),
		($5,$2,$3,$6,'chat','list_orders','ai_chat',true,'none',10,'read')`,
		uuid.New(), tid, sid, now.Add(-91*24*time.Hour),
		uuid.New(), now.Add(-30*24*time.Hour),
	)

	// 3. ai_model_calls (90d)
	exec(t, s, `INSERT INTO ai_model_calls (id, tenant_id, store_id, called_at, model, run_kind, inbox_id, session_id, latency_ms, ok) VALUES
		($1,$2,$3,$4,'m','store',$5,$6,10,true),
		($7,$2,$3,$8,'m','store',$5,$9,10,true)`,
		uuid.New(), tid, sid, now.Add(-91*24*time.Hour), inboxID, oldSession,
		uuid.New(), now.Add(-30*24*time.Hour), freshSession,
	)

	// 4. ai_classifier_checks (30d)
	exec(t, s, `INSERT INTO ai_classifier_checks (id, tenant_id, store_id, inbox_id, session_id, tool, decision, source, created_at) VALUES
		($1,$2,$3,$4,$5,'t','allow','rule',$6),
		($7,$2,$3,$4,$8,'t','allow','rule',$9)`,
		uuid.New(), tid, sid, inboxID, oldSession, now.Add(-31*24*time.Hour),
		uuid.New(), freshSession, now.Add(-10*24*time.Hour),
	)

	// 5. ai_inbox_events (30d, terminal only)
	oldDoneEvent := uuid.New()
	freshDoneEvent := uuid.New()
	oldPendingEvent := uuid.New()
	exec(t, s, `INSERT INTO ai_inbox_events (id, tenant_id, store_id, inbox_id, session_id, kind, source_key, payload, status, not_before, created_at, done_at) VALUES
		($1,$2,$3,$4,$5,'k','sk1','{}','done',$6,$6,$6),
		($7,$2,$3,$4,$8,'k','sk2','{}','done',$9,$9,$9),
		($10,$2,$3,$4,$11,'k','sk3','{}','pending',$6,$6,NULL)`,
		oldDoneEvent, tid, sid, inboxID, oldSession, now.Add(-31*24*time.Hour),
		freshDoneEvent, freshSession, now.Add(-10*24*time.Hour),
		oldPendingEvent, activeSession,
	)

	// 6. ai_memory_versions (keep latest 2 per inbox+path)
	for i := 0; i < 4; i++ {
		at := now.Add(-time.Duration(4-i) * 24 * time.Hour)
		exec(t, s, `INSERT INTO ai_memory_versions (id, tenant_id, store_id, inbox_id, path, content, durable, existed, file_source, action, origin, created_at) VALUES
			($1,$2,$3,$4,'core.md','c',true,true,'store_ai','overwrite','auto',$5)`,
			uuid.New(), tid, sid, inboxID, at,
		)
	}

	// 7. ai_outbox (30d, sent/withdrawn only)
	oldSentOutbox := uuid.New()
	freshSentOutbox := uuid.New()
	oldQueuedOutbox := uuid.New()
	exec(t, s, `INSERT INTO ai_outbox (id, tenant_id, store_id, recipient_id, session_id, tier, subject_kind, subject_id, body, status, queued_at, sent_at) VALUES
		($1,$2,$3,$4,$5,'daily','order',$12,'b','sent',$6,$6),
		($7,$2,$3,$4,$8,'daily','order',$12,'b','sent',$9,$9),
		($10,$2,$3,$4,$11,'daily','order',$12,'b','queued',$6,NULL)`,
		oldSentOutbox, tid, sid, owner, oldSession, now.Add(-31*24*time.Hour),
		freshSentOutbox, freshSession, now.Add(-10*24*time.Hour),
		oldQueuedOutbox, activeSession, uuid.New(),
	)

	res, err := airetention.PurgeAllStores(context.Background(), s.Pool, now, cfg, nil)
	if err != nil {
		t.Fatalf("PurgeAllStores: %v", err)
	}
	if res.ChatTraces != 1 || res.ToolCalls != 1 || res.ModelCalls != 1 || res.ClassifierChecks != 1 ||
		res.MemoryVersions != 2 || res.InboxEvents != 1 || res.Outbox != 1 || res.Sessions != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}

	for _, tc := range []struct {
		table string
		want  int
	}{
		{"ai_chat_traces", 1},
		{"ai_tool_calls", 1},
		{"ai_model_calls", 1},
		{"ai_classifier_checks", 1},
		{"ai_memory_versions", 2},
		{"ai_inbox_events", 2}, // fresh done + old pending
		{"ai_outbox", 2},       // fresh sent + old queued
		{"ai_sessions", 2},     // fresh closed + old active
	} {
		if got := count(t, s, `SELECT count(*) FROM `+tc.table+` WHERE store_id = $1`, sid); got != tc.want {
			t.Fatalf("%s count = %d, want %d", tc.table, got, tc.want)
		}
	}

	// 验证低权限运行角色（NOSUPERUSER NOBYPASSRLS）下 list_stores_for_retention() 仍能枚举到门店。
	var listed int
	if err := s.Pool.QueryRow(context.Background(), `SELECT count(*) FROM public.list_stores_for_retention() WHERE tenant_id = $1 AND store_id = $2`, tid, sid).Scan(&listed); err != nil {
		t.Fatalf("list_stores_for_retention: %v", err)
	}
	if listed != 1 {
		t.Fatalf("list_stores_for_retention returned %d, want 1", listed)
	}
}
