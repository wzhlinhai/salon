package storeai_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// precheckShop 是工资锁定前检查测试用的店：2026-10-10 开店，十月结算月的自动锁定日是 2026-11-15，提醒窗口默认 [11-13, 11-15)。
type precheckShop struct {
	*optest.Shop
	t *testing.T
}

func openPrecheck(t *testing.T) *precheckShop {
	t.Helper()
	shop := open(t)
	if _, err := shop.Pool.Exec(context.Background(), `UPDATE stores SET created_at = $2 WHERE id = $1`, shop.Res.StoreID, at("2026-10-10", 9, 0)); err != nil {
		t.Fatal(err)
	}
	return &precheckShop{Shop: shop, t: t}
}

func (s *precheckShop) setting(day, key string, value any) {
	s.t.Helper()
	s.SetNow(at(day, 8, 0))
	s.Call(s.t, s.Owner, "change_setting", map[string]any{"key": key, "value": value, "effective_from": day}, 200)
}

// fire 让门店调度在 day 当天 09:00 建好定时器，再在 10:30 越过默认的 10:00 触发时刻。
func (s *precheckShop) fire(day string) {
	s.t.Helper()
	s.fireAt(day, 9, 0, 10, 30)
}

func (s *precheckShop) fireAt(day string, h1, m1, h2, m2 int) {
	s.t.Helper()
	for _, when := range []time.Time{at(day, h1, m1), at(day, h2, m2)} {
		s.SetNow(when)
		runOnce(s.t, s.Shop, when, noRun)
	}
}

// sent 返回门店收件箱里工资锁定前检查的事件。
func (s *precheckShop) sent() []dbgen.AiInboxEvent {
	s.t.Helper()
	out := []dbgen.AiInboxEvent{}
	for _, event := range allEvents(s.t, s.Shop, storeInbox(s.t, s.Shop).ID) {
		if strings.HasPrefix(event.SourceKey, storeai.PayrollPrecheck+":") {
			out = append(out, event)
		}
	}
	return out
}

func (s *precheckShop) timer() dbgen.AiTimer {
	s.t.Helper()
	for _, timer := range rawTimers(s.t, s.Shop, storeInbox(s.t, s.Shop).ID) {
		if timer.PeriodicKey != nil && *timer.PeriodicKey == storeai.PayrollPrecheck {
			return timer
		}
	}
	s.t.Fatal("payroll_precheck timer not found")
	return dbgen.AiTimer{}
}

func (s *precheckShop) expectSent(day string, want int) {
	s.t.Helper()
	s.fire(day)
	if got := len(s.sent()); got != want {
		s.t.Fatalf("after %s: %d precheck events, want %d: %+v", day, got, want, s.sent())
	}
}

func TestPayrollPrecheckNotSentBeforeWindow(t *testing.T) {
	openPrecheck(t).expectSent("2026-11-12", 0)
}

func TestPayrollPrecheckSentOnFirstWindowDay(t *testing.T) {
	s := openPrecheck(t)
	s.expectSent("2026-11-13", 1)
	events := s.sent()
	if events[0].SourceKey != "payroll_precheck:2026-10" || events[0].Kind != storeai.EventPeriodicDue || !strings.Contains(string(events[0].Payload), `"2026-10"`) {
		t.Fatalf("event = %+v", events[0])
	}
}

func TestPayrollPrecheckNotSentOnLockDay(t *testing.T) {
	openPrecheck(t).expectSent("2026-11-15", 0)
}

func TestPayrollPrecheckLastWindowDaySends(t *testing.T) {
	openPrecheck(t).expectSent("2026-11-14", 1)
}

func TestPayrollPrecheckZeroDaysSendsNothing(t *testing.T) {
	s := openPrecheck(t)
	s.setting("2026-11-13", settings.KeyAIPayrollPrecheckDays, 0)
	s.expectSent("2026-11-14", 0)
}

func TestPayrollPrecheckDaysWidenWindow(t *testing.T) {
	s := openPrecheck(t)
	s.setting("2026-11-10", settings.KeyAIPayrollPrecheckDays, 5)
	s.expectSent("2026-11-10", 1)
}

func TestPayrollPrecheckSameMonthSentOnce(t *testing.T) {
	s := openPrecheck(t)
	s.expectSent("2026-11-13", 1)
	s.expectSent("2026-11-14", 1)
}

