package groupbuy_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/groupbuy"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/orders"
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

// 取消关联 link/unlink 的团购券事件也在提交后唤醒：核销 1 次，link 再 1 次，unlink 再 1 次；已取消关联再取消是业务拒绝回滚，不增加唤醒（#721）。
func TestLinkUnlinkWakeAfterCommitAndRollbackNoWake(t *testing.T) {
	e := newOrderEnv(t)
	count := 0
	t.Cleanup(inboxevent.SetWakeHookForTest(func() { count++ }))
	deal := e.deal("douyin", "唤醒券", "99.00", e.item("唤醒项目", "298.00"))
	c := e.coupon("wake-link")
	if count != 1 {
		t.Fatalf("redeem wake = %d want 1", count)
	}
	order := e.order(e.item("履约", "398.00"))
	if r := e.link(c.id, deal, order); r.Status != 200 {
		t.Fatal(r)
	}
	if count != 2 {
		t.Fatalf("link wake = %d want 2", count)
	}
	e.Call(t, e.Owner, "unlink_coupon_order", groupbuy.UnlinkCouponOrderInput{RedemptionID: c.id}, 200)
	if count != 3 {
		t.Fatalf("unlink wake = %d want 3", count)
	}
	bad := e.Call(t, e.Owner, "unlink_coupon_order", groupbuy.UnlinkCouponOrderInput{RedemptionID: c.id}, 409)
	if bad.Detail() != "团购券没有关联订单" {
		t.Fatalf("second unlink detail = %q", bad.Detail())
	}
	if count != 3 {
		t.Fatalf("rollback unlink wake = %d want 3", count)
	}
}

// 撤单释放团购券（payments.releaseGroupbuy 写 coupon_unlinked）在撤单提交后唤醒：成功 1 次；撤单失败/被拒回滚不唤醒。
func TestVoidOrderCouponUnlinkedWakesAfterCommit(t *testing.T) {
	e := newOrderEnv(t)
	deal := e.deal("douyin", "撤单唤醒", "99.00", e.item("撤单唤醒项目", "298.00"))
	// 用已存在的方法在独立店铺里做核销，避免与前面的计数混在一起。
	c := e.coupon("wake-void")
	order := e.order(e.item("履约", "398.00"))
	if r := e.link(c.id, deal, order); r.Status != 200 {
		t.Fatal(r)
	}
	e.checkout(order, cash("100.00"))
	count := 0
	t.Cleanup(inboxevent.SetWakeHookForTest(func() { count++ }))
	// 原单撤单成功：提交后事件 coupon_unlinked 新写入 → 唤醒一次。
	e.Call(t, e.Owner, "void_order", orders.VoidOrderInput{OrderID: order, Reason: "测试撤单释放券"}, 200)
	if count != 1 {
		t.Fatalf("void-order wake after commit = %d, want 1", count)
	}
	if events := eventsOfKind(t, e, "coupon_unlinked"); len(events) != 1 {
		t.Fatalf("coupon_unlinked events = %+v", events)
	}
	// 再撤一次已被撤的单：业务回滚，不写事件也不该再唤醒。
	countBefore := count
	bad := e.Call(t, e.Owner, "void_order", orders.VoidOrderInput{OrderID: order, Reason: "重复撤单"}, 409)
	if bad.Detail() != "单已撤" {
		t.Fatalf("second void detail = %q", bad.Detail())
	}
	if count != countBefore {
		t.Fatalf("failed void-order wake count changed from %d to %d", countBefore, count)
	}
}
