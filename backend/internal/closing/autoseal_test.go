package closing_test

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/closing"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// openedOn 把门店的开店时刻改到指定营业日；自动封账从开店日算起。
func openedOn(t *testing.T, f *fixture, day string) {
	t.Helper()
	if _, err := f.Pool.Exec(t.Context(), "UPDATE stores SET created_at=$2 WHERE id=$1", f.Res.StoreID, at(day, 12)); err != nil {
		t.Fatal(err)
	}
}

func autoSeal(t *testing.T, f *fixture, now time.Time) {
	t.Helper()
	f.SetNow(now)
	if err := closing.AutoSealStore(t.Context(), f.Pool, f.Res.TenantID, f.Res.StoreID, now); err != nil {
		t.Fatal(err)
	}
}

func dayList(t *testing.T, f *fixture) (sealedThrough any, auto map[string]any) {
	t.Helper()
	out := f.call("list_day_closes", map[string]any{"date_from": "2026-10-01", "date_to": "2026-10-31"})
	return out["sealed_through"], out["auto_seal"].(map[string]any)
}

func requireSealed(t *testing.T, f *fixture, want any) {
	t.Helper()
	if got, _ := dayList(t, f); got != want {
		t.Fatalf("sealed through %v, want %v", got, want)
	}
}

func TestAutoSealDueDay(t *testing.T) {
	f := open(t)
	openedOn(t, f, "2026-09-01")
	seal(t, f, "2026-10-01")
	// 10-02 有业务但没有日结，也照样封。
	f.checkout(f.order("2026-10-02", f.customer, "10.00"), payment("cash", "10"))
	autoSeal(t, f, at("2026-10-05", 23))
	requireSealed(t, f, "2026-10-01")
	autoSeal(t, f, at("2026-10-06", 1))
	requireSealed(t, f, "2026-10-02")
	autoSeal(t, f, at("2026-10-06", 2))
	if n := dbtest.QueryScalar[int](t, f.Pool, f.Res.TenantID, "SELECT count(*) FROM closing_events"); n != 2 {
		t.Fatalf("events = %d, want 2", n)
	}
}

func TestAutoSealIsRecordedAsSystem(t *testing.T) {
	f := open(t)
	openedOn(t, f, "2026-10-01")
	f.now("2026-10-05", 12)
	autoSeal(t, f, at("2026-10-05", 12))
	event := dbtest.QueryScalar[uuid.UUID](t, f.Pool, f.Res.TenantID, "SELECT id FROM closing_events WHERE actor_id IS NULL AND kind='seal' AND business_date='2026-10-01'")
	logs := f.call("list_audit_log", map[string]any{"target_id": event})["entries"].([]any)
	if len(logs) != 1 || logs[0].(map[string]any)["action"] != "seal_day" || logs[0].(map[string]any)["actor"] != nil {
		t.Fatal(logs)
	}
}

func TestAutoSealCatchesUpOneDayAtATime(t *testing.T) {
	f := open(t)
	openedOn(t, f, "2026-09-01")
	seal(t, f, "2026-10-01")
	autoSeal(t, f, at("2026-10-10", 12))
	requireSealed(t, f, "2026-10-06")
	out := f.call("unseal_day", map[string]any{"reason": "改账"})
	if out["sealed_through"] != "2026-10-05" {
		t.Fatalf("unseal must step back exactly one day: %v", out)
	}
}

func TestAutoSealFirstTime(t *testing.T) {
	f := open(t)
	openedOn(t, f, "2026-10-03")
	autoSeal(t, f, at("2026-10-06", 12))
	requireSealed(t, f, nil)
	autoSeal(t, f, at("2026-10-07", 12))
	requireSealed(t, f, "2026-10-03")
}

func TestAutoSealStopsBeforeOpenOrder(t *testing.T) {
	f := open(t)
	openedOn(t, f, "2026-09-01")
	seal(t, f, "2026-10-01")
	order := f.order("2026-10-03", f.customer, "10.00")
	autoSeal(t, f, at("2026-10-10", 12))
	sealed, auto := dayList(t, f)
	if sealed != "2026-10-02" || auto["open_order_date"] != "2026-10-03" {
		t.Fatal(sealed, auto)
	}
	f.checkout(order, payment("cash", "10"))
	autoSeal(t, f, at("2026-10-10", 13))
	sealed, auto = dayList(t, f)
	if sealed != "2026-10-06" || auto["open_order_date"] != nil {
		t.Fatal(sealed, auto)
	}
}

