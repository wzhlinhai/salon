package airetention_test

import (
	"context"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/airetention"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 没随消息发出去的附件过一天清掉；发出去的不论多旧都留着，刚加的也留着。
func TestPurgeRemovesOnlyUnsentAttachments(t *testing.T) {
	s := optest.OpenShop(t)
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	tid, sid, owner := s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID
	const conversation, message = "00000000-0000-7000-8000-000000000001", "00000000-0000-7000-8000-000000000002"
	exec(t, s, `INSERT INTO ai_conversations (id, tenant_id, store_id, staff_id, title, created_at, updated_at) VALUES ($1,$2,$3,$4,'t',$5,$5)`, conversation, tid, sid, owner, now)
	exec(t, s, `INSERT INTO ai_conversation_messages (id, tenant_id, store_id, conversation_id, role, content, created_at) VALUES ($1,$2,$3,$4,'user','看',$5)`, message, tid, sid, conversation, now)
	add := func(name string, messageID any, at time.Time) {
		exec(t, s, `INSERT INTO ai_message_attachments (tenant_id, store_id, staff_id, message_id, kind, name, body, added_at) VALUES ($1,$2,$3,$4,'file',$5,'字',$6)`, tid, sid, owner, messageID, name, at)
	}
	add("旧的没发", nil, now.Add(-25*time.Hour))
	add("刚加的", nil, now.Add(-23*time.Hour))
	add("发出去的", message, now.Add(-90*24*time.Hour))
	res, err := airetention.PurgeAllStores(context.Background(), s.Pool, now, airetention.DefaultConfig(), nil)
	if err != nil || res.Attachments != 1 {
		t.Fatalf("purged %d, err = %v", res.Attachments, err)
	}
	if n := count(t, s, `SELECT count(*) FROM ai_message_attachments WHERE store_id = $1 AND name <> '旧的没发'`, sid); n != 2 {
		t.Fatalf("kept = %d, want 2", n)
	}
}
