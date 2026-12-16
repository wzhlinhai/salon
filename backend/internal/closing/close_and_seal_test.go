package closing_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

func TestCloseAndSealDay(t *testing.T) {
	f := open(t)
	f.now("2026-10-02", 12)
	body := map[string]any{"date": "2026-10-01", "cash_counted": "0", "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0", "note": "日结并封账"}
	out := f.Call(t, f.Owner, "close_and_seal_day", body, 200).Body
	if out["sealed_through"] != "2026-10-01" || out["business_date"] != "2026-10-01" || out["kind"] != "seal" {
		t.Fatal(out)
	}
	detail := f.call("get_day_close", map[string]any{"date": "2026-10-01"})
	if len(detail["versions"].([]any)) != 1 || detail["current"].(map[string]any)["note"] != "日结并封账" {
		t.Fatal(detail)
	}
	list := f.call("list_day_closes", map[string]any{"date_from": "2026-10-01", "date_to": "2026-10-01"})
	if list["sealed_through"] != "2026-10-01" || list["items"].([]any)[0].(map[string]any)["sealed"] != true {
		t.Fatal(list)
	}
}

func TestCloseAndSealDayRollsBackWhenSealRefused(t *testing.T) {
	f := open(t)
	f.now("2026-10-01", 12)
	f.order("2026-10-01", f.customer, "100.00")
	f.now("2026-10-02", 12)
	before := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "day_closes", "closing_events", "store_sealings", "audit_log")
	r := f.HTTP(t, new(f.MustCaller(f.Owner)), "close_and_seal_day", map[string]any{"date": "2026-10-01", "cash_counted": "0", "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0"})
	if r.Status != http.StatusConflict || !strings.HasPrefix(r.Detail(), "有未结账的挂单，请先处理：") {
		t.Fatal(r)
	}
	if before != dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "day_closes", "closing_events", "store_sealings", "audit_log") {
		t.Fatal("a refused seal must roll back the day close and its audit log")
	}
}

func TestCloseAndSealDayRequiresSealPermission(t *testing.T) {
	f := open(t)
	role := f.Call(t, f.Owner, "create_role", map[string]any{"name": "只做日结", "permissions": []any{map[string]any{"permission": "closing.daily"}}}, 200).Body
	_, token := f.Hire("只做日结", "002", "close-only", uuid.MustParse(role["id"].(string)))
	f.now("2026-10-02", 12)
	before := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "day_closes", "closing_events", "store_sealings", "audit_log")
	r := f.HTTPWithToken(t, token, "close_and_seal_day", map[string]any{"date": "2026-10-01", "cash_counted": "0", "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0"})
	if r.Status != http.StatusForbidden || r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	if before != dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "day_closes", "closing_events", "store_sealings", "audit_log") {
		t.Fatal("day close took effect without seal permission")
	}
}
