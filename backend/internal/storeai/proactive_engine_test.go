package storeai_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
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

func seedProactiveCustomer(t *testing.T, shop *optest.Shop, name, phone string) uuid.UUID {
	t.Helper()
	return uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": name, "phone": phone}, 200).Body["customer"].(map[string]any)["id"].(string))
}

func seedProactiveAppointment(t *testing.T, shop *optest.Shop, staffID, custID uuid.UUID, startsAt time.Time, status string, selfBooked bool) uuid.UUID {
	t.Helper()
	p := dbgen.CreateAppointmentParams{
		TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, StaffID: staffID, CustomerID: &custID,
		Kind: "appointment", StartsAt: testTS(startsAt), EndsAt: testTS(startsAt.Add(time.Hour)), Status: status,
	}
	if selfBooked {
		p.CreatedByCustomer = &custID
	} else {
		p.CreatedBy = &shop.Res.OwnerID
	}
	var apptID uuid.UUID
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		row, err := q.CreateAppointment(context.Background(), p)
		if err != nil {
			return err
		}
		apptID = row.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return apptID
}

func emitStorePeriodic(t *testing.T, shop *optest.Shop, now time.Time, periodicKey, sourceKey string, subject storeai.Subject) {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{"periodic_key": periodicKey})
	emitEvent(t, shop, storeInbox(t, shop), now, storeai.EventPeriodicDue, sourceKey, subject, string(payload))
}

func requireReminderDraft(t *testing.T, shop *optest.Shop, recipientID uuid.UUID, subjectKind string, subjectID uuid.UUID, wantOp, wantStatus string) {
	t.Helper()
	ctx := context.Background()
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		remID, err := q.GetReminderTopicParent(ctx, dbgen.GetReminderTopicParentParams{
			StoreID: shop.Res.StoreID, RecipientID: recipientID, SubjectKind: subjectKind, SubjectID: subjectID,
		})
		if err != nil {
			t.Fatalf("expected reminder for %s/%s: %v", subjectKind, subjectID, err)
		}
		drafts, err := q.ListDraftsByReminders(ctx, dbgen.ListDraftsByRemindersParams{
			StoreID: shop.Res.StoreID, ReminderIds: []uuid.UUID{remID},
		})
		if err != nil {
			return err
		}
		if len(drafts) != 1 || drafts[0].Operation != wantOp || (wantStatus != "" && drafts[0].Status != wantStatus) {
			t.Fatalf("drafts = %+v, want 1 %s (%s)", drafts, wantOp, wantStatus)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProactiveSelfBookingPreDraftAndPermissionGuard(t *testing.T) {
	shop := open(t)
	ctx := context.Background()
	now := at("2026-06-12", 10, 0)
	shop.SetNow(now)

	// 创建一名只有 booking.manage 但没有 customer.view 的发型师（作为预约目标员工）：
	// 确认预约本身不要求 customer.view，因此只有 scanners.go 的双权限护栏能拦住对她的预起草与通知。
	noCustomerViewRole := uuid.MustParse(shop.Call(t, shop.Owner, "create_role", map[string]any{
		"name":        "仅预约无客档",
		"permissions": []map[string]any{{"permission": string(perm.BookingManage), "scope": "self"}},
	}, 200).Body["id"].(string))
	stylistID, _ := shop.Hire("发型师甲", "002", "stylist-self", noCustomerViewRole)
	shop.Call(t, shop.Owner, "update_staff", map[string]any{"staff_id": stylistID, "name": "发型师甲", "number": "002", "self_bookable": true}, 200)

	custID := seedProactiveCustomer(t, shop, "自助客", "13800001001")
	startsAt := at("2026-06-12", 14, 0)
	apptID := seedProactiveAppointment(t, shop, stylistID, custID, startsAt, "pending", true)
	payload, _ := json.Marshal(map[string]any{"appointment_id": apptID, "staff_id": stylistID, "starts_at": startsAt, "ends_at": startsAt.Add(time.Hour)})
	emitEvent(t, shop, storeInbox(t, shop), now, storeai.EventAppointmentSelfBooked, "self:"+apptID.String(),
		storeai.Subject{Kind: storeai.SubjectAppointment, ID: apptID}, string(payload))

	// Runner.Model 为 nil -> 证明完全零模型执行！
	runner := &storeai.Runner{Registry: shop.Registry, Model: nil}
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now }, runner.Run, nil)

	// 验证老板（有 booking.manage + customer.view）收到了提醒且挂载了 confirm_appointment 待确认草稿；无权员工没有收到草稿。
	requireReminderDraft(t, shop, shop.Res.OwnerID, storeai.SubjectAppointment, apptID, "confirm_appointment", "pending")
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		allPending, err := q.ListPendingDrafts(ctx, dbgen.ListPendingDraftsParams{StoreID: shop.Res.StoreID, Now: testTS(now)})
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
	shop := open(t)
	ctx := context.Background()
	start := at("2026-06-12", 10, 0)
	now := start.Add(35 * time.Minute)
	shop.SetNow(now)

	custID := seedProactiveCustomer(t, shop, "迟到客", "13800001002")
	apptID := seedProactiveAppointment(t, shop, shop.Res.OwnerID, custID, start, "confirmed", false)
	emitStorePeriodic(t, shop, now, storeai.LateArrivalScan, "late_scan:1", storeai.Subject{Kind: storeai.LateArrivalScan, ID: shop.Res.StoreID})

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

	requireReminderDraft(t, shop, shop.Res.OwnerID, storeai.SubjectAppointment, apptID, "mark_no_show", "")
	mu.Lock()
	gotEvents := append([]string(nil), events...)
	mu.Unlock()
	if len(gotEvents) == 0 {
		t.Fatal("expected OnInboxNotify hook to be invoked")
	}
}

