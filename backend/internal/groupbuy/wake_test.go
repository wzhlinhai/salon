package groupbuy_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/groupbuy"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
)

// 团购核销在提交后才唤醒 worker：提交前不唤醒、提交后一次；回滚（幂等键冲突被拒）不唤醒也不写事件。
func TestRedeemWakesWorkerOnlyAfterCommit(t *testing.T) {
	e := newOrderEnv(t)
	count := 0
	t.Cleanup(inboxevent.SetWakeHookForTest(func() { count++ }))
	before := func() int { return count }
	key := "redeem-wake-after-commit"
	// 一次正常的核销：事件写入并提交后通知 worker 一次。
	e.Call(t, e.Owner, "redeem_coupon", groupbuy.CouponRequest{Platform: "douyin", CouponCode: key, Key: key}, 200)
	if got := before(); got != 1 {
		t.Fatalf("wakes after redeemed commit = %d, want 1 (only after commit)", got)
	}
	if events := eventsOfKind(t, e, "coupon_redeemed"); len(events) != 1 {
		t.Fatalf("coupon_redeemed events = %d", len(events))
	}
	// 再用同一幂等键配上不同券码：L策略检查在事务里失败回滚，不写事件也不唤醒。
	bad := e.Call(t, e.Owner, "redeem_coupon", groupbuy.CouponRequest{Platform: "douyin", CouponCode: "another-code", Key: key}, 409)
	if bad.Status != 409 || bad.Detail() != "幂等键已用于其他券" {
		t.Fatalf("reused key status = %d detail=%q body=%v", bad.Status, bad.Detail(), bad.Body)
	}
	if got := before(); got != 1 {
		t.Fatalf("wakes after rolled-back redeem = %d, want still 1", got)
	}
}
