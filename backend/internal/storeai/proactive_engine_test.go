package storeai_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func testTS(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

func TestProactiveSelfBookingPreDraftAndPermissionGuard(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 12, 10, 0, 0, 0, settings.Location)
	shop.SetNow(now)

	// 创建一名只有 booking.manage 但没有 customer.view 的发型师（作为预约目标员工）：
	// 确认预约本身不要求 customer.view，因此只有 scanners.go 的双权限护栏能拦住对她的预起草与通知。
	noCustomerViewRole := uuid.MustParse(shop.Call(t, shop.Owner, "create_role", map[string]any{
		"name":        "仅预约无客档",
		"permissions": []map[string]any{{"permission": string(perm.BookingManage), "scope": "self"}},
	}, 200).Body["id"].(string))
	stylistID, _ := shop.Hire("发型师甲", "002", "stylist-self", noCustomerViewRole)
	shop.Call(t, shop.Owner, "update_staff", map[string]any{"staff_id": stylistID, "name": "发型师甲", "number": "002", "self_bookable": true}, 200)

	custID := uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "自助客", "phone": "13800001001"}, 200).Body["customer"].(map[string]any)["id"].(string))
	startsAt := time.Date(2026, 6, 12, 14, 0, 0, 0, settings.Location)
	endsAt := startsAt.Add(time.Hour)

	// 插入一条待确认自助预约并写入 appointment_self_booked 事件。
	var apptID uuid.UUID
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		row, err := q.CreateAppointment(ctx, dbgen.CreateAppointmentParams{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, StaffID: stylistID, CustomerID: &custID,
			Kind: "appointment", StartsAt: testTS(startsAt), EndsAt: testTS(endsAt), Status: "pending", CreatedByCustomer: &custID,
		})
		if err != nil {
			return err
		}
		apptID = row.ID
		inbox, err := storeai.EnsureInbox(ctx, q, shop.Res.StoreID, nil)
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{"appointment_id": apptID, "staff_id": stylistID, "starts_at": startsAt, "ends_at": endsAt})
		_, err = storeai.Emit(ctx, q, now, storeai.EmitInput{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID,
			Kind: storeai.EventAppointmentSelfBooked, SourceKey: "self:" + apptID.String(),
			Subject: storeai.Subject{Kind: storeai.SubjectAppointment, ID: apptID}, Payload: payload,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Runner.Model 为 nil -> 证明完全零模型执行！
	runner := &storeai.Runner{Registry: shop.Registry, Model: nil}
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now }, runner.Run, nil)

	// 验证老板（有 booking.manage + customer.view）收到了提醒且挂载了 confirm_appointment 待确认草稿；无权员工没有收到草稿。
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		ownerRem, err := q.GetReminderTopicParent(ctx, dbgen.GetReminderTopicParentParams{
			StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID, SubjectKind: storeai.SubjectAppointment, SubjectID: apptID,
		})
		if err != nil {
			t.Fatalf("expected reminder for owner: %v", err)
		}
		drafts, err := q.ListDraftsByReminders(ctx, dbgen.ListDraftsByRemindersParams{
			StoreID: shop.Res.StoreID, ReminderIds: []uuid.UUID{ownerRem},
		})
		if err != nil {
			return err
		}
		if len(drafts) != 1 || drafts[0].Operation != "confirm_appointment" || drafts[0].Status != "pending" {
			t.Fatalf("owner drafts = %+v, want 1 pending confirm_appointment", drafts)
		}
		allPending, err := q.ListPendingDrafts(ctx, dbgen.ListPendingDraftsParams{
			StoreID: shop.Res.StoreID, Now: testTS(now),
		})
		if err != nil {
			return err
		}
		for _, d := range allPending {
			if d.Initiator == stylistID {
				t.Fatalf("staff lacking customer.view must not receive pre-draft, got %+v", d)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLateArrivalScannerPreDraftsNoShowAndNotifiesHook(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := context.Background()
	start := time.Date(2026, 6, 12, 10, 0, 0, 0, settings.Location)
	now := start.Add(35 * time.Minute)
	shop.SetNow(now)

	custID := uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "迟到客", "phone": "13800001002"}, 200).Body["customer"].(map[string]any)["id"].(string))
	var apptID uuid.UUID
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		row, err := q.CreateAppointment(ctx, dbgen.CreateAppointmentParams{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, StaffID: shop.Res.OwnerID, CustomerID: &custID,
			Kind: "appointment", StartsAt: testTS(start), EndsAt: testTS(start.Add(time.Hour)), Status: "confirmed", CreatedBy: &shop.Res.OwnerID,
		})
		if err != nil {
			return err
		}
		apptID = row.ID
		inbox, err := storeai.EnsureInbox(ctx, q, shop.Res.StoreID, nil)
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{"periodic_key": storeai.LateArrivalScan})
		_, err = storeai.Emit(ctx, q, now, storeai.EmitInput{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID,
			Kind: storeai.EventPeriodicDue, SourceKey: "late_scan:1",
			Subject: storeai.Subject{Kind: storeai.LateArrivalScan, ID: shop.Res.StoreID}, Payload: payload,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var events []string
	storeai.SetOnInboxNotify(func(tenantID, storeID, staffID uuid.UUID, kind string, _ uuid.UUID, _ string) {
		if tenantID != shop.Res.TenantID || storeID != shop.Res.StoreID || staffID != shop.Res.OwnerID {
			return
		}
		mu.Lock()
		events = append(events, kind)
		mu.Unlock()
	})
	defer storeai.SetOnInboxNotify(nil)

	runner := &storeai.Runner{Registry: shop.Registry, Model: nil}
	// 第一轮跑扫描器（建提醒+预起草），第二轮派发 tier=now 提醒触发 urgent_reminder 回调。
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now }, runner.Run, nil)
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now.Add(time.Second) }, runner.Run, nil)

	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		remID, err := q.GetReminderTopicParent(ctx, dbgen.GetReminderTopicParentParams{
			StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID, SubjectKind: storeai.SubjectAppointment, SubjectID: apptID,
		})
		if err != nil {
			t.Fatalf("expected late-arrival reminder: %v", err)
		}
		drafts, err := q.ListDraftsByReminders(ctx, dbgen.ListDraftsByRemindersParams{
			StoreID: shop.Res.StoreID, ReminderIds: []uuid.UUID{remID},
		})
		if err != nil {
			return err
		}
		if len(drafts) != 1 || drafts[0].Operation != "mark_no_show" {
			t.Fatalf("expected 1 mark_no_show draft attached to reminder, got %+v", drafts)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	gotEvents := append([]string(nil), events...)
	mu.Unlock()
	if len(gotEvents) == 0 {
		t.Fatal("expected OnInboxNotify hook to be invoked")
	}
}

