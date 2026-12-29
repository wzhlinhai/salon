package storeai

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
)

// 页面上下文（#616）不是员工说的话：不当「当前请求」（直接执行的分类器只认当前请求里的话作授权），不算员工说过话；
// #726 起员工原话和页面上下文一样全部去标识（见 ai.Deidentify 测试）。
func TestPageContextIsNotStaffWords(t *testing.T) {
	page := ai.Message{Role: ai.RoleUser, Content: aiconversations.PagePrefix + "正在看的顾客：王姐（顾客编号 x）"}
	words := ai.Message{Role: ai.RoleUser, Content: "给她开个剪发"}
	if conversationRequest(page) || !conversationRequest(words) {
		t.Fatal("page context counted as the request")
	}
	if aiconversations.StaffSpoke(page) || !aiconversations.StaffSpoke(words) {
		t.Fatal("page context counted as staff speaking")
	}
}
