package optest

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// SaveAnswer 在调用者名下存一条助手消息，供测试通过 HTTP 点选。
func (s *Shop) SaveAnswer(t testing.TB, caller ops.Caller, answer ai.Answer) dbgen.AiConversationMessage {
	t.Helper()
	var msg dbgen.AiConversationMessage
	ctx := t.Context()
	err := db.InTenant(ctx, s.Pool, caller.TenantID, func(q *dbgen.Queries) error {
		conv, err := aiconversations.OpenConversation(ctx, q, caller, s.Now(), nil, "点选")
		if err != nil {
			return err
		}
		msg, err = aiconversations.AddAssistantMessage(ctx, q, caller, conv.ID, uuid.New(), s.Now(), answer)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return msg
}
