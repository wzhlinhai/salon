package orders_test

import (
	"errors"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/orders"
)

// #710：ADD_ORDER_ITEM 的草稿预览（previewAddOrderItem）必须走只读 Check，不加封账咨询锁；
// 另一事务持排他封账锁时，真实 get_draft 路径仍应成功返回预览，而不是等待锁（旧行为会 Guard 取共享封账锁）。
func TestDraftPreviewAddItemTakesNoClosingAdvisoryLock(t *testing.T) {
	s := open(t)
	order := s.customerOrder(s.line(1))
	draft := s.InsertDraft(t, s.Owner, "add_order_item", orders.AddOrderItemInput{OrderID: id(order["id"]), Item: s.line(1)})
	// 另一个事务持排他封账锁（模拟正在封账），直到测试结束释放。
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if _, err := tx.Exec(t.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1::text || '/closing', 0))`, s.Res.StoreID.String()); err != nil {
		t.Fatal(err)
	}
	// 真实 get_draft 走只读事务的预览路径；另持排他封账锁的封账事务不释放时，预览必须在时限内返回。
	done := make(chan error, 1)
	go func() {
		r := s.HTTPWithToken(t, s.Owner, "get_draft", map[string]any{"id": draft["id"]})
		if r.Status != 200 || r.Body["preview"] == nil || r.Body["preview_error"] != nil {
			done <- errors.New("preview failed: " + r.Detail())
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("get_draft add_order_item preview blocked waiting on closing advisory lock (preview must not lock)")
	}
	dbtest.Rollback(t, tx)
}
