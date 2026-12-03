package settings_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// changes 由老板通过 HTTP 批量修改设置；want 不为 0 时检查状态码。
func (s *shop) changes(from string, want int, items ...map[string]any) optest.Result {
	s.t.Helper()
	list := make([]any, len(items))
	for i, it := range items {
		list[i] = it
	}
	r := s.HTTP(s.t, &s.owner, "change_settings", map[string]any{"effective_from": from, "changes": list})
	if want != 0 && r.Status != want {
		s.t.Fatalf("change_settings from %s: got %d %v, want %d", from, r.Status, r.Body, want)
	}
	return r
}

func item(key string, value any) map[string]any { return map[string]any{"key": key, "value": value} }

// valueOn 返回某一天执行的设置项取值。
func (s *shop) valueOn(key, date string) map[string]any {
	s.t.Helper()
	return setting(s.t, s.HTTP(s.t, &s.owner, "get_settings", map[string]any{"date": date}), key)
}

func TestChangeSettingsIsAtomic(t *testing.T) {
	s := open(t)
	r := s.changes(day(0), http.StatusConflict,
		item(settings.KeyBackfillMaxDays, 5), item(settings.KeyBackfillMaxDays+"x", 1), item(settings.KeyReceiptFooter, "再见"))
	if r.Detail() != "没有这项设置："+settings.KeyBackfillMaxDays+"x" {
		t.Fatal(r)
	}
	r = s.changes(day(0), http.StatusConflict,
		item(settings.KeyBackfillMaxDays, 5), item(settings.KeyPointsPerRechargeYuan, 100001), item(settings.KeyReceiptFooter, "再见"))
	if r.Detail() != "充值积分须为 0 到 100000 的整数" {
		t.Fatal(r)
	}
	if n := s.changeCount(); n != 0 {
		t.Fatalf("%d changes recorded after a rejected batch, want 0", n)
	}
	if got := s.valueOn(settings.KeyBackfillMaxDays, day(0)); got["is_default"] != true || got["value"] != float64(3) {
		t.Fatalf("backfill_max_days = %v, want unchanged default 3", got)
	}
	if got := s.valueOn(settings.KeyReceiptFooter, day(0)); got["is_default"] != true {
		t.Fatalf("receipt_footer = %v, want unchanged default", got)
	}
}

func TestChangeSettingsDateRulesApplyToEveryItem(t *testing.T) {
	s := open(t)
	r := s.changes(day(-1), http.StatusConflict, item(settings.KeyBackfillMaxDays, 5), item(settings.KeyReceiptFooter, "再见"))
	if r.Detail() != "生效日期不能早于今天（"+day(0)+"）" {
		t.Fatal(r)
	}
	r = s.changes(day(0), http.StatusConflict, item(settings.KeyBackfillMaxDays, 5), item(settings.KeyBusinessDayEnd, "02:00"))
	if r.Detail() != "营业日结束时间最早从明天（"+day(1)+"）开始执行" {
		t.Fatal(r)
	}
	if n := s.changeCount(); n != 0 {
		t.Fatalf("%d changes recorded after rejected batches, want 0", n)
	}
}

func TestChangeSettingsSharesOneEffectiveDateAndRecordsEachItem(t *testing.T) {
	s := open(t)
	s.change(s.owner, settings.KeyBackfillMaxDays, 5, day(0), http.StatusOK)
	r := s.changes(day(2), http.StatusOK,
		item(settings.KeyReceiptFooter, "再见"), item(settings.KeyBackfillMaxDays, 7), item(settings.KeyMemberPriceRule, "lowest"))
	got := r.Body["changes"].([]any)
	if len(got) != 3 {
		t.Fatalf("returned %d changes, want 3", len(got))
	}
	wantKeys := []string{settings.KeyReceiptFooter, settings.KeyBackfillMaxDays, settings.KeyMemberPriceRule}
	for i, c := range got {
		m := c.(map[string]any)
		if m["key"] != wantKeys[i] || m["effective_from"] != day(2) {
			t.Fatalf("change %d = %v, want %s from %s (input order)", i, m, wantKeys[i], day(2))
		}
	}
	if m := got[1].(map[string]any); m["old_value"] != float64(5) || m["old_is_default"] != false || m["value"] != float64(7) {
		t.Fatalf("backfill_max_days change = %v, want 5 -> 7", m)
	}
	if m := got[0].(map[string]any); m["old_value"] != "谢谢惠顾" || m["old_is_default"] != true {
		t.Fatalf("receipt_footer change = %v, want old default", m)
	}
	// 一次批量一项一条记录，加上先前单改的一条。
	log := s.HTTP(t, &s.owner, "list_setting_changes", map[string]any{})
	if n := len(log.Body["changes"].([]any)); n != 4 {
		t.Fatalf("%d changes in the log, want 4", n)
	}
	for key, want := range map[string]any{settings.KeyBackfillMaxDays: float64(7), settings.KeyReceiptFooter: "再见", settings.KeyMemberPriceRule: "lowest"} {
		if v := s.valueOn(key, day(2)); v["value"] != want || v["effective_from"] != day(2) {
			t.Fatalf("%s on %s = %v, want %v", key, day(2), v, want)
		}
	}
	if v := s.valueOn(settings.KeyBackfillMaxDays, day(1)); v["value"] != float64(5) {
		t.Fatalf("backfill_max_days the day before = %v, want 5", v)
	}
}