func TestPayrollPrecheckSkipsLockedEarlierMonth(t *testing.T) {
	s := openPrecheck(t)
	s.SetNow(at("2026-11-02", 9, 0))
	s.Call(t, s.Owner, "lock_payroll_month", map[string]any{"month": "2026-10"}, 200)
	// 十月已锁，最早未锁的是十一月（锁定日 12-15），11-13 还不在它的窗口里。
	s.expectSent("2026-11-13", 0)
}

func TestPayrollPrecheckFollowsSettingTime(t *testing.T) {
	s := openPrecheck(t)
	s.setting("2026-11-13", settings.KeyAIPayrollPrecheckAt, "11:00")
	s.fireAt("2026-11-13", 9, 0, 10, 30)
	if got := len(s.sent()); got != 0 {
		t.Fatalf("sent before the set time: %+v", s.sent())
	}
	if due := s.timer().DueAt.Time; !due.Equal(at("2026-11-13", 11, 0)) {
		t.Fatalf("timer due = %s", due)
	}
	s.SetNow(at("2026-11-13", 11, 30))
	runOnce(t, s.Shop, at("2026-11-13", 11, 30), noRun)
	if got := len(s.sent()); got != 1 {
		t.Fatalf("sent after the set time = %d", got)
	}
}

func TestPayrollPrecheckUsesBusinessDay(t *testing.T) {
	s := openPrecheck(t)
	// 营业日结束时间 03:00：11-15 凌晨 01:30 营业日还是 11-14（窗口最后一天），按自然日算已是锁定日不会发。
	s.setting("2026-11-10", settings.KeyAIPayrollPrecheckAt, "01:00")
	s.SetNow(at("2026-11-10", 8, 0))
	s.Call(t, s.Owner, "change_setting", map[string]any{"key": settings.KeyBusinessDayEnd, "value": "03:00", "effective_from": "2026-11-11"}, 200)
	s.fireAt("2026-11-15", 0, 30, 1, 30)
	if got := len(s.sent()); got != 1 {
		t.Fatalf("business day is still 11-14, want 1 event, got %+v", s.sent())
	}
}

// facts 取老板看到的结算月事实。
func (s *precheckShop) facts(month string) map[string]any {
	s.t.Helper()
	return s.Call(s.t, s.Owner, "payroll_precheck_facts", map[string]any{"month": month}, 200).Body
}

func (s *precheckShop) punch(staff uuid.UUID, day string, hour int) {
	s.t.Helper()
	s.Call(s.t, s.Owner, "add_punch", map[string]any{"staff_id": staff, "at": at(day, hour, 0).Format(time.RFC3339), "reason": "补卡"}, 200)
}

func missingDays(t *testing.T, facts map[string]any) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	for _, item := range facts["missing_punches"].([]any) {
		row := item.(map[string]any)
		out[row["staff_id"].(string)] = row["missing_days"].(float64)
	}
	return out
}

func TestPayrollPrecheckFactsCountsMissingPerStaffAndExcludesApproved(t *testing.T) {
	s := openPrecheck(t)
	a, _ := s.Hire("阿峰", "002", "afeng", s.Role("发型师"))
	b, _ := s.Hire("小李", "003", "xiaoli", s.Role("发型师"))
	s.SetNow(at("2026-11-27", 10, 0))
	s.punch(a, "2026-11-10", 9)
	s.punch(a, "2026-11-11", 9)
	s.punch(b, "2026-11-10", 9)
	s.punch(b, "2026-11-12", 9)
	s.Call(t, s.Owner, "approve_attendance", map[string]any{"staff_id": b, "business_date": "2026-11-10", "reason": "外出"}, 200)
	// 员工 c 唯一的漏打卡天已核准，不该出现在清单里。
	c, _ := s.Hire("小王", "004", "xiaowang", s.Role("发型师"))
	s.punch(c, "2026-11-10", 9)
	s.Call(t, s.Owner, "approve_attendance", map[string]any{"staff_id": c, "business_date": "2026-11-10", "reason": "外出"}, 200)
	got := missingDays(t, s.facts("2026-11"))
	if len(got) != 2 || got[a.String()] != 2 || got[b.String()] != 1 {
		t.Fatalf("missing = %v", got)
	}
	if other := missingDays(t, s.facts("2026-10")); len(other) != 0 {
		t.Fatalf("october has no punches, got %v", other)
	}
}