// 关门后还有没到的加班预约时接着扫迟到，过点 30 分钟后停；没有就等明天开门。
func TestLateArrivalScanFollowsOvertimeAppointments(t *testing.T) {
	shop := open(t)
	shop.SetNow(at("2026-06-12", 12, 0))
	shop.Call(t, shop.Owner, "change_setting", map[string]any{"key": settings.KeyBusinessDayEnd, "value": "05:00", "effective_from": "2026-06-13"}, 200)
	due := func(now time.Time) string {
		return inTenant(t, shop, func(q *dbgen.Queries) (string, error) {
			_, rules, err := settings.CurrentRules(t.Context(), q, shop.Res.StoreID, now)
			if err != nil {
				return "", err
			}
			next, err := storeai.LateArrivalDueForTest(t.Context(), q, shop.Res.StoreID, now, rules)
			return next.In(settings.Location).Format("01-02 15:04"), err
		})
	}
	expect := func(now time.Time, want string) {
		t.Helper()
		if got := due(now); got != want {
			t.Fatalf("next scan after %s = %s, want %s", now.Format("01-02 15:04"), got, want)
		}
	}
	expect(at("2026-06-13", 22, 5), "06-14 09:10")
	custID := seedProactiveCustomer(t, shop, "加班客", "13800001003")
	seedProactiveAppointment(t, shop, shop.Res.OwnerID, custID, at("2026-06-14", 0, 30), "confirmed", false)
	expect(at("2026-06-13", 22, 5), "06-13 22:10")
	expect(at("2026-06-14", 0, 55), "06-14 01:00")
	expect(at("2026-06-14", 1, 5), "06-14 09:10")
	expect(at("2026-06-14", 8, 0), "06-14 09:10")
}

func TestShiftBriefingRoleScopedAndEndOfDaySweep(t *testing.T) {
	shop := open(t)
	ctx := context.Background()
	now := at("2026-06-12", 20, 45)
	shop.SetNow(now)

	stylistID, stylistToken := shop.Hire("发型师乙", "003", "stylist-brief", shop.Role("发型师"))
	custID := seedProactiveCustomer(t, shop, "敏感客", "13800001003")
	shop.Call(t, shop.Owner, "add_safety_label", map[string]any{
		"customer_id": custID, "kind": "allergy", "source": "staff_observed", "observed_on": "2026-06-12",
	}, 200)
	seedProactiveAppointment(t, shop, stylistID, custID, at("2026-06-12", 15, 0), "pending", true)

	// 验证角色隔离班前简报：发型师看到本人预约与安全标签数，但不看全店待确认自助预约；老板看到全店待确认自助预约。
	ownerCaller := shop.MustCaller(shop.Owner)
	stylistCaller := shop.MustCaller(stylistToken)
	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		day, err := settings.BusinessDate(ctx, q, shop.Res.StoreID, now)
		if err != nil {
			return err
		}
		stylistBrief, err := aibriefs.BuildShiftBriefingFacts(ctx, q, shop.Res.StoreID, day, now, stylistCaller)
		if err != nil {
			return err
		}
		if stylistBrief == nil || stylistBrief.TodayAppointments != 1 || stylistBrief.ArrivingSafetyAlerts != 1 || stylistBrief.PendingSelfBookings != 0 {
			t.Fatalf("unexpected stylist briefing: %+v", stylistBrief)
		}
		ownerBrief, err := aibriefs.BuildShiftBriefingFacts(ctx, q, shop.Res.StoreID, day, now, ownerCaller)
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
	emitStorePeriodic(t, shop, now, storeai.EndOfDaySweep, "eod:2026-06-12", storeai.Subject{Kind: storeai.EndOfDaySweep, ID: shop.Res.StoreID})
	runner := &storeai.Runner{Registry: shop.Registry, Model: nil}
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now }, runner.Run, nil)

	if err := db.InTenant(ctx, shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		day, err := settings.BusinessDate(ctx, q, shop.Res.StoreID, now)
		if err != nil {
			return err
		}
		_, err = q.GetReminderTopicParent(ctx, dbgen.GetReminderTopicParentParams{
			StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID,
			SubjectKind: aibriefs.SubjectClosingDay, SubjectID: aibriefs.ClosingDaySubjectID(shop.Res.StoreID, day),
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
	shop := open(t)
	ctx := context.Background()
	now := at("2026-06-12", 11, 0)
	shop.SetNow(now)

	stylistID, _ := shop.Hire("发型师丙", "004", "stylist-esc", shop.Role("发型师"))
	orderID := uuid.MustParse(shop.Call(t, shop.Owner, "open_order", map[string]any{"gender": "male", "designated": false, "items": []any{}}, 200).Body["id"].(string))
	convID := uuid.New()

	raw, _ := json.Marshal(storeai.EscalationEnvelope{
		Intent: "approval_needed", SubjectKind: storeai.SubjectOrder, SubjectID: orderID,
		Facts: map[string]any{"status": "open"}, OriginStaffID: stylistID, OriginConversationID: convID,
	})
	emitEvent(t, shop, storeInbox(t, shop), now, storeai.EventStaffEscalation, "esc:"+orderID.String(),
		storeai.Subject{Kind: storeai.SubjectOrder, ID: orderID}, string(raw))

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
	shop := open(t)
	ctx := context.Background()
	now := at("2026-06-12", 11, 30)
	shop.SetNow(now)

	custID := seedProactiveCustomer(t, shop, "快路径客", "13800001009")
	apptID := seedProactiveAppointment(t, shop, shop.Res.OwnerID, custID, at("2026-06-12", 15, 0), "pending", true)
	createRequest(t, shop, now, storeai.CreateRequestInput{
		StoreID: shop.Res.StoreID, ToStaffID: shop.Res.OwnerID, Kind: "review",
		Subject: storeai.Subject{Kind: storeai.SubjectAppointment, ID: apptID},
		Options: []string{"confirmed", "cancelled"},
	})

	// 传入一个调用即失败的假模型，验证员工收件箱对标准预约 review 走零模型快路径且自动预起草 confirm_appointment。
	runner := &storeai.Runner{
		Registry: shop.Registry,
		Model: func() ai.Model {
			return aitest.Func(func(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
				t.Fatal("LLM must not be called on zero-LLM employee fast-path")
				return ai.Message{}, nil
			})
		},
	}
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now }, runner.Run, nil)

	requireReminderDraft(t, shop, shop.Res.OwnerID, storeai.SubjectAppointment, apptID, "confirm_appointment", "")
}