func TestShiftBriefingRoleScopedAndEndOfDaySweep(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 12, 20, 45, 0, 0, settings.Location)
	shop.SetNow(now)

	stylistID, stylistToken := shop.Hire("发型师乙", "003", "stylist-brief", shop.Role("发型师"))
	custID := uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "敏感客", "phone": "13800001003"}, 200).Body["customer"].(map[string]any)["id"].(string))
	shop.Call(t, shop.Owner, "add_safety_label", map[string]any{
		"customer_id": custID, "kind": "allergy", "source": "staff_observed", "observed_on": "2026-06-12",
	}, 200)

	startsAt := time.Date(2026, 6, 12, 15, 0, 0, 0, settings.Location)
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		_, err := q.CreateAppointment(ctx, dbgen.CreateAppointmentParams{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, StaffID: stylistID, CustomerID: &custID,
			Kind: "appointment", StartsAt: testTS(startsAt), EndsAt: testTS(startsAt.Add(time.Hour)), Status: "pending", CreatedByCustomer: &custID,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 验证角色隔离班前简报：发型师看到本人预约与安全标签数，但不看全店待确认自助预约；老板看到全店待确认自助预约。
	ownerCaller := shop.MustCaller(shop.Owner)
	stylistCaller := shop.MustCaller(stylistToken)
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		day, err := settings.BusinessDate(ctx, q, shop.Res.StoreID, now)
		if err != nil {
			return err
		}
		stylistBrief, err := storeai.BuildShiftBriefingFacts(ctx, q, shop.Res.StoreID, day, now, stylistCaller)
		if err != nil {
			return err
		}
		if stylistBrief == nil || stylistBrief.TodayAppointments != 1 || stylistBrief.ArrivingSafetyAlerts != 1 || stylistBrief.PendingSelfBookings != 0 {
			t.Fatalf("unexpected stylist briefing: %+v", stylistBrief)
		}
		ownerBrief, err := storeai.BuildShiftBriefingFacts(ctx, q, shop.Res.StoreID, day, now, ownerCaller)
		if err != nil {
			return err
		}
		if ownerBrief == nil || ownerBrief.PendingSelfBookings != 1 {
			t.Fatalf("unexpected owner briefing: %+v", ownerBrief)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 开一张未结挂单并触发打烊清扫事件（零模型）。
	shop.Call(t, shop.Owner, "open_order", map[string]any{"gender": "female", "designated": false, "items": []any{}}, 200)
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(ctx, q, shop.Res.StoreID, nil)
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{"periodic_key": storeai.EndOfDaySweep})
		_, err = storeai.Emit(ctx, q, now, storeai.EmitInput{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID,
			Kind: storeai.EventPeriodicDue, SourceKey: "eod:2026-06-12",
			Subject: storeai.Subject{Kind: storeai.EndOfDaySweep, ID: shop.Res.StoreID}, Payload: payload,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	runner := &storeai.Runner{Registry: shop.Registry, Model: nil}
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now }, runner.Run, nil)

	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		day, err := settings.BusinessDate(ctx, q, shop.Res.StoreID, now)
		if err != nil {
			return err
		}
		_, err = q.GetReminderTopicParent(ctx, dbgen.GetReminderTopicParentParams{
			StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID,
			SubjectKind: storeai.SubjectClosingDay, SubjectID: storeai.ClosingDaySubjectID(shop.Res.StoreID, day),
		})
		if err != nil {
			t.Fatalf("expected end-of-day sweep reminder for owner: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEscalateToStoreRoutingAndCallback(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 12, 11, 0, 0, 0, settings.Location)
	shop.SetNow(now)

	stylistID, _ := shop.Hire("发型师丙", "004", "stylist-esc", shop.Role("发型师"))
	orderID := uuid.MustParse(shop.Call(t, shop.Owner, "open_order", map[string]any{"gender": "male", "designated": false, "items": []any{}}, 200).Body["id"].(string))
	convID := uuid.New()

	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(ctx, q, shop.Res.StoreID, nil)
		if err != nil {
			return err
		}
		env := storeai.EscalationEnvelope{
			Intent: "approval_needed", SubjectKind: storeai.SubjectOrder, SubjectID: orderID,
			Facts: map[string]any{"status": "open"}, OriginStaffID: stylistID, OriginConversationID: convID,
		}
		raw, _ := json.Marshal(env)
		_, err = storeai.Emit(ctx, q, now, storeai.EmitInput{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID,
			Kind: storeai.EventStaffEscalation, SourceKey: "esc:" + orderID.String(),
			Subject: storeai.Subject{Kind: storeai.SubjectOrder, ID: orderID}, Payload: raw,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	runner := &storeai.Runner{Registry: shop.Registry, Model: nil}
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now }, runner.Run, nil)

	// 验证门店零模型路由给了老板（创建了 review 交办）且员工收件箱收到了该交办。
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		req, err := q.GetOpenRequestForSubjectAndStaff(ctx, dbgen.GetOpenRequestForSubjectAndStaffParams{
			StoreID: shop.Res.StoreID, SubjectKind: storeai.SubjectOrder, SubjectID: orderID, ToStaffID: shop.Res.OwnerID,
		})
		if err != nil {
			t.Fatalf("expected routed review request for owner: %v", err)
		}
		if req.Kind != "review" {
			t.Fatalf("request kind = %q, want review", req.Kind)
		}
		// 回调非白名单枚举应被拒绝。
		if err := storeai.NotifyEscalationResolved(ctx, q, now, shop.Res.TenantID, shop.Res.StoreID, stylistID, convID, storeai.Subject{Kind: storeai.SubjectOrder, ID: orderID}, "free text"); err == nil {
			t.Fatal("expected invalid outcome to be rejected")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEmployeeRulesZeroLLMFastPath(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 12, 11, 30, 0, 0, settings.Location)
	shop.SetNow(now)

	custID := uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "快路径客", "phone": "13800001009"}, 200).Body["customer"].(map[string]any)["id"].(string))
	startsAt := time.Date(2026, 6, 12, 15, 0, 0, 0, settings.Location)
	var apptID uuid.UUID
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		row, err := q.CreateAppointment(ctx, dbgen.CreateAppointmentParams{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, StaffID: shop.Res.OwnerID, CustomerID: &custID,
			Kind: "appointment", StartsAt: testTS(startsAt), EndsAt: testTS(startsAt.Add(time.Hour)), Status: "pending", CreatedByCustomer: &custID,
		})
		if err != nil {
			return err
		}
		apptID = row.ID
		_, err = storeai.CreateRequest(ctx, q, now, storeai.CreateRequestInput{
			StoreID: shop.Res.StoreID, ToStaffID: shop.Res.OwnerID, Kind: "review",
			Subject: storeai.Subject{Kind: storeai.SubjectAppointment, ID: apptID},
			Options: []string{"confirmed", "cancelled"},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 传入一个调用即失败的假模型，验证员工收件箱对标准预约 review 走零模型快路径且自动预起草 confirm_appointment。
	runner := &storeai.Runner{
		Registry: shop.Registry,
		Model: func() ai.Model {
			return panicModel{t: t}
		},
	}
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now }, runner.Run, nil)

	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		remID, err := q.GetReminderTopicParent(ctx, dbgen.GetReminderTopicParentParams{
			StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID, SubjectKind: storeai.SubjectAppointment, SubjectID: apptID,
		})
		if err != nil {
			t.Fatalf("expected employee fast-path reminder: %v", err)
		}
		drafts, err := q.ListDraftsByReminders(ctx, dbgen.ListDraftsByRemindersParams{
			StoreID: shop.Res.StoreID, ReminderIds: []uuid.UUID{remID},
		})
		if err != nil {
			return err
		}
		if len(drafts) != 1 || drafts[0].Operation != "confirm_appointment" {
			t.Fatalf("expected 1 confirm_appointment draft from employee fast-path, got %+v", drafts)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type panicModel struct{ t *testing.T }

func (m panicModel) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	m.t.Fatal("LLM must not be called on zero-LLM employee fast-path")
	return ai.Message{}, nil
}

func TestRevisitNotNeededExtendedCooldownRejectsAssign(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := context.Background()
	day0 := time.Date(2026, 6, 1, 10, 0, 0, 0, settings.Location)
	// 默认冷却 30 天；第 40 天仍在 not_needed 的 2 倍（60 天）冷却期内。
	day40 := day0.AddDate(0, 0, 40)
	shop.SetNow(day40)

	custID := uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "婉拒客", "phone": "13800001010"}, 200).Body["customer"].(map[string]any)["id"].(string))
	notNeeded := "not_needed"
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		revID, err := q.InsertRevisit(ctx, dbgen.InsertRevisitParams{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID,
			BusinessDate: pgtype.Date{Time: settings.Date(day0), Valid: true},
			StaffID:      shop.Res.OwnerID, CustomerID: custID, Reason: storeai.RevisitReasonLapsed,
			Script: "{称呼}您好，最近有空来修剪吗？", CreatedAt: testTS(day0),
		})
		if err != nil {
			return err
		}
		return q.HandleRevisit(ctx, dbgen.HandleRevisitParams{
			Status: "done", HandledAt: testTS(day0), Reaction: &notNeeded, StoreID: shop.Res.StoreID, ID: revID,
		})
	}); err != nil {
		t.Fatal(err)
	}

	// 触发一次回访运行，尝试把该顾客重新列入今日回访清单，应被 2 倍冷却期规则拒绝。
	var toolResult string
	turn := 0
	model := funcModel(func(_ context.Context, msgs []ai.Message, _ []ops.Tool) (ai.Message, error) {
		turn++
		if turn == 1 {
			raw, _ := json.Marshal(map[string]any{
				"staff_id": shop.Res.OwnerID, "customer_id": custID,
				"reason": storeai.RevisitReasonLapsed, "script": "{称呼}您好，好久不见！",
			})
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "assign_revisit", Arguments: string(raw)}}}, nil
		}
		for _, m := range msgs {
			if m.Role == ai.RoleTool && m.ToolCallID == "c1" {
				toolResult = m.Content
			}
		}
		return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c2", Name: "finish", Arguments: `{"status":"closed"}`}}}, nil
	})
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(ctx, q, shop.Res.StoreID, nil)
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{"periodic_key": storeai.RevisitList})
		_, err = storeai.Emit(ctx, q, day40, storeai.EmitInput{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID,
			Kind: storeai.EventPeriodicDue, SourceKey: "revisit:day40", Payload: payload,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return model }}
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return day40 }, runner.Run, nil)

	const wantMsg = "这位顾客上次反馈不需要，延长冷却期内不再列"
	if toolResult == "" || !containsStr(toolResult, wantMsg) {
		t.Fatalf("assign_revisit tool result = %q, want substring %q", toolResult, wantMsg)
	}
}