func TestPayrollPrecheckFactsHeader(t *testing.T) {
	s := openPrecheck(t)
	s.SetNow(at("2026-11-27", 10, 0))
	facts := s.facts("2026-10")
	if facts["month"] != "2026-10" || facts["auto_lock_date"] != "2026-11-15" || facts["locked"] != false || facts["subject_id"] != storeai.PayrollMonthSubjectID(s.Res.StoreID, "2026-10").String() {
		t.Fatalf("facts = %v", facts)
	}
	s.Call(t, s.Owner, "lock_payroll_month", map[string]any{"month": "2026-10"}, 200)
	if s.facts("2026-10")["locked"] != true {
		t.Fatal("locked month must report locked")
	}
	s.Call(t, s.Owner, "payroll_precheck_facts", map[string]any{"month": "2026-09"}, 409) // rejection-detail: 开店前的月份由 payrollmonth.Check 的既有测试守文案
}

// insertAftersale 直接给订单插一张待审批的返工售后单。
func insertAftersale(t *testing.T, shop *optest.Shop, orderID uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := shop.Pool.QueryRow(context.Background(), `
INSERT INTO aftersales (tenant_id, store_id, order_id, type, reason, business_date, created_by)
VALUES ($1,$2,$3,'redo','返工','2026-11-10',$4) RETURNING id`, shop.Res.TenantID, shop.Res.StoreID, orderID, shop.Res.OwnerID).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPayrollPrecheckFactsCouponsAndAftersales(t *testing.T) {
	s := openPrecheck(t)
	s.SetNow(at("2026-11-27", 10, 0))
	inMonth := insertCouponRedemption(t, s.Shop, at("2026-11-12", 15, 0))
	insertCouponRedemption(t, s.Shop, at("2026-10-20", 15, 0))
	// 十一月最后一天的 23:30 属于十一月营业日。
	inMonthLate := insertCouponRedemption(t, s.Shop, at("2026-11-30", 23, 30))
	// 查询窗口前后放宽了几天，相邻月的这两张必须靠营业日筛掉。
	insertCouponRedemption(t, s.Shop, at("2026-10-31", 15, 0))
	insertCouponRedemption(t, s.Shop, at("2026-12-01", 15, 0))
	facts := s.facts("2026-11")
	coupons := facts["unlinked_coupons"].(map[string]any)
	if coupons["count"] != float64(2) || len(coupons["ids"].([]any)) != 2 || coupons["ids"].([]any)[0] != inMonth.String() || coupons["ids"].([]any)[1] != inMonthLate.String() {
		t.Fatalf("coupons = %v", coupons)
	}
	if got := s.facts("2026-10")["unlinked_coupons"].(map[string]any)["count"]; got != float64(2) {
		t.Fatalf("october coupons = %v", got)
	}
	if got := facts["pending_aftersales"].(map[string]any)["count"]; got != float64(0) {
		t.Fatalf("aftersales = %v", got)
	}
	first := newAftersale(t, s.Shop, "2026-11-10")
	var orderID uuid.UUID
	if err := s.Pool.QueryRow(context.Background(), `SELECT order_id FROM aftersales WHERE id = $1`, first).Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	second := insertAftersale(t, s.Shop, orderID)
	s.SetNow(at("2026-11-27", 10, 0))
	after := s.facts("2026-11")["pending_aftersales"].(map[string]any)
	if after["count"] != float64(2) || len(after["ids"].([]any)) != 2 || after["ids"].([]any)[0] != first.String() || after["ids"].([]any)[1] != second.String() {
		t.Fatalf("aftersales = %v", after)
	}
	s.Call(t, s.Owner, "approve_aftersale", map[string]any{"id": first}, 200)
	if got := s.facts("2026-11")["pending_aftersales"].(map[string]any)["count"]; got != float64(1) {
		t.Fatalf("approved aftersale must leave the pending list, got %v", got)
	}
}

func TestPayrollPrecheckFactsIDCapIsTwenty(t *testing.T) {
	s := openPrecheck(t)
	s.SetNow(at("2026-11-27", 10, 0))
	for i := range 22 {
		insertCouponRedemption(t, s.Shop, at("2026-11-12", 9, i))
	}
	orderID := createDigestOrderDay(t, s.Shop, "2026-11-10")
	parsed := uuid.MustParse(orderID)
	for range 22 {
		insertAftersale(t, s.Shop, parsed)
	}
	s.SetNow(at("2026-11-27", 10, 0))
	facts := s.facts("2026-11")
	for _, key := range []string{"unlinked_coupons", "pending_aftersales"} {
		part := facts[key].(map[string]any)
		if part["count"] != float64(22) || len(part["ids"].([]any)) != 20 {
			t.Fatalf("%s = count %v, ids %d", key, part["count"], len(part["ids"].([]any)))
		}
	}
}

func TestPayrollPrecheckFactsOtherStoreNotCounted(t *testing.T) {
	s := openPrecheck(t)
	s.SetNow(at("2026-11-27", 10, 0))
	otherStore, otherStaff := uuid.New(), uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.Pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO stores (id,tenant_id,name,created_at) VALUES ($1,$2,'别店',$3)`, otherStore, s.Res.TenantID, at("2026-10-10", 9, 0))
	exec(`INSERT INTO staff (id,tenant_id,store_id,name,number) VALUES ($1,$2,$3,'别店员工','901')`, otherStaff, s.Res.TenantID, otherStore)
	err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		key := uuid.NewString()
		if _, err := q.CreateRedemption(context.Background(), dbgen.CreateRedemptionParams{
			TenantID: s.Res.TenantID, StoreID: otherStore, Platform: "douyin", CouponCode: key, IdempotencyKey: key, RedeemedBy: otherStaff,
			CreatedAt: pgtype.Timestamptz{Time: at("2026-11-12", 15, 0), Valid: true},
		}); err != nil {
			return err
		}
		_, err := q.UpdateRedemption(context.Background(), dbgen.UpdateRedemptionParams{
			StoreID: otherStore, IdempotencyKey: key, Status: "redeemed", RedeemedAt: pgtype.Timestamptz{Time: at("2026-11-12", 15, 0), Valid: true},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	facts := s.facts("2026-11")
	if facts["unlinked_coupons"].(map[string]any)["count"] != float64(0) || len(missingDays(t, facts)) != 0 {
		t.Fatalf("other store leaked: %v", facts)
	}
}

func TestPayrollPrecheckFactsHaveNoNamesOrPhones(t *testing.T) {
	s := openPrecheck(t)
	a, _ := s.Hire("独特姓名甲", "002", "afeng", s.Role("发型师"))
	s.SetNow(at("2026-11-27", 10, 0))
	s.punch(a, "2026-11-10", 9)
	newAftersale(t, s.Shop, "2026-11-11")
	s.SetNow(at("2026-11-27", 10, 0))
	raw, err := json.Marshal(s.facts("2026-11"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, banned := range []string{"独特姓名甲", "汇总顾客", "13800138000", "颜色不对", "phone", "name"} {
		if strings.Contains(text, banned) {
			t.Fatalf("facts leak %q: %s", banned, text)
		}
	}
}

func TestPayrollPrecheckFactsNeedPayrollManage(t *testing.T) {
	s := openPrecheck(t)
	_, token := s.Hire("小李", "003", "xiaoli", s.Role("发型师"))
	s.Call(t, token, "payroll_precheck_facts", map[string]any{"month": "2026-10"}, 403) // rejection-detail: 无 payroll.manage 权限统一 403
}

func TestPayrollPrecheckFactsQueryCountIsConstant(t *testing.T) {
	s := openPrecheck(t)
	counter := &revisitQueryCounter{}
	cfg := s.Pool.Config().Copy()
	cfg.ConnConfig.Tracer = counter
	pool, err := db.NewPoolWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	app := optest.New(t, pool)
	now := at("2026-11-27", 10, 0)
	app.SetNow(now)
	s.SetNow(now)
	owner := s.MustCaller(s.Owner)
	measure := func() int64 {
		counter.n.Store(0)
		if got := app.HTTP(t, &owner, "payroll_precheck_facts", map[string]any{"month": "2026-11"}); got.Status != 200 {
			t.Fatalf("status %d", got.Status)
		}
		return counter.n.Load()
	}
	first, _ := s.Hire("计数一", "010", "count01", s.Role("发型师"))
	s.punch(first, "2026-11-10", 9)
	insertCouponRedemption(t, s.Shop, at("2026-11-12", 9, 0))
	few := measure()
	for i := range 6 {
		staff, _ := s.Hire("计数多", "02"+itoa(i), "countm"+itoa(i), s.Role("发型师"))
		s.punch(staff, "2026-11-10", 9)
		insertCouponRedemption(t, s.Shop, at("2026-11-12", 10, i))
	}
	many := measure()
	if few != many {
		t.Fatalf("query count grew with staff and rows: %d -> %d", few, many)
	}
}

func payrollSubject(s *precheckShop, month string) storeai.Subject {
	return storeai.Subject{Kind: storeai.SubjectPayrollMonth, ID: storeai.PayrollMonthSubjectID(s.Res.StoreID, month)}
}

func TestStoreRunAcceptsPayrollMonthSubject(t *testing.T) {
	s := openPrecheck(t)
	now := at("2026-11-27", 10, 0)
	staff, _ := s.Hire("小李", "002", "li01", s.Role("发型师"))
	subject := payrollSubject(s, "2026-11")
	emitEvent(t, s.Shop, storeInbox(t, s.Shop), now, storeai.EventPeriodicDue, "payroll_precheck:2026-11", storeai.Subject{}, `{"month":"2026-11"}`)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("create_request", map[string]any{"to_staff_id": staff, "kind": "inform", "subject_kind": subject.Kind, "subject_id": subject.ID}),
		toolTurn("schedule_follow_up", map[string]any{"subject_kind": subject.Kind, "subject_id": subject.ID, "minutes": 60}),
		finalTurn("已交办"),
	}}
	runOnce(t, s.Shop, now, newRunner(s.Shop, model).Run)
	events := allEvents(t, s.Shop, staffInbox(t, s.Shop, staff).ID)
	if len(events) != 1 || events[0].SubjectKind == nil || *events[0].SubjectKind != storeai.SubjectPayrollMonth || *events[0].SubjectID != subject.ID {
		t.Fatalf("employee events = %+v", events)
	}
	for _, text := range toolMessages(model) {
		if strings.Contains(text, "不认识") || strings.Contains(text, "对象不在本店") {
			t.Fatalf("tool message = %s", text)
		}
	}
}

func TestStoreRunRejectsUnknownOrLockedPayrollMonth(t *testing.T) {
	s := openPrecheck(t)
	now := at("2026-11-27", 10, 0)
	s.SetNow(now)
	s.Call(t, s.Owner, "lock_payroll_month", map[string]any{"month": "2026-10"}, 200)
	staff, _ := s.Hire("小李", "002", "li01", s.Role("发型师"))
	foreign := storeai.PayrollMonthSubjectID(uuid.New(), "2026-11")
	locked := payrollSubject(s, "2026-10")
	emitEvent(t, s.Shop, storeInbox(t, s.Shop), now, storeai.EventPeriodicDue, "payroll_precheck:2026-11", storeai.Subject{}, "{}")
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("create_request", map[string]any{"to_staff_id": staff, "kind": "inform", "subject_kind": storeai.SubjectPayrollMonth, "subject_id": foreign}),
		toolTurn("schedule_follow_up", map[string]any{"subject_kind": storeai.SubjectPayrollMonth, "subject_id": foreign, "minutes": 60}),
		toolTurn("create_request", map[string]any{"to_staff_id": staff, "kind": "inform", "subject_kind": locked.Kind, "subject_id": locked.ID}),
		finalTurn("知道了"),
	}}
	runOnce(t, s.Shop, now, newRunner(s.Shop, model).Run)
	texts := toolMessages(model)
	if len(texts) < 3 || !strings.Contains(texts[0], "对象不在本店") || !strings.Contains(texts[1], "对象不在本店") || !strings.Contains(texts[2], "这个结算月已经锁定") {
		t.Fatalf("tool messages = %v", texts)
	}
	if events := allEvents(t, s.Shop, staffInbox(t, s.Shop, staff).ID); len(events) != 0 {
		t.Fatalf("request emitted: %+v", events)
	}
}

func TestEmployeeRunGetsPayrollMonthFactsAndTools(t *testing.T) {
	s := openPrecheck(t)
	now := at("2026-11-27", 10, 0)
	staff, _ := s.Hire("小李", "002", "li01", s.Role("发型师"))
	runOnce(t, s.Shop, now, newRunner(s.Shop, &scriptedModel{turns: []ai.Message{finalTurn("安静")}}).Run)
	createRequest(t, s.Shop, now, storeai.CreateRequestInput{
		StoreID: s.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: payrollSubject(s, "2026-11"),
	})
	model := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	runOnce(t, s.Shop, now, newRunner(s.Shop, model).Run)
	var user string
	for _, message := range model.messages[0] {
		if message.Role == ai.RoleUser {
			user += message.Content
		}
	}
	if !strings.Contains(user, "2026-11") {
		t.Fatalf("employee prompt lacks the month: %s", user)
	}
	names := []string{}
	for _, tool := range model.tools[0] {
		names = append(names, tool.Name)
	}
	if !strings.Contains(strings.Join(names, ","), "list_my_attendance") {
		t.Fatalf("employee tools = %v", names)
	}
}
