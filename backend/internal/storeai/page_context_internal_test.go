package storeai

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
)

// 页面上下文（#616）不是员工说的话：不当「当前请求」（直接执行的分类器只认当前请求里的话作授权），不原样发给模型（要去标识），
// 也不算员工说过话。
func TestPageContextIsNotStaffWords(t *testing.T) {
	page := ai.Message{Role: ai.RoleUser, Content: aiconversations.PagePrefix + "正在看的顾客：王姐（顾客编号 x）"}
	words := ai.Message{Role: ai.RoleUser, Content: "给她开个剪发"}
	if conversationRequest(page) || !conversationRequest(words) {
		t.Fatal("page context counted as the request")
	}
	if exempt := employeeWords([]ai.Message{words, page}); exempt(page) || !exempt(words) {
		t.Fatal("page context sent as staff words")
	}
	if staffSpoke(page) || !staffSpoke(words) {
		t.Fatal("page context counted as staff speaking")
	}
}
