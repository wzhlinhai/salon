package storeai_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// revisitTimer 取门店收件箱里的回访清单定时器。
func revisitTimer(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) dbgen.AiTimer {
	t.Helper()
	for _, timer := range rawTimers(t, shop, inboxID) {
		if timer.PeriodicKey != nil && *timer.PeriodicKey == storeai.RevisitList {
			return timer
		}
	}
	t.Fatal("revisit_list timer not found")
	return dbgen.AiTimer{}
}

func (s *revisitShop) setting(key string, value any) {
	s.t.Helper()
	s.Call(s.t, s.Owner, "change_setting", map[string]any{"key": key, "value": value, "effective_from": "2026-11-27"}, 200)
}

// emitRevisitEvent 往门店收件箱放一条回访清单到点事件。
func (s *revisitShop) emitRevisitEvent() {
	s.t.Helper()
	emitEvent(s.t, s.Shop, storeInbox(s.t, s.Shop), s.now, storeai.EventPeriodicDue, source("revisit"), storeai.Subject{}, `{"periodic_key":"revisit_list"}`)
}

// runStore 处理门店收件箱里的事件，模型按 turns 依次回答。
func (s *revisitShop) runStore(turns ...ai.Message) *scriptedModel {
	s.t.Helper()
	model := &scriptedModel{turns: turns}
	runOnce(s.t, s.Shop, s.now, newRunner(s.Shop, model).Run)
	return model
}

// assign 让门店运行调一次 assign_revisit，返回工具回给模型的内容。
func (s *revisitShop) assign(args map[string]any) string {
	s.t.Helper()
	s.emitRevisitEvent()
	model := s.runStore(toolTurn("assign_revisit", args), finalTurn("好"))
	messages := toolMessages(model)
	if len(messages) != 1 {
		s.t.Fatalf("tool messages = %v", messages)
	}
	return messages[0]
}

