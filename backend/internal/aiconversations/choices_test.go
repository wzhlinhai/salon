package aiconversations

import (
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

func TestSelectedCardHistory(t *testing.T) {
	staff, queue, block := uuid.New(), uuid.New(), uuid.New()
	raw := fmt.Sprintf(`[
 {"op":"fill_rotation","slots":{},"rotation":{"staff":{"text":"阿峰","id":"%[1]s"},"queue":{"id":"%[2]s"}},"ask":"13800000001"},
 {"op":"fill_block","block":{"staff":{"id":"%[2]s"}},"payload":{"staff":{"text":"阿峰","id":"%[1]s"},"block":{"id":"%[3]s","text":"13800000001"}},"ask":"阿峰"},
 {"op":"fill_order","payload":{"gender":"13800000001"},"ask":"谁"},
 {"op":"fill_order","payload":{"gender":"male"}},
 {"op":"fill_order","slots":{"gender":"female"},"ask":"谁","draft_id":"%[3]s"}
 ]`, staff, queue, block)
	messages, _ := historyFromRows([]dbgen.AiConversationMessage{{Role: ai.RoleAssistant, Content: "请点选", Choices: []byte(raw)}}, nil)
	want := fmt.Sprintf(`【已选槽位】{"op":"fill_rotation","ids":{"queue_id":"%s","staff_id":"%s"}}；{"op":"fill_block","ids":{"block_id":"%s","staff_id":"%s"}}`, queue, staff, block, staff)
	if len(messages) != 2 || messages[1].Content != want {
		t.Fatalf("history: %+v", messages)
	}
}
