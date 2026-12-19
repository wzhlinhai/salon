package storeai_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// answer_my_request 是普通写操作、不经 worker 同轮处理：员工回答交办（request_answered）在事务提交后才唤醒门店 AI worker 一次；被拒回答（409）不唤醒（#721）。
func TestAnswerMyRequestWakesStoreAIOnlyAfterCommit(t *testing.T) {
	shop, _, token, id, _ := answerSetup(t, "ask", []string{"yes", "no"})
	count := 0
	t.Cleanup(inboxevent.SetWakeHookForTest(func() { count++ }))
	bad := shop.Call(t, token, "answer_my_request", answerArgs(id, "maybe", ""), 409)
	if bad.Detail() != "请选择交办给出的选项" {
		t.Fatalf("bad detail = %q", bad.Detail())
	}
	if count != 0 {
		t.Fatalf("rejected answer woke worker %d times, want 0", count)
	}
	r := shop.Call(t, token, "answer_my_request", answerArgs(id, "yes", ""), 200)
	if r.Body["status"] != "answered" {
		t.Fatalf("result = %v", r.Body)
	}
	if count != 1 {
		t.Fatalf("committed answer woke worker %d times, want 1", count)
	}
	// 再答同一交办：事务回滚（已处理），不唤醒也不写事件。
	again := shop.Call(t, token, "answer_my_request", answerArgs(id, "no", ""), 409)
	if again.Detail() != "这条交办已经处理过了" {
		t.Fatalf("again detail = %q", again.Detail())
	}
	if count != 1 {
		t.Fatalf("rolled-back answer woke worker %d times, want still 1", count)
	}
	_ = storeai.Subject{}
	_ = optest.Result{}
}