type funcModel func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error)

func (f funcModel) Chat(ctx context.Context, msgs []ai.Message, tools []ops.Tool) (ai.Message, error) {
	return f(ctx, msgs, tools)
}

func containsStr(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// 验证 runDispatcher 与 executePreDrafts 接到 DefaultInboxHub 后按 (tenantID, storeID, staffID) 严格隔离推送。
func TestProactiveInboxNotifyTenantIsolation(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := context.Background()
	start := time.Date(2026, 6, 12, 10, 0, 0, 0, settings.Location)
	now := start.Add(35 * time.Minute)
	shop.SetNow(now)

	custID := uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "隔离客", "phone": "13800001099"}, 200).Body["customer"].(map[string]any)["id"].(string))
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		_, err := q.CreateAppointment(ctx, dbgen.CreateAppointmentParams{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, StaffID: shop.Res.OwnerID, CustomerID: &custID,
			Kind: "appointment", StartsAt: testTS(start), EndsAt: testTS(start.Add(time.Hour)), Status: "confirmed", CreatedBy: &shop.Res.OwnerID,
		})
		if err != nil {
			return err
		}
		inbox, err := storeai.EnsureInbox(ctx, q, shop.Res.StoreID, nil)
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{"periodic_key": storeai.LateArrivalScan})
		_, err = storeai.Emit(ctx, q, now, storeai.EmitInput{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID,
			Kind: storeai.EventPeriodicDue, SourceKey: "late_scan:iso",
			Subject: storeai.Subject{Kind: storeai.LateArrivalScan, ID: shop.Res.StoreID}, Payload: payload,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 订阅 4 个通道：目标本人、同店同人但跨租户、同租户同人但跨门店、同租户同店但其他员工。
	ownerCh, cancelOwner := storeai.DefaultInboxHub.Subscribe(shop.Res.TenantID, shop.Res.StoreID, shop.Res.OwnerID)
	defer cancelOwner()
	otherTenantCh, cancelOtherTenant := storeai.DefaultInboxHub.Subscribe(uuid.New(), shop.Res.StoreID, shop.Res.OwnerID)
	defer cancelOtherTenant()
	otherStoreCh, cancelOtherStore := storeai.DefaultInboxHub.Subscribe(shop.Res.TenantID, uuid.New(), shop.Res.OwnerID)
	defer cancelOtherStore()
	otherStaffCh, cancelOtherStaff := storeai.DefaultInboxHub.Subscribe(shop.Res.TenantID, shop.Res.StoreID, uuid.New())
	defer cancelOtherStaff()

	storeai.SetOnInboxNotify(storeai.NotifyDefaultInbox)
	defer storeai.SetOnInboxNotify(nil)

	runner := &storeai.Runner{Registry: shop.Registry, Model: nil}
	// 第一轮 executePreDrafts 推送 draft_created，第二轮 runDispatcher 推送 urgent_reminder。
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now }, runner.Run, nil)
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now.Add(time.Second) }, runner.Run, nil)

	gotKinds := map[string]bool{}
	for range 2 {
		select {
		case ev := <-ownerCh:
			gotKinds[ev.Kind] = true
			if ev.ReminderID == nil || *ev.ReminderID == uuid.Nil {
				t.Fatalf("expected non-nil reminder_id in event %+v", ev)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for owner inbox events, got %v", gotKinds)
		}
	}
	if !gotKinds[storeai.InboxEventDraftCreated] || !gotKinds[storeai.InboxEventUrgentReminder] {
		t.Fatalf("got kinds = %v, want both %s and %s", gotKinds, storeai.InboxEventDraftCreated, storeai.InboxEventUrgentReminder)
	}
	for name, ch := range map[string]<-chan storeai.InboxEvent{
		"other_tenant": otherTenantCh,
		"other_store":  otherStoreCh,
		"other_staff":  otherStaffCh,
	} {
		select {
		case ev := <-ch:
			t.Fatalf("%s received leaked inbox event: %+v", name, ev)
		default:
		}
	}
}