func (s *revisitShop) rows(customer uuid.UUID) int {
	s.t.Helper()
	var n int
	if err := s.Pool.QueryRow(context.Background(), `SELECT count(*) FROM ai_revisits WHERE customer_id=$1`, customer).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

func (s *revisitShop) args(staff, customer uuid.UUID, mutate func(map[string]any)) map[string]any {
	args := map[string]any{"staff_id": staff, "customer_id": customer, "reason": "lapsed", "script": "{称呼}，好久没见，这周有空来坐坐吗？"}
	if mutate != nil {
		mutate(args)
	}
	return args
}

func TestRevisitTimerFollowsSettings(t *testing.T) {
	s := openRevisit(t)
	now := at("2026-11-27", 8, 0)
	s.SetNow(now)
	runOnce(t, s.Shop, now, noRun)
	inbox := storeInbox(t, s.Shop)
	if timer := revisitTimer(t, s.Shop, inbox.ID); timer.Status != "scheduled" || !timer.DueAt.Time.Equal(at("2026-11-27", 9, 30)) {
		t.Fatalf("timer = %+v", timer)
	}
	s.setting(settings.KeyAIRevisitListAt, "10:15")
	later := at("2026-11-27", 8, 5)
	s.SetNow(later)
	runOnce(t, s.Shop, later, noRun)
	if timer := revisitTimer(t, s.Shop, inbox.ID); !timer.DueAt.Time.Equal(at("2026-11-27", 10, 15)) {
		t.Fatalf("timer after change = %s", timer.DueAt.Time)
	}
}

func TestRevisitTimerDueEmitsEventAndMovesToTomorrow(t *testing.T) {
	s := openRevisit(t)
	now := at("2026-11-27", 8, 0)
	s.SetNow(now)
	runOnce(t, s.Shop, now, noRun)
	s.setting(settings.KeyAIRevisitPerStaff, 0)
	due := at("2026-11-27", 9, 31)
	s.SetNow(due)
	runOnce(t, s.Shop, due, noRun)
	inbox := storeInbox(t, s.Shop)
	events := allEvents(t, s.Shop, inbox.ID)
	if len(events) != 1 || events[0].Kind != storeai.EventPeriodicDue || !strings.Contains(string(events[0].Payload), `"revisit_list"`) {
		t.Fatalf("events = %+v", events)
	}
	if timer := revisitTimer(t, s.Shop, inbox.ID); !timer.DueAt.Time.Equal(at("2026-11-28", 9, 30)) {
		t.Fatalf("timer after fire = %s", timer.DueAt.Time)
	}
}

func TestRevisitTimerSkipsTodayWhenListExists(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("已列顾客", "13800000001")
	s.insertRevisit(0, s.a, customer, "open")
	now := at("2026-11-27", 8, 0)
	s.SetNow(now)
	runOnce(t, s.Shop, now, noRun)
	timer := revisitTimer(t, s.Shop, storeInbox(t, s.Shop).ID)
	if !timer.DueAt.Time.Equal(at("2026-11-28", 9, 30)) {
		t.Fatalf("timer = %s, want tomorrow 09:30", timer.DueAt.Time)
	}
}

func TestRevisitPerStaffZeroRunsNoModel(t *testing.T) {
	s := openRevisit(t)
	s.setting(settings.KeyAIRevisitPerStaff, 0)
	s.emitRevisitEvent()
	model := s.runStore()
	if model.calls != 0 {
		t.Fatalf("model called %d times with per_staff = 0", model.calls)
	}
	if statuses := eventStatus(t, s.Shop, storeInbox(t, s.Shop).ID); len(statuses) != 1 || statuses[0] != "done" {
		t.Fatalf("events = %v", statuses)
	}
}

func TestRevisitRunListsAndAssigns(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("张先生", "13800000001")
	s.visit(customer, s.a, 70)
	s.emitRevisitEvent()
	model := s.runStore(
		toolTurn("list_revisit_candidates", map[string]any{}),
		toolTurn("assign_revisit", s.args(s.a, customer, nil)),
		finalTurn("清单已出"),
	)
	if model.calls != 3 {
		t.Fatalf("model calls = %d", model.calls)
	}
	if got := s.rows(customer); got != 1 {
		t.Fatalf("revisit rows = %d", got)
	}
	if statuses := eventStatus(t, s.Shop, storeInbox(t, s.Shop).ID); len(statuses) != 1 || statuses[0] != "done" {
		t.Fatalf("events = %v", statuses)
	}
}

func TestRevisitAssignRejects(t *testing.T) {
	s := openRevisit(t)
	otherStore, otherStaff, otherCustomer := uuid.New(), uuid.New(), uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.Pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO stores (id,tenant_id,name,created_at) VALUES ($1,$2,'别店',$3)`, otherStore, s.Res.TenantID, s.now)
	exec(`INSERT INTO staff (id,tenant_id,store_id,name,number) VALUES ($1,$2,$3,'别店员工','901')`, otherStaff, s.Res.TenantID, otherStore)
	exec(`INSERT INTO customers (id,tenant_id,store_id,name,phone,created_by) VALUES ($1,$2,$3,'别店顾客','13700000009',$4)`, otherCustomer, s.Res.TenantID, otherStore, otherStaff)
	customer := s.customer("张先生", "13800000001")
	cooled := s.customer("冷却顾客", "13800000002")
	s.insertRevisit(10, s.b, cooled, "done")
	for i := range 3 {
		s.insertRevisit(0, s.b, s.customer("满额顾客", "1390000000"+itoa(i)), "open")
	}
	extra := s.customer("第四位", "13800000009")
	gone, _ := s.Hire("离职员工", "009", "gone", s.Role("发型师"))
	s.Call(t, s.Owner, "deactivate_staff", map[string]any{"staff_id": gone}, 200)

	long := strings.Repeat("字", 121)
	cases := []struct {
		name   string
		args   map[string]any
		reason string
		cust   uuid.UUID
	}{
		{"missing ids", s.args(uuid.Nil, customer, nil), "要指定员工和顾客", customer},
		{"bad reason", s.args(s.a, customer, func(m map[string]any) { m["reason"] = "vip" }), "回访原因只能是 card_expiring、card_balance 或 lapsed", customer},
		{"empty script", s.args(s.a, customer, func(m map[string]any) { m["script"] = "  " }), "话术须在 1 到 120 字之间", customer},
		{"long script", s.args(s.a, customer, func(m map[string]any) { m["script"] = "{称呼}" + long }), "话术须在 1 到 120 字之间", customer},
		{"phone in script", s.args(s.a, customer, func(m map[string]any) { m["script"] = "{称呼}，打 13800138000 约一下" }), "话术里不能写手机号", customer},
		{"digits in script", s.args(s.a, customer, func(m map[string]any) { m["script"] = "{称呼}，号码12345678901" }), "话术里不能写手机号", customer},
		{"no placeholder", s.args(s.a, customer, func(m map[string]any) { m["script"] = "好久没见，来坐坐吧" }), "话术里要用「{称呼}」代替顾客称呼", customer},
		{"other store staff", s.args(otherStaff, customer, nil), "员工不是本店在职员工", customer},
		{"resigned staff", s.args(gone, customer, nil), "员工不是本店在职员工", customer},
		{"other store customer", s.args(s.a, otherCustomer, nil), "顾客不在本店", otherCustomer},
		{"cooldown", s.args(s.a, cooled, nil), "这位顾客近期已列进回访清单，冷却期内不再列", cooled},
		{"staff limit", s.args(s.b, extra, nil), "这位员工今天的回访清单已满", extra},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := s.rows(tc.cust)
			if got := s.assign(tc.args); !strings.Contains(got, tc.reason) {
				t.Fatalf("tool result = %s, want %q", got, tc.reason)
			}
			if after := s.rows(tc.cust); after != before {
				t.Fatalf("rejected assign wrote a row: %d -> %d", before, after)
			}
		})
	}
}

func TestRevisitAssignWritesRow(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("张先生", "13800000001")
	if got := s.assign(s.args(s.a, customer, func(m map[string]any) { m["reason"] = "card_balance" })); !strings.Contains(got, "revisit_id") {
		t.Fatalf("tool result = %s", got)
	}
	var reason, status, script string
	var staff uuid.UUID
	var day time.Time
	if err := s.Pool.QueryRow(context.Background(), `SELECT reason,status,script,staff_id,business_date FROM ai_revisits WHERE customer_id=$1`, customer).Scan(&reason, &status, &script, &staff, &day); err != nil {
		t.Fatal(err)
	}
	if reason != "card_balance" || status != "open" || staff != s.a || !strings.Contains(script, "{称呼}") || day.Format(settings.DateLayout) != "2026-11-27" {
		t.Fatalf("row = %s %s %s %s %s", reason, status, script, staff, day)
	}
}

func TestListMyRevisitsOnlyOwnToday(t *testing.T) {
	s := openRevisit(t)
	mine := s.customer("张三", "13800000001")
	yesterday := s.customer("李四", "13800000002")
	others := s.customer("王五", "13800000003")
	s.visit(mine, s.a, 20)
	s.insertRevisit(0, s.a, mine, "open")
	s.insertRevisit(1, s.a, yesterday, "open")
	s.insertRevisit(0, s.b, others, "open")
	items := s.Call(t, s.aToken, "list_my_revisits", map[string]any{}, 200).Body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %v", items)
	}
	item := items[0].(map[string]any)
	if item["customer_id"] != mine.String() || item["customer_name"] != "张三" || item["script"] != "张三，好久没见，来坐坐？" || item["status"] != "open" || item["days_since_last_visit"] != float64(20) {
		t.Fatalf("item = %v", item)
	}
	if strings.Contains(item["script"].(string), "{称呼}") {
		t.Fatalf("placeholder left in %v", item["script"])
	}
}

func TestMarkRevisit(t *testing.T) {
	s := openRevisit(t)
	mine := s.customer("张三", "13800000001")
	old := s.customer("李四", "13800000002")
	others := s.customer("王五", "13800000003")
	handled := s.customer("赵六", "13800000004")
	mineID := s.insertRevisit(0, s.a, mine, "open")
	oldID := s.insertRevisit(1, s.a, old, "open")
	othersID := s.insertRevisit(0, s.b, others, "open")
	handledID := s.insertRevisit(0, s.a, handled, "done")
	for _, tc := range []struct {
		name string
		id   uuid.UUID
		want string
	}{
		{"other staff", othersID, "没有这条回访"},
		{"unknown id", uuid.New(), "没有这条回访"},
		{"not today", oldID, "只能处理今天的回访"},
		{"not open", handledID, "这条回访已经处理过"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := s.Call(t, s.aToken, "mark_revisit", map[string]any{"id": tc.id, "status": "done", "reaction": "booked"}, 409)
			if r.Detail() != tc.want {
				t.Fatalf("detail = %q, want %q", r.Detail(), tc.want)
			}
		})
	}
	s.Call(t, s.aToken, "mark_revisit", map[string]any{"id": mineID, "status": "open"}, 422)
	s.Call(t, s.aToken, "mark_revisit", map[string]any{"id": mineID, "status": "skipped"}, 200)
	var status string
	var handledAt *time.Time
	if err := s.Pool.QueryRow(context.Background(), `SELECT status,handled_at FROM ai_revisits WHERE id=$1`, mineID).Scan(&status, &handledAt); err != nil {
		t.Fatal(err)
	}
	if status != "skipped" || handledAt == nil {
		t.Fatalf("row = %s %v", status, handledAt)
	}
	for _, id := range []uuid.UUID{othersID, oldID} {
		var st string
		if err := s.Pool.QueryRow(context.Background(), `SELECT status FROM ai_revisits WHERE id=$1`, id).Scan(&st); err != nil || st != "open" {
			t.Fatalf("untouched row = %s %v", st, err)
		}
	}
}

func TestRevisitRowsAreTenantIsolated(t *testing.T) {
	s := openRevisit(t)
	tenantB, storeB, staffB, customerB := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.Pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO tenants (id,name) VALUES ($1,'第二家')`, tenantB)
	exec(`INSERT INTO stores (id,tenant_id,name,created_at) VALUES ($1,$2,'第二家',$3)`, storeB, tenantB, s.now)
	exec(`INSERT INTO staff (id,tenant_id,store_id,name,number) VALUES ($1,$2,$3,'乙店员工','001')`, staffB, tenantB, storeB)
	exec(`INSERT INTO customers (id,tenant_id,store_id,name,phone,created_by) VALUES ($1,$2,$3,'乙店顾客','13700000009',$4)`, customerB, tenantB, storeB, staffB)
	exec(`INSERT INTO ai_revisits (tenant_id,store_id,business_date,staff_id,customer_id,reason,script,created_at)
		VALUES ($1,$2,'2026-11-27',$3,$4,'lapsed','{称呼}，好久没见',$5)`, tenantB, storeB, staffB, customerB, s.now)
	count := func(tenant uuid.UUID) int {
		t.Helper()
		tx := dbtest.AppTx(t, s.Pool, tenant)
		defer dbtest.Rollback(t, tx)
		var n int
		if err := tx.QueryRow(context.Background(), `SELECT count(*) FROM ai_revisits`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count(s.Res.TenantID) != 0 || count(tenantB) != 1 {
		t.Fatalf("visible rows: own tenant %d, other tenant %d", count(s.Res.TenantID), count(tenantB))
	}
}

type revisitQueryCounter struct{ n atomic.Int64 }

func (c *revisitQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}

func (*revisitQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestRevisitListsQueryCountIsConstant(t *testing.T) {
	s := openRevisit(t)
	s.setting(settings.KeyAIRevisitPerStaff, 20)
	counter := &revisitQueryCounter{}
	cfg := s.Pool.Config().Copy()
	cfg.ConnConfig.Tracer = counter
	pool, err := db.NewPoolWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	app := optest.New(t, pool)
	app.SetNow(s.now)
	owner, mineCaller := s.MustCaller(s.Owner), s.MustCaller(s.aToken)
	measure := func() (int64, int64) {
		counter.n.Store(0)
		cands := app.HTTP(t, &owner, "list_revisit_candidates", map[string]any{})
		candCount := counter.n.Load()
		counter.n.Store(0)
		mine := app.HTTP(t, &mineCaller, "list_my_revisits", map[string]any{})
		if cands.Status != 200 || mine.Status != 200 {
			t.Fatalf("status %d %d", cands.Status, mine.Status)
		}
		return candCount, counter.n.Load()
	}
	first := s.customer("计数一", "13800000001")
	s.visit(first, s.a, 70)
	s.insertRevisit(0, s.a, s.customer("计数列", "13800000100"), "open")
	cand1, mine1 := measure()
	for i := range 7 {
		c := s.customer("计数多", "1380000020"+itoa(i))
		s.visit(c, s.a, 70+i)
		s.insertRevisit(0, s.a, s.customer("计数多列", "1380000030"+itoa(i)), "open")
	}
	cand8, mine8 := measure()
	if cand1 != cand8 || mine1 != mine8 {
		t.Fatalf("query counts grew with rows: candidates %d -> %d, my revisits %d -> %d", cand1, cand8, mine1, mine8)
	}
}

func TestRevisitRunKeepsWriteWhenModelFailsAfterwards(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("张先生", "13800000001")
	s.emitRevisitEvent()
	model := &scriptedModel{turns: []ai.Message{toolTurn("assign_revisit", s.args(s.a, customer, nil))}, errAt: 2, err: errors.New("模型超时")}
	runOnce(t, s.Shop, s.now, newRunner(s.Shop, model).Run)
	if got := s.rows(customer); got != 1 {
		t.Fatalf("revisit rows = %d", got)
	}
	if statuses := eventStatus(t, s.Shop, storeInbox(t, s.Shop).ID); len(statuses) != 1 || statuses[0] != "done" {
		t.Fatalf("events = %v", statuses)
	}
}

func TestRevisitTableConstraints(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("张先生", "13800000001")
	other := s.customer("李先生", "13800000002")
	id := s.insertRevisit(0, s.a, customer, "open")
	insert := `INSERT INTO ai_revisits (tenant_id,store_id,business_date,staff_id,customer_id,reason,script,status,handled_at)
		VALUES ($1,$2,'2026-11-27',$3,$4,$5,$6,$7,$8)`
	cases := []struct {
		name string
		sql  string
		args []any
		code string
	}{
		{"one per customer per day", insert, []any{s.Res.TenantID, s.Res.StoreID, s.b, customer, "lapsed", "{称呼}", "open", nil}, "23505"},
		{"bad reason", insert, []any{s.Res.TenantID, s.Res.StoreID, s.b, other, "vip", "{称呼}", "open", nil}, "23514"},
		{"empty script", insert, []any{s.Res.TenantID, s.Res.StoreID, s.b, other, "lapsed", "", "open", nil}, "23514"},
		{"long script", insert, []any{s.Res.TenantID, s.Res.StoreID, s.b, other, "lapsed", strings.Repeat("字", 121), "open", nil}, "23514"},
		{"open with handled_at", insert, []any{s.Res.TenantID, s.Res.StoreID, s.b, other, "lapsed", "{称呼}", "open", s.now}, "23514"},
		{"done without handled_at", insert, []any{s.Res.TenantID, s.Res.StoreID, s.b, other, "lapsed", "{称呼}", "done", nil}, "23514"},
		{"other store staff", insert, []any{s.Res.TenantID, uuid.New(), s.b, other, "lapsed", "{称呼}", "open", nil}, "23503"},
		{"script is not updatable", `UPDATE ai_revisits SET script='改' WHERE id=$1`, []any{id}, "42501"},
		{"rows are not deletable", `DELETE FROM ai_revisits WHERE id=$1`, []any{id}, "42501"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
			defer dbtest.Rollback(t, tx)
			expectSQLError(t, tx, tc.code, tc.sql, tc.args...)
		})
	}
}

func TestRevisitStaffOperationsNeedCustomerView(t *testing.T) {
	s := openRevisit(t)
	role := s.Call(t, s.Owner, "create_role", map[string]any{"name": "无顾客权限", "permissions": []any{map[string]any{"permission": "queue.view"}}}, 200).Body
	_, token := s.Hire("小王", "007", "xiaowang", uuid.MustParse(role["id"].(string)))
	customer := s.customer("张三", "13800000001")
	id := s.insertRevisit(0, s.a, customer, "open")
	// rejection-detail: 权限不足的 403 没有业务说明，只看状态码。
	s.Call(t, token, "list_my_revisits", map[string]any{}, 403)
	// rejection-detail: 权限不足的 403 没有业务说明，只看状态码。
	s.Call(t, token, "mark_revisit", map[string]any{"id": id, "status": "done", "reaction": "booked"}, 403)
	s.Call(t, s.aToken, "list_my_revisits", map[string]any{}, 200)
}

func TestMarkRevisitOtherStaffRowIsNotLocked(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("王五", "13800000003")
	othersID := s.insertRevisit(0, s.b, customer, "open")
	// 别人的行：查询按员工过滤，查不到，不会先锁别人的行再判断。
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	row, err := dbgen.New(tx).GetRevisitForUpdate(context.Background(), dbgen.GetRevisitForUpdateParams{StoreID: s.Res.StoreID, ID: othersID, StaffID: s.a})
	dbtest.Rollback(t, tx)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("query must not return another staff's row: %v %v", row, err)
	}
	r := s.Call(t, s.aToken, "mark_revisit", map[string]any{"id": othersID, "status": "done", "reaction": "booked"}, 409)
	if r.Detail() != "没有这条回访" {
		t.Fatalf("detail = %q", r.Detail())
	}
}

// TestRevisitRunListsWholeStore 门店 AI 跑回访清单时看全店候选：负责人是谁都列出来，不按员工收窄。
func TestRevisitRunListsWholeStore(t *testing.T) {
	s := openRevisit(t)
	customers := []uuid.UUID{s.customer("阿峰负责", "13800000001"), s.customer("小李负责", "13800000002"), s.customer("没有负责人", "13800000003")}
	for _, c := range customers {
		s.visit(c, s.a, 70)
	}
	s.responsible(s.a, customers[0])
	s.responsible(s.b, customers[1])
	s.emitRevisitEvent()
	model := s.runStore(toolTurn("list_revisit_candidates", map[string]any{}), finalTurn("清单已出"))
	if model.calls != 2 {
		t.Fatalf("model calls = %d", model.calls)
	}
	sent := model.messages[1]
	result := sent[len(sent)-1]
	if result.Role != ai.RoleTool {
		t.Fatalf("last message = %+v", result)
	}
	for _, c := range customers {
		if !strings.Contains(result.Content, c.String()) {
			t.Fatalf("store run must see every candidate, missing %s in %s", c, result.Content)
		}
	}
}
