package orders_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func assertDatedListReadCommon(t *testing.T, ch optest.Channel, owner, self, denied ops.Caller, op, day string, otherStaff uuid.UUID, allTotals any) {
	t.Helper()
	args := map[string]any{"date_from": day, "date_to": day}
	if r := ch.Call(t, self, op, map[string]any{"date_from": day, "date_to": day, "staff_id": otherStaff}); r.Status != 409 || r.Detail() != "只能查看自己的记录" {
		t.Fatal(r)
	}
	if r := ch.Call(t, denied, op, args); r.Status != 403 || r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	for _, tc := range []struct{ from, to, detail string }{
		{"2026-01-01", "2026-04-04", "查询范围最多 92 天"},
		{"2026-02-01", "2026-01-01", "开始营业日不能晚于结束营业日"},
	} {
		if r := ch.Call(t, owner, op, map[string]any{"date_from": tc.from, "date_to": tc.to}); r.Status != 409 || r.Detail() != tc.detail {
			t.Fatal(r)
		}
	}
	if r := ch.Call(t, owner, op, map[string]any{"date_from": "2026-01-01", "date_to": "2026-04-03"}); r.Status != 200 {
		t.Fatal(r)
	}
	page := ch.Call(t, owner, op, map[string]any{"date_from": day, "date_to": day, "limit": 1})
	if page.Status != 200 || len(page.Body["entries"].([]any)) != 1 || !reflect.DeepEqual(page.Body["totals"], allTotals) {
		t.Fatal(page)
	}
	last := page.Body["entries"].([]any)[0].(map[string]any)["id"]
	next := ch.Call(t, owner, op, map[string]any{"date_from": day, "date_to": day, "before_id": last})
	if next.Status != 200 || len(next.Body["entries"].([]any)) != 2 || !reflect.DeepEqual(next.Body["totals"], allTotals) {
		t.Fatal(next)
	}
	for _, v := range next.Body["entries"].([]any) {
		if v.(map[string]any)["id"].(string) >= last.(string) {
			t.Fatal(next)
		}
	}
}

func assertDatedListStoreTenantScope(t *testing.T, op, cloneSQL string, checkTotals func(own bool, totals any) bool) {
	t.Helper()
	s := open(t)
	s.paid(s.customerOrder(s.checkoutLine()), payment("cash", "100"))
	dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, cloneSQL, s.otherStore())
	foreign := optest.OpenShop(t)
	foreignCaller := foreign.MustCaller(foreign.Owner)
	foreignCaller.StoreID = s.Res.StoreID
	day := settings.Date(time.Now()).Format(time.DateOnly)
	args := map[string]any{"date_from": day, "date_to": day}
	for _, ch := range s.Channels() {
		r := ch.Call(t, s.MustCaller(s.Owner), op, args)
		if r.Status != 200 || len(r.Body["entries"].([]any)) != 1 || !checkTotals(true, r.Body["totals"]) {
			t.Fatal(r)
		}
		r = ch.Call(t, foreignCaller, op, args)
		if r.Status != 200 || len(r.Body["entries"].([]any)) != 0 || !checkTotals(false, r.Body["totals"]) {
			t.Fatal(r)
		}
	}
}

func TestPerformanceRead(t *testing.T) {
	s := open(t)
	mine, token := s.Hire("本人", "098", "performance", s.Role("发型师"))
	line := s.performanceLine(nil, nil)
	line.Staff[0].StaffID = mine
	s.paid(s.customerOrder(line), payment("cash", "100"))
	s.paid(s.customerOrder(s.checkoutLine()), payment("cash", "100"))
	day := settings.Date(time.Now()).Format(time.DateOnly)
	args := map[string]any{"date_from": day, "date_to": day}
	owner, self := s.MustCaller(s.Owner), s.MustCaller(token)
	denied := owner
	denied.Permissions = map[ops.Permission]ops.Grant{}
	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			all := ch.Call(t, owner, "list_performance", args)
			if all.Status != 200 || len(all.Body["entries"].([]any)) != 3 || all.Body["totals"].([]any)[0].(map[string]any)["paid_amount"] != "200.00" {
				t.Fatal(all)
			}
			own := ch.Call(t, self, "list_performance", args)
			if own.Status != 200 || len(own.Body["entries"].([]any)) != 1 || own.Body["totals"].([]any)[0].(map[string]any)["paid_amount"] != "50.00" {
				t.Fatal(own)
			}
			if ownEntry := own.Body["entries"].([]any)[0].(map[string]any); ownEntry["staff"].(map[string]any)["id"] != mine.String() {
				t.Fatal(ownEntry)
			}
			r := ch.Call(t, owner, "list_performance", map[string]any{"date_from": day, "date_to": day, "staff_id": s.employee})
			if r.Status != 200 || len(r.Body["entries"].([]any)) != 1 || r.Body["totals"].([]any)[0].(map[string]any)["paid_amount"] != "50.00" {
				t.Fatal(r)
			}
			assertDatedListReadCommon(t, ch, owner, self, denied, "list_performance", day, s.employee, all.Body["totals"])
		})
	}
}

func TestPerformanceStoreTenantScope(t *testing.T) {
	assertDatedListStoreTenantScope(t, "list_performance",
		`INSERT INTO performance_entries(tenant_id,store_id,kind,business_date,order_id,order_item_id,checkout_id,settings_snapshot_id,method,paid_amount,commission_paid_amount,ratio,amount,commission_amount,member)
 SELECT tenant_id,$1,kind,business_date,order_id,order_item_id,checkout_id,settings_snapshot_id,method,paid_amount,commission_paid_amount,ratio,amount,commission_amount,member FROM performance_entries LIMIT 1`,
		func(own bool, totals any) bool {
			want := "0"
			if own {
				want = "100.00"
			}
			return totals.([]any)[0].(map[string]any)["paid_amount"] == want
		})
}

func TestPerformanceQueryCount(t *testing.T) {
	s := open(t)
	s.paid(s.customerOrder(s.checkoutLine()), payment("cash", "100"))
	day := settings.Date(time.Now()).Format(time.DateOnly)
	s.AssertQueryCountStable(t, "list_performance", map[string]any{"date_from": day, "date_to": day}, func() {
		s.paid(s.customerOrder(s.performanceLine(nil, nil)), payment("cash", "100"))
	}, nil)
}

func TestPerformanceReverseUnreversed(t *testing.T) {
	s := open(t)
	o := s.paid(s.customerOrder(s.checkoutLine()), payment("cash", "100"))
	s.void(o)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	q := dbgen.New(tx)
	var v uuid.UUID
	if err := tx.QueryRow(context.Background(), "SELECT id FROM order_voids WHERE order_id=$1", o["id"]).Scan(&v); err != nil {
		t.Fatal(err)
	}
	err := q.ReversePerformanceEntries(context.Background(), dbgen.ReversePerformanceEntriesParams{StoreID: s.Res.StoreID, OrderID: new(id(o["id"])), VoidID: &v, Day: pgDateForPerformance(settings.Date(time.Now()))})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(context.Background(), "SELECT count(*) FROM performance_entries").Scan(&n); err != nil {
		t.Fatal(err)
	}
	dbtest.Rollback(t, tx)
	if n != 2 {
		t.Fatal(n)
	}
}
