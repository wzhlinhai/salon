package storeai_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

const maskPhoneText = "13812345678"

// 草稿摘要里的完整手机号在 AI 输出里也打码：员工对话的「草稿结果」说明（同时进模型历史和会话）与提醒话题下的跟进、ai_draft_feedback。
func TestDraftSummaryMaskedInConversationResolvedNote(t *testing.T) {
	model := aitest.Const("好的")
	shop, now, _, _ := chatShop(t, model)
	// 草稿确认/拒绝的「结果说明」和提醒跟进摘要一律打码保存（产品口径：AI 生成的说明不再还原原号）；草稿视图仍按 customer.full_phone 权限显示原值（见 drafts 测试）。
	drafter, drafterToken := shop.Hire("店长小王", "003", "wang01", shop.Role("店长"))
	conversationID, draftID, draft := draftedConversation(t, shop, drafter, drafterToken, now)
	if _, err := shop.Pool.Exec(t.Context(), "UPDATE ai_drafts SET summary=$1, utterance=$2 WHERE id=$3", "给 "+maskPhoneText+" 建顾客", maskPhoneText+" 帮我建", draftID); err != nil {
		t.Fatal(err)
	}
	shop.Call(t, shop.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	conversation := getConversation(t, shop, drafterToken, conversationID.String())
	text := strings.Join(messageSummary(conversation), "\n")
	if strings.Contains(text, maskPhoneText) || !strings.Contains(text, "草稿「给 138****5678 建顾客」已确认") {
		t.Fatalf("conversation note not masked: %v", messageSummary(conversation))
	}
	asked := model.Request(1).Messages
	if len(asked) == 0 {
		t.Fatal("model was not called for the draft result")
	}
	joined := ""
	for _, m := range asked {
		joined += m.Content + "\n"
	}
	if strings.Contains(joined, maskPhoneText) || !strings.Contains(joined, "草稿「给 138****5678 建顾客」已确认") {
		t.Fatalf("model history carries unmasked summary or lost the note: %s", joined)
	}
}

func TestDraftSummaryMaskedInReminderFollowUp(t *testing.T) {
	f := newReminderDraftFixture(t)
	if _, err := f.shop.Pool.Exec(t.Context(), "UPDATE ai_drafts SET summary=$1 WHERE id=$2", "给 "+maskPhoneText+" 建顾客", f.draftID); err != nil {
		t.Fatal(err)
	}
	f.reject(t, "名字不对")
	replies := f.replies(t)
	if len(replies) != 1 || replies[0] != "草稿「给 138****5678 建顾客」已拒绝：名字不对" {
		t.Fatalf("follow-up leaks phone: %v", replies)
	}
	if n := dbtest.Count(t, f.shop.Pool, f.shop.Res.TenantID, "ai_draft_feedback", "note LIKE $1", "%"+maskPhoneText+"%"); n != 0 {
		t.Fatalf("ai_draft_feedback leaks phone: %d rows", n)
	}
	f2 := newReminderDraftFixture(t)
	if _, err := f2.shop.Pool.Exec(t.Context(), "UPDATE ai_drafts SET summary=$1 WHERE id=$2", "给 "+maskPhoneText+" 建顾客", f2.draftID); err != nil {
		t.Fatal(err)
	}
	f2.confirm(t)
	if replies := f2.replies(t); len(replies) != 1 || replies[0] != "草稿「给 138****5678 建顾客」已确认" {
		t.Fatalf("confirmed follow-up leaks phone: %v", replies)
	}
}
