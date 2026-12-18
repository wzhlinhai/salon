package aftersales_test

import (
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"testing"
)

// 售后单创建和审批都在提交后才唤醒 worker：写操作成功一次唤醒（事件新写入），回滚时不唤醒。
func TestAftersaleEventWakesOnlyAfterCommit(t *testing.T) {
	f := open(t)
	count := 0
	t.Cleanup(inboxevent.SetWakeHookForTest(func() { count++ }))
	f.now("2026-10-01", 12)
	order := f.paidOrder(payment("cash", "100"))
	// create_aftersale 写 aftersale_created 事件并在提交后唤醒一次。
	created := f.create(id(order["id"]), "partial_refund", "先观察", payment("cash", "10"))
	if count != 1 {
		t.Fatalf("wakes after create commit = %d, want 1", count)
	}
	// approve_aftersale 写 aftersale_resolved 事件并在提交后唤醒一次。
	f.approve(id(created["id"]), nil)
	if count != 2 {
		t.Fatalf("wakes after approve commit = %d, want 2", count)
	}
	// 已被拒绝的售后单再次审批：回滚，不应有新唤醒/事件。
	f.refused(f.MustCaller(f.Owner), "approve_aftersale", map[string]any{"id": created["id"]}, 409, "售后单已审批")
	if count != 2 {
		t.Fatalf("wakes after rejected retry = %d, want still 2", count)
	}
}