func TestChangeSettingsCanRestoreDefaults(t *testing.T) {
	s := open(t)
	s.changes(day(0), http.StatusOK, item(settings.KeyBackfillMaxDays, 5), item(settings.KeyReceiptFooter, "再见"))
	r := s.changes(day(1), http.StatusOK, item(settings.KeyBackfillMaxDays, nil), item(settings.KeyReceiptFooter, nil))
	for _, c := range r.Body["changes"].([]any) {
		if m := c.(map[string]any); m["is_default"] != true || m["old_is_default"] != false {
			t.Fatalf("change = %v, want restore of a configured value", m)
		}
	}
	if v := s.valueOn(settings.KeyBackfillMaxDays, day(1)); v["is_default"] != true || v["value"] != float64(3) {
		t.Fatalf("backfill_max_days = %v, want default 3", v)
	}
}

func TestChangeSettingsRejectsDuplicateKey(t *testing.T) {
	s := open(t)
	r := s.changes(day(0), http.StatusConflict, item(settings.KeyBackfillMaxDays, 5), item(settings.KeyReceiptFooter, "再见"), item(settings.KeyBackfillMaxDays, 6))
	if r.Detail() != "同一项设置只能改一次："+settings.KeyBackfillMaxDays {
		t.Fatal(r)
	}
	if n := s.changeCount(); n != 0 {
		t.Fatalf("%d changes recorded after a rejected batch, want 0", n)
	}
}

func TestChangeSettingsNeedsSettingsManage(t *testing.T) {
	s := open(t)
	manager := s.hire("张店长", "002", "manager", "店长") // 没有门店设置
	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			r := ch.Call(t, manager, "change_settings", map[string]any{"effective_from": day(0), "changes": []any{item(settings.KeyBackfillMaxDays, 5)}})
			if r.Status != http.StatusForbidden || r.Detail() != "permission denied" {
				t.Fatalf("got %d %v %v, want 403", r.Status, r.Body, r.Err)
			}
		})
	}
	if n := s.changeCount(); n != 0 {
		t.Fatalf("%d changes recorded after denied calls, want 0", n)
	}
}

func TestAICannotChangeSettingsInBatchDirectly(t *testing.T) {
	s := open(t)
	r := s.AI(t, s.owner, "change_settings", map[string]any{"effective_from": day(0), "changes": []any{item(settings.KeyBackfillMaxDays, 5)}})
	optest.RequireDraftCreated(t, r, s.changeCount() == 0)
}

func TestChangeSettingsLeavesOtherShopsAlone(t *testing.T) {
	s, other := open(t), open(t)
	s.changes(day(0), http.StatusOK, item(settings.KeyBackfillMaxDays, 5), item(settings.KeyReceiptFooter, "再见"))
	if n := other.changeCount(); n != 0 {
		t.Fatalf("other shop has %d changes, want 0", n)
	}
	if v := other.valueOn(settings.KeyBackfillMaxDays, day(0)); v["is_default"] != true || v["value"] != float64(3) {
		t.Fatalf("other shop backfill_max_days = %v, want default 3", v)
	}
}

// 批量修改按设置项排序加锁：另一个事务已占着排在前面的设置项时，批量修改等它，手里不握排在后面的锁，
// 所以那个事务再去锁排在后面的设置项不会死锁。
func TestChangeSettingsLocksInKeyOrder(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	q := dbgen.New(tx)
	if err := q.LockSettingKey(ctx, dbgen.LockSettingKeyParams{StoreID: s.Res.StoreID, Key: settings.KeyBackfillMaxDays}); err != nil {
		t.Fatal(err)
	}
	done := make(chan optest.Result, 1)
	go func() {
		// 入参顺序与加锁顺序相反：receipt_footer 排在 backfill_max_days 之后。
		done <- s.changes(day(0), 0, item(settings.KeyReceiptFooter, "再见"), item(settings.KeyBackfillMaxDays, 5))
	}()
	optest.AssertWaiting(t, s.Pool, done, 1)
	lockCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := q.LockSettingKey(lockCtx, dbgen.LockSettingKeyParams{StoreID: s.Res.StoreID, Key: settings.KeyReceiptFooter}); err != nil {
		t.Fatalf("locking receipt_footer while the batch waits: %v, want no deadlock", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.Status != http.StatusOK {
		t.Fatalf("batch = %d %v, want 200", r.Status, r.Body)
	}
}