func TestAutoSealPausesAfterUnseal(t *testing.T) {
	f := open(t)
	openedOn(t, f, "2026-09-01")
	f.now("2026-10-02", 12)
	seal(t, f, "2026-10-01")
	autoSeal(t, f, at("2026-10-10", 12))
	requireSealed(t, f, "2026-10-06")
	f.call("unseal_day", map[string]any{"reason": "改账"})
	autoSeal(t, f, at("2026-10-13", 12))
	sealed, auto := dayList(t, f)
	if sealed != "2026-10-05" || auto["resumes_on"] != "2026-10-14" {
		t.Fatal(sealed, auto)
	}
	autoSeal(t, f, at("2026-10-14", 12))
	sealed, auto = dayList(t, f)
	if sealed != "2026-10-10" || auto["resumes_on"] != nil {
		t.Fatal(sealed, auto)
	}
}

func TestAutoSealUsesTodaysSetting(t *testing.T) {
	f := open(t)
	openedOn(t, f, "2026-09-01")
	f.now("2026-10-10", 12)
	f.call("change_setting", map[string]any{"key": settings.KeyAutoSealDays, "value": 7, "effective_from": "2026-10-10"})
	autoSeal(t, f, at("2026-10-10", 12))
	sealed, auto := dayList(t, f)
	if sealed != "2026-10-02" || auto["days"] != float64(7) {
		t.Fatal(sealed, auto)
	}
}

func TestAutoSealDaysValidation(t *testing.T) {
	f := open(t)
	f.now("2026-10-10", 12)
	for _, value := range []int{0, 32} {
		optest.RequireRejected(t, f.HTTPWithToken(t, f.Owner, "change_setting", map[string]any{"key": settings.KeyAutoSealDays, "value": value, "effective_from": "2026-10-10"}), 409, "自动封账天数须为 1 到 31 的整数")
	}
}

func TestAutoSealBusinessDayEnd(t *testing.T) {
	f := open(t)
	openedOn(t, f, "2026-09-01")
	f.now("2026-10-01", 12)
	f.call("change_setting", map[string]any{"key": "business_day_end", "value": "03:00", "effective_from": "2026-10-02"})
	autoSeal(t, f, at("2026-10-10", 1))
	requireSealed(t, f, "2026-10-05")
	autoSeal(t, f, at("2026-10-10", 4))
	requireSealed(t, f, "2026-10-06")
}

func TestAutoSealContinuesAfterStoreFailure(t *testing.T) {
	f := open(t)
	openedOn(t, f, "2026-09-01")
	other := uuid.New()
	tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	dbtest.Exec(t, tx, "INSERT INTO stores(id,tenant_id,name,created_at) VALUES($1,$2,'第二家',$3)", other, f.Res.TenantID, at("2026-09-02", 12))
	dbtest.Exec(t, tx, `INSERT INTO setting_changes(tenant_id,store_id,key,value,is_default,old_value,old_is_default,effective_from,changed_by) VALUES($1,$2,'auto_seal_days','"bad"'::jsonb,false,'null'::jsonb,true,'2026-09-01',$3)`, f.Res.TenantID, f.Res.StoreID, f.Res.OwnerID)
	dbtest.Commit(t, tx)
	var logs bytes.Buffer
	closing.AutoSealOnce(t.Context(), f.Pool, at("2026-10-10", 12), slog.New(slog.NewTextHandler(&logs, nil)))
	if got := dbtest.QueryScalar[int](t, f.Pool, f.Res.TenantID, "SELECT count(*) FROM store_sealings WHERE store_id=$1", other); got != 1 {
		t.Fatal("second store was not sealed after the first store failed")
	}
	if !bytes.Contains(logs.Bytes(), []byte(f.Res.StoreID.String())) {
		t.Fatalf("failure was not logged: %s", logs.String())
	}
}

func TestAutoSealWaitsForWrites(t *testing.T) {
	f := open(t)
	openedOn(t, f, "2026-09-01")
	tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	dbtest.Exec(t, tx, "SELECT pg_advisory_xact_lock_shared(hashtextextended($1::text || '/closing', 0))", f.Res.StoreID.String())
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if err := closing.AutoSealStore(ctx, f.Pool, f.Res.TenantID, f.Res.StoreID, at("2026-10-10", 12)); err == nil {
		t.Fatal("sealed while an accounting write was in progress")
	}
	dbtest.Rollback(t, tx)
	autoSeal(t, f, at("2026-10-10", 12))
	requireSealed(t, f, "2026-10-06")
}

func TestAutoSealRunStopsOnContext(t *testing.T) {
	f := open(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var logs bytes.Buffer
	done := make(chan struct{})
	go func() {
		closing.RunAutoSeal(ctx, f.Pool, time.Now, slog.New(slog.NewTextHandler(&logs, nil)))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunAutoSeal did not return after context cancellation")
	}
	if logs.Len() != 0 {
		t.Fatalf("canceled context logged: %s", logs.String())
	}
}