func TestRunEmitsStandardOTelSessionAndZeroPIIUserID(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	t.Cleanup(aitrace.Install(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)), false))

	shop := optest.OpenShop(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 12, 11, 0, 0, 0, settings.Location)
	shop.SetNow(now)

	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(ctx, q, shop.Res.StoreID, nil)
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{"periodic_key": storeai.LateArrivalScan})
		_, err = storeai.Emit(ctx, q, now, storeai.EmitInput{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID,
			Kind: storeai.EventPeriodicDue, SourceKey: "late_scan:otel",
			Subject: storeai.Subject{Kind: storeai.LateArrivalScan, ID: shop.Res.StoreID}, Payload: payload,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	runner := &storeai.Runner{Registry: shop.Registry, Model: nil}
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now }, runner.Run, nil)

	var found bool
	for _, span := range recorder.Ended() {
		if span.Name() != "invoke_agent proactive_scanners" {
			continue
		}
		found = true
		attrs := map[string]string{}
		for _, kv := range span.Attributes() {
			attrs[string(kv.Key)] = kv.Value.String()
		}
		if attrs[aitrace.KeyOTelSessionID] == "" {
			t.Fatalf("missing standard OTel session.id on span: %v", attrs)
		}
		wantUser := "store:" + shop.Res.StoreID.String()
		if attrs[aitrace.KeyOTelUserID] != wantUser {
			t.Fatalf("user.id = %q, want %q", attrs[aitrace.KeyOTelUserID], wantUser)
		}
	}
	if !found {
		t.Fatal("expected invoke_agent proactive_scanners span")
	}
}
