package storeai

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

func TestReminderNumbersComeFromEventsToolResultsAndSystemPrompt(t *testing.T) {
	rc := &runContext{}
	rc.seedNumberFacts("今天营业到 21 点", []ai.Message{
		{Role: ai.RoleUser, Content: `{"amount":"480.00"}`},
		{Role: ai.RoleAssistant, Content: "模型自己说过 555"},
	})
	rc.addFactNumbers(`{"queued":"61"}`)
	rc.addToolNumbers("list_staff", `{"number":"7351"}`)
	for _, ok := range []string{"480 元", "61 单", "工号 7351", "共 21 个", "2026-12-03 10:30\n1. 事"} {
		if body, err := rc.checkReminderNumbers(ok); err != nil || body != ok {
			t.Errorf("checkReminderNumbers(%q) = %q, %v; want it accepted unchanged", ok, body, err)
		}
	}
	// 之前的 assistant 文字不是事实。
	if _, err := rc.checkReminderNumbers("共 555 单"); err == nil || !strings.Contains(err.Error(), "555") {
		t.Fatalf("an assistant-only number was accepted: %v", err)
	}
}

func TestReminderNumbersIgnoreWhatEchoToolsReturn(t *testing.T) {
	rc := &runContext{}
	rc.seedNumberFacts("", nil)
	for _, tool := range []string{"remind_me", "finish", planUpdateName} {
		rc.addToolNumbers(tool, `{"body":"约 999 元"}`)
	}
	if _, err := rc.checkReminderNumbers("约 999 元"); err == nil {
		t.Fatal("a number echoed from the model's own tool arguments became a fact")
	}
}

func TestReminderNumbersRefuseTwiceThenMarkAndNeverTruncate(t *testing.T) {
	rc := &runContext{}
	rc.seedNumberFacts("", nil)
	for i, body := range []string{"约 777 元", "约 888 元"} {
		if _, err := rc.checkReminderNumbers(body); err == nil || err.Error() != reminderNumberRefusal(ai.NumberProblems{Missing: []string{[]string{"777", "888"}[i]}}) {
			t.Fatalf("refusal %d = %v", i+1, err)
		}
	}
	body, err := rc.checkReminderNumbers("约 999 元")
	if err != nil || body != "约 999 元\n\n以下数字未核对：999" {
		t.Fatalf("third body = %q, %v; want the marker appended", body, err)
	}
	// 标注后超过 200 字：继续拒绝，不截断。
	long := strings.Repeat("长", 190) + " 321"
	if _, err := rc.checkReminderNumbers(long); err == nil || err.Error() != "提醒正文须为 1 到 200 字" {
		t.Fatalf("over-long marked body: %v", err)
	}
}

func TestReminderRefusesReceivableSaidAsReceived(t *testing.T) {
	rc := &runContext{}
	rc.seedNumberFacts("", nil)
	rc.addToolNumbers("get_order", `{"receivable":"128.00","payments":[{"method":"cash","paid":"90.00"}]}`)
	_, err := rc.checkReminderNumbers("张先生昨天实收 128 元")
	if err == nil || !strings.Contains(err.Error(), "128 在工具结果里是应收，不是实收") {
		t.Fatalf("err = %v, want the misattribution named", err)
	}
	if body, err := rc.checkReminderNumbers("张先生昨天实收 90 元，应收 128 元"); err != nil || strings.Contains(body, ai.UnverifiedMarker) {
		t.Fatalf("correct body = %q, %v", body, err)
	}
}

func TestReminderNumbersResumedRunDoesNotTrustRefusedBodies(t *testing.T) {
	rc := &runContext{}
	rc.seedNumberFacts("", []ai.Message{
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "remind_me", Name: "remind_me", Arguments: `{"body":"约 777 元"}`}}},
		{Role: ai.RoleTool, ToolCallID: "remind_me", Content: "提醒里的数字 777 没有在事件、工具结果里找到"},
	})
	if _, err := rc.checkReminderNumbers("约 777 元"); err == nil {
		t.Fatal("a number from a refused reminder became a fact after resuming")
	}
}
