package aidirect_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// snapshot 把轮牌、有效预约和占位、有效安全提醒读成一段文字，撤回前后比较它就知道业务状态有没有回到原样。
func (f *fixture) snapshot(t *testing.T) string {
	t.Helper()
	tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	var out []string
	for _, q := range []string{
		"SELECT coalesce(string_agg(staff_id || ' ' || status || ' ' || position || ' ' || coalesce(rest_until::text, '-'), ';' ORDER BY staff_id), '') FROM rotation_turns",
		"SELECT coalesce(string_agg(kind || ' ' || status || ' ' || staff_id || ' ' || coalesce(customer_id::text, '-') || ' ' || starts_at || ' ' || ends_at || ' ' || coalesce(note, '-'), ';' ORDER BY starts_at, kind), '') FROM appointments WHERE status IN ('pending','confirmed')",
		"SELECT coalesce(string_agg(customer_id || ' ' || kind, ';' ORDER BY customer_id, kind), '') FROM customer_safety_labels WHERE revoked_at IS NULL",
	} {
		var s string
		if err := tx.QueryRow(t.Context(), q).Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func (f *fixture) customer(t *testing.T) string {
	t.Helper()
	return f.Call(t, f.Owner, "create_customer", map[string]any{"name": "顾客甲", "phone": "13800000001"}, 200).Body["customer"].(map[string]any)["id"].(string)
}

func (f *fixture) item(t *testing.T) string {
	t.Helper()
	pos := f.Call(t, f.Owner, "create_position", map[string]any{"name": "大工"}, 200).Body["id"]
	return f.Call(t, f.Owner, "create_item", map[string]any{
		"name": "剪发", "price": "100", "discountable": true, "duration_minutes": 45, "bookable": true,
		"labor_fee_amount": nil, "labor_fee_percent": nil, "positions": []any{map[string]any{"position_id": pos, "required": true}}, "level_prices": []any{}, "member_prices": []any{},
	}, 200).Body["id"].(string)
}

// appointment 用店主的权限建一个预约，返回预约编号。
func (f *fixture) appointment(t *testing.T, customer, item string, staff uuid.UUID, starts time.Time) string {
	t.Helper()
	return f.Call(t, f.Owner, "create_appointment", map[string]any{"customer_id": customer, "staff_id": staff, "starts_at": starts, "items": []any{map[string]any{"item_id": item}}}, 200).Body["id"].(string)
}

func (f *fixture) undo(t *testing.T, id uuid.UUID, want int) string {
	t.Helper()
	r := f.Call(t, f.manager, "undo_ai_action", map[string]any{"id": id}, want)
	return r.Detail()
}

func TestEveryListedOperationUndoesBackToTheOriginalState(t *testing.T) {
	start := time.Date(2026, 6, 12, 15, 0, 0, 0, settings.Location)
	cases := []struct {
		name string
		// prepare 用店主的权限摆好执行前的现场，返回要直接执行的参数。
		prepare func(t *testing.T, f *fixture) any
	}{
		{"join_rotation", func(t *testing.T, f *fixture) any {
			f.Call(t, f.Owner, "leave_rotation", map[string]any{"queue_id": f.queue, "staff_id": f.wang}, 200)
			return map[string]any{"queue_id": f.queue, "staff_id": f.wang}
		}},
		{"leave_rotation", func(t *testing.T, f *fixture) any {
			return map[string]any{"queue_id": f.queue, "staff_id": f.wang}
		}},
		{"rest_staff", func(t *testing.T, f *fixture) any { return f.rest(20) }},
		{"end_rest", func(t *testing.T, f *fixture) any {
			f.Call(t, f.Owner, "rest_staff", f.rest(20), 200)
			return map[string]any{"queue_id": f.queue, "staff_id": f.wang}
		}},
		{"create_block", func(t *testing.T, f *fixture) any {
			return map[string]any{"staff_id": f.wang, "starts_at": start, "ends_at": start.Add(time.Hour), "note": "私约"}
		}},
		{"cancel_block", func(t *testing.T, f *fixture) any {
			b := f.Call(t, f.Owner, "create_block", map[string]any{"staff_id": f.wang, "starts_at": start, "ends_at": start.Add(time.Hour), "note": "私约"}, 200).Body
			return map[string]any{"id": b["id"]}
		}},
		{"create_appointment", func(t *testing.T, f *fixture) any {
			return map[string]any{"customer_id": f.customer(t), "staff_id": f.wang, "starts_at": start, "items": []any{map[string]any{"item_id": f.item(t)}}}
		}},
		{"reschedule_appointment", func(t *testing.T, f *fixture) any {
			other, _ := f.Hire("小李", "305", "li-staff", f.Role("发型师"))
			id := f.appointment(t, f.customer(t), f.item(t), f.wang, start)
			return map[string]any{"id": id, "staff_id": other, "starts_at": start.Add(3 * time.Hour)}
		}},
		{"add_safety_label", func(t *testing.T, f *fixture) any {
			return map[string]any{"customer_id": f.customer(t), "kind": "allergy", "source": "customer_said", "observed_on": "2026-06-12"}
		}},
	}
	covered := map[string]bool{}
	for _, tc := range cases {
		covered[tc.name] = true
		t.Run(tc.name, func(t *testing.T) {
			f := open(t)
			args := tc.prepare(t, f)
			before := f.snapshot(t)
			res := f.execute(t, f.manager, allow(), tc.name, args, "照员工说的办")
			if !res.Executed || res.Action == nil {
				t.Fatalf("not executed: %+v", res)
			}
			if f.snapshot(t) == before {
				t.Fatal("the execution changed nothing")
			}
			// 执行和撤回的记录都带改动的数据域（#616）：前端按它让页面重新取数。
			want := ops.ChangesOf(tc.name)
			if len(want) == 0 || !slices.Equal(res.Action.Changes, want) {
				t.Fatalf("action changes = %v, want %v", res.Action.Changes, want)
			}
			undone := f.Call(t, f.manager, "undo_ai_action", map[string]any{"id": res.Action.ID}, 200).Body
			if got := fmt.Sprint(undone["changes"]); got != fmt.Sprint(toAny(want)) {
				t.Fatalf("undo changes = %s, want %v", got, want)
			}
			if got := f.snapshot(t); got != before {
				t.Fatalf("state after undo differs\nbefore:\n%s\nafter:\n%s", before, got)
			}
		})
	}
	f := open(t)
	for _, info := range f.Registry.LowRiskOperations() {
		if !covered[info.Name] {
			t.Errorf("low risk operation %s has no undo case", info.Name)
		}
	}
}

func TestLeaveWhileRestingAndNewCustomerAppointmentFallBackToDrafts(t *testing.T) {
	f := open(t)
	f.Call(t, f.Owner, "rest_staff", f.rest(20), 200)
	before := f.snapshot(t)
	res := f.execute(t, f.manager, allow(), "leave_rotation", map[string]any{"queue_id": f.queue, "staff_id": f.wang}, "小王下班了")
	if res.Executed || f.actions(t) != 0 || f.snapshot(t) != before || f.status(t) != "resting" {
		t.Fatalf("leave while resting must draft and change nothing: %+v", res)
	}
	item := f.item(t)
	customers := f.count(t, "SELECT count(*) FROM customers")
	before = f.snapshot(t)
	res = f.execute(t, f.manager, allow(), "create_appointment", map[string]any{
		"customer_name": "新客", "customer_phone": "13900000002", "staff_id": f.wang,
		"starts_at": time.Date(2026, 6, 12, 15, 0, 0, 0, settings.Location), "items": []any{map[string]any{"item_id": item}},
	}, "给新客约小王三点")
	if res.Executed || f.actions(t) != 0 || f.snapshot(t) != before || f.count(t, "SELECT count(*) FROM customers") != customers {
		t.Fatalf("a new-customer appointment must draft and leave no trace: %+v", res)
	}
}

// 加班预约要店员确认：老顾客的也不直接办。
func TestOvertimeAppointmentDrafts(t *testing.T) {
	f := open(t)
	customer := f.Call(t, f.Owner, "create_customer", map[string]any{"name": "老客", "phone": "13900000003"}, 200).Body["customer"].(map[string]any)["id"]
	at := func(hour int) time.Time { return time.Date(2026, 6, 12, hour, 0, 0, 0, settings.Location) }
	before := f.snapshot(t)
	res := f.execute(t, f.manager, allow(), "create_appointment", map[string]any{
		"customer_id": customer, "staff_id": f.wang, "starts_at": at(22), "ends_at": at(23), "overtime": true,
	}, "给老客约小王十点")
	if res.Executed || f.actions(t) != 0 || f.snapshot(t) != before || !strings.Contains(res.Note, "加班") {
		t.Fatalf("an overtime appointment must draft and leave no trace: %+v", res)
	}
	booked := f.Call(t, f.Owner, "create_appointment", map[string]any{"customer_id": customer, "staff_id": f.wang, "starts_at": at(15), "ends_at": at(16)}, 200).Body
	before = f.snapshot(t)
	res = f.execute(t, f.manager, allow(), "reschedule_appointment", map[string]any{"id": booked["id"], "starts_at": at(22), "overtime": true}, "改到十点")
	if res.Executed || f.actions(t) != 0 || f.snapshot(t) != before {
		t.Fatalf("moving into overtime must draft: %+v", res)
	}
}

func TestUndoIsRefusedWhenTheObjectWasChangedAfterwards(t *testing.T) {
	const refused = "执行之后又被改过，不能撤回，请手动改"
	start := time.Date(2026, 6, 12, 15, 0, 0, 0, settings.Location)
	t.Run("reschedule then a manual change", func(t *testing.T) {
		f := open(t)
		id := f.appointment(t, f.customer(t), f.item(t), f.wang, start)
		res := f.execute(t, f.manager, allow(), "reschedule_appointment", map[string]any{"id": id, "starts_at": start.Add(2 * time.Hour)}, "改到五点")
		if !res.Executed {
			t.Fatalf("not executed: %+v", res)
		}
		f.Call(t, f.Owner, "reschedule_appointment", map[string]any{"id": id, "starts_at": start.Add(4 * time.Hour)}, 200)
		manual := f.snapshot(t)
		if got := f.undo(t, res.Action.ID, 409); got != refused {
			t.Fatalf("detail = %q", got)
		}
		if f.snapshot(t) != manual || f.count(t, "SELECT count(*) FROM ai_direct_actions WHERE undone_at IS NOT NULL") != 0 {
			t.Fatal("a refused undo must keep the manual change and not mark the record undone")
		}
	})
	t.Run("safety label then another label", func(t *testing.T) {
		f := open(t)
		customer := f.customer(t)
		res := f.execute(t, f.manager, allow(), "add_safety_label", map[string]any{"customer_id": customer, "kind": "allergy", "source": "customer_said", "observed_on": "2026-06-12"}, "她对染发剂过敏")
		if !res.Executed {
			t.Fatalf("not executed: %+v", res)
		}
		f.Call(t, f.Owner, "add_safety_label", map[string]any{"customer_id": customer, "kind": "scalp_sensitive", "source": "staff_observed", "observed_on": "2026-06-12"}, 200)
		manual := f.snapshot(t)
		if got := f.undo(t, res.Action.ID, 409); got != refused {
			t.Fatalf("detail = %q", got)
		}
		if f.snapshot(t) != manual {
			t.Fatal("a refused undo must keep both labels")
		}
	})
	t.Run("end_rest then serving then waiting again", func(t *testing.T) {
		f := open(t)
		f.Call(t, f.Owner, "rest_staff", f.rest(20), 200)
		res := f.execute(t, f.manager, allow(), "end_rest", map[string]any{"queue_id": f.queue, "staff_id": f.wang}, "小王不休息了")
		if !res.Executed {
			t.Fatalf("not executed: %+v", res)
		}
		f.Call(t, f.Owner, "assign_turn", map[string]any{"queue_id": f.queue, "staff_id": f.wang}, 200)
		f.Call(t, f.Owner, "release_turn", map[string]any{"queue_id": f.queue, "staff_id": f.wang}, 200)
		if f.status(t) != "waiting" {
			t.Fatalf("status = %s", f.status(t))
		}
		if got := f.undo(t, res.Action.ID, 409); got != refused {
			t.Fatalf("detail = %q", got)
		}
		if f.status(t) != "waiting" {
			t.Fatal("a refused undo must not put the staff member back to rest")
		}
	})
}

func TestUndoAfterTheRestTimeIsUpSucceedsWithoutTheInverse(t *testing.T) {
	for _, materialised := range []bool{false, true} {
		t.Run(fmt.Sprintf("expiry already written=%v", materialised), func(t *testing.T) {
			f := open(t)
			zhao, _ := f.Hire("小赵", "307", "zhao-staff", f.Role("发型师"))
			f.Call(t, f.Owner, "set_queue_members", map[string]any{"queue_id": f.queue, "staff_ids": []uuid.UUID{f.wang, zhao}}, 200)
			res := f.execute(t, f.manager, allow(), "rest_staff", f.rest(20), "小王先休息二十分钟")
			f.SetNow(f.Now().Add(21 * time.Minute))
			if materialised {
				// 读轮牌不落库；别人的一次写操作（小赵入轮牌）才把小王到点结束的事件写进去。
				f.Call(t, f.Owner, "join_rotation", map[string]any{"queue_id": f.queue, "staff_id": zhao}, 200)
				if f.count(t, "SELECT count(*) FROM rotation_events WHERE kind = 'rest_end'") != 1 {
					t.Fatal("the natural end of the rest should have been written")
				}
			}
			f.undo(t, res.Action.ID, 200)
			if f.status(t) != "waiting" {
				t.Fatalf("status = %s", f.status(t))
			}
			if f.count(t, "SELECT count(*) FROM ai_direct_actions WHERE undone_at IS NOT NULL") != 1 {
				t.Fatal("the record must be marked undone")
			}
			if f.count(t, "SELECT count(*) FROM audit_log WHERE action = $1 AND target_id = $2 AND after->>'note' LIKE '%已自然结束%'", aidirect.AuditUndo, res.Action.ID) != 1 {
				t.Fatal("the audit row must say the rest ended naturally")
			}
			if f.count(t, "SELECT count(*) FROM rotation_events WHERE kind = 'rest'") != 1 {
				t.Fatal("no inverse operation may have run")
			}
		})
	}
}

func TestPrepareDirectNeedsTheDraftViewPermission(t *testing.T) {
	f := open(t)
	role := f.Call(t, f.Owner, "create_role", map[string]any{"name": "只管预约", "permissions": []any{map[string]any{"permission": "booking.manage"}}}, 200).Body["id"].(string)
	_, token := f.Hire("预约员", "306", "booker-b", uuid.MustParse(role))
	c := allow()
	before := f.snapshot(t)
	res := f.execute(t, token, c, "create_appointment", map[string]any{
		"customer_id": f.customer(t), "staff_id": f.wang,
		"starts_at": time.Date(2026, 6, 12, 15, 0, 0, 0, settings.Location), "items": []any{map[string]any{"item_id": f.item(t)}},
	}, "约小王三点")
	if res.Executed || len(c.calls) != 0 || f.actions(t) != 0 || f.snapshot(t) != before {
		t.Fatalf("without customer.view the call must fall back to a draft: %+v", res)
	}
}

func TestUndoDeadlineIsTheBusinessDayDeadline(t *testing.T) {
	f := open(t)
	f.execute(t, f.manager, allow(), "rest_staff", f.rest(20), "小王先休息二十分钟")
	views := f.views(t, f.manager)
	var want time.Time
	err := db.InTenantReadOnly(t.Context(), f.Pool, f.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		want, err = settings.BusinessDayDeadline(t.Context(), q, f.Res.StoreID, settings.Date(f.Now()))
		return err
	})
	if err != nil || len(views) != 1 || !views[0].UndoDeadline.Equal(want) {
		t.Fatalf("deadline %v, want %v (err %v)", views, want, err)
	}
}

func toAny(in []string) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}