func TestRevisitNotNeededExtendedCooldownRejectsAssign(t *testing.T) {
	shop := open(t)
	ctx := context.Background()
	day0 := at("2026-06-01", 10, 0)
	// 默认冷却 30 天；第 40 天仍在 not_needed 的 2 倍（60 天）冷却期内。
	day40 := day0.AddDate(0, 0, 40)
	shop.SetNow(day40)

	custID := seedProactiveCustomer(t, shop, "婉拒客", "13800001010")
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
	model := aitest.NewModel(func(_ context.Context, call int, msgs []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			raw, _ := json.Marshal(map[string]any{
				"staff_id": shop.Res.OwnerID, "customer_id": custID,
				"reason": storeai.RevisitReasonLapsed, "script": "{称呼}您好，好久不见！",
			})
			return aitest.ToolCall("c1", "assign_revisit", string(raw)), nil
		}
		for _, m := range msgs {
			if m.Role == ai.RoleTool && m.ToolCallID == "c1" {
				toolResult = m.Content
			}
		}
		return aitest.ToolCall("c2", "finish", `{"status":"closed"}`), nil
	})
	emitStorePeriodic(t, shop, day40, storeai.RevisitList, "revisit:day40", storeai.Subject{})
	runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return model }}
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return day40 }, runner.Run, nil)

	const wantMsg = "这位顾客上次反馈不需要，延长冷却期内不再列"
	if !strings.Contains(toolResult, wantMsg) {
		t.Fatalf("assign_revisit tool result = %q, want substring %q", toolResult, wantMsg)
	}
}

// 验证 runDispatcher 与 executePreDrafts 接到 DefaultInboxHub 后按 (tenantID, storeID, staffID) 严格隔离推送。
func TestProactiveInboxNotifyTenantIsolation(t *testing.T) {
	shop := open(t)
	ctx := context.Background()
	start := at("2026-06-12", 10, 0)
	now := start.Add(35 * time.Minute)
	shop.SetNow(now)

	custID := seedProactiveCustomer(t, shop, "隔离客", "13800001099")
	seedProactiveAppointment(t, shop, shop.Res.OwnerID, custID, start, "confirmed", false)
	emitStorePeriodic(t, shop, now, storeai.LateArrivalScan, "late_scan:iso", storeai.Subject{Kind: storeai.LateArrivalScan, ID: shop.Res.StoreID})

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

	shop := open(t)
	ctx := context.Background()
	now := at("2026-06-12", 11, 0)
	shop.SetNow(now)

	emitStorePeriodic(t, shop, now, storeai.LateArrivalScan, "late_scan:otel", storeai.Subject{Kind: storeai.LateArrivalScan, ID: shop.Res.StoreID})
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
