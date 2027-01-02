package storeai_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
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

func (s *revisitShop) tickNoRun(when time.Time) {
	s.t.Helper()
	s.SetNow(when)
	runOnce(s.t, s.Shop, when, noRun)
}

// emitRevisitEvent 往门店收件箱放一条回访清单到点事件。
func (s *revisitShop) emitRevisitEvent() {
	s.t.Helper()
	emitEvent(s.t, s.Shop, storeInbox(s.t, s.Shop), s.now, storeai.EventPeriodicDue, source("revisit"), storeai.Subject{}, `{"periodic_key":"revisit_list"}`)
}

// scriptItem 是模型收到的一条：序号和事实。
type scriptItem struct {
	N       int     `json:"n"`
	Reason  string  `json:"reason"`
	Days    int     `json:"days_since_last_visit"`
	Count   *int    `json:"remaining_count"`
	Amount  *string `json:"remaining_amount"`
	Problem string  `json:"problem"`
}

const goodScript = "{称呼}，好久没见，这周有空来坐坐吗？"

// answerAll 给每个序号回同一句话术。
func answerAll(items []scriptItem, script string) string {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, map[string]any{"n": item.N, "script": script})
	}
	raw, _ := json.Marshal(map[string]any{"items": out})
	return string(raw)
}

// scriptModel 是写话术的假模型：reply 收到第几次调用和输入里的各条，返回模型的原文。
func scriptModel(reply func(call int, items []scriptItem) string) *aitest.Model {
	return aitest.NewModel(func(_ context.Context, call int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		var input struct {
			Items []scriptItem `json:"items"`
		}
		if err := json.Unmarshal([]byte(messages[len(messages)-1].Content), &input); err != nil {
			return ai.Message{}, err
		}
		return aitest.Assistant(reply(call, input.Items)), nil
	})
}

func goodScripts() *aitest.Model {
	return scriptModel(func(_ int, items []scriptItem) string { return answerAll(items, goodScript) })
}

// runList 放一条回访清单事件并跑完；事件必须办完。
func (s *revisitShop) runList(model ai.Model) {
	s.t.Helper()
	s.emitRevisitEvent()
	runOnce(s.t, s.Shop, s.now, newRunner(s.Shop, model).Run)
	s.requireListDone()
}

func (s *revisitShop) requireListDone() {
	s.t.Helper()
	for _, status := range eventStatus(s.t, s.Shop, storeInbox(s.t, s.Shop).ID) {
		if status != "done" {
			s.t.Fatalf("store events = %v", eventStatus(s.t, s.Shop, storeInbox(s.t, s.Shop).ID))
		}
	}
}

// lapsedCustomers 造 n 位好久没来的顾客，负责人都是 staff，没来的天数从 100 起各不相同。
func (s *revisitShop) lapsedCustomers(staff uuid.UUID, n int) map[int]uuid.UUID {
	s.t.Helper()
	byDays := map[int]uuid.UUID{}
	for i := range n {
		c := s.customer("顾客"+itoa(i), fmt.Sprintf("1380000%04d", i+1))
		s.visit(c, staff, 100+i)
		byDays[100+i] = c
	}
	return byDays
}

// assigned 数今天分给 staff 的回访。
func (s *revisitShop) assigned(staff uuid.UUID) int {
	s.t.Helper()
	return dbtest.Count(s.t, s.Pool, s.Res.TenantID, "ai_revisits", "staff_id = $1 AND business_date = '2026-11-27'", staff)
}

func (s *revisitShop) script(customer uuid.UUID) string {
	s.t.Helper()
	var script string
	if err := s.Pool.QueryRow(context.Background(), `SELECT script FROM ai_revisits WHERE customer_id=$1`, customer).Scan(&script); err != nil {
		s.t.Fatal(err)
	}
	return script
}

func (s *revisitShop) rows(customer uuid.UUID) int {
	s.t.Helper()
	return dbtest.Count(s.t, s.Pool, s.Res.TenantID, "ai_revisits", "customer_id = $1", customer)
}

func TestRevisitTimerFollowsSettings(t *testing.T) {
	s := openRevisit(t)
	s.tickNoRun(at("2026-11-27", 8, 0))
	inbox := storeInbox(t, s.Shop)
	if timer := revisitTimer(t, s.Shop, inbox.ID); timer.Status != "scheduled" || !timer.DueAt.Time.Equal(at("2026-11-27", 9, 30)) {
		t.Fatalf("timer = %+v", timer)
	}
	s.setSetting(settings.KeyAIRevisitListAt, "10:15")
	s.tickNoRun(at("2026-11-27", 8, 5))
	if timer := revisitTimer(t, s.Shop, inbox.ID); !timer.DueAt.Time.Equal(at("2026-11-27", 10, 15)) {
		t.Fatalf("timer after change = %s", timer.DueAt.Time)
	}
}

func TestRevisitTimerDueEmitsEventAndMovesToTomorrow(t *testing.T) {
	s := openRevisit(t)
	s.tickNoRun(at("2026-11-27", 8, 0))
	s.setSetting(settings.KeyAIRevisitPerStaff, 0)
	s.tickNoRun(at("2026-11-27", 9, 31))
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
	s.tickNoRun(at("2026-11-27", 8, 0))
	timer := revisitTimer(t, s.Shop, storeInbox(t, s.Shop).ID)
	if !timer.DueAt.Time.Equal(at("2026-11-28", 9, 30)) {
		t.Fatalf("timer = %s, want tomorrow 09:30", timer.DueAt.Time)
	}
}

func TestRevisitPerStaffZeroRunsNoModel(t *testing.T) {
	s := openRevisit(t)
	s.setSetting(settings.KeyAIRevisitPerStaff, 0)
	s.emitRevisitEvent()
	s.visit(s.customer("张先生", "13800000001"), s.a, 70)
	model := goodScripts()
	runOnce(t, s.Shop, s.now, newRunner(s.Shop, model).Run)
	if model.Calls() != 0 {
		t.Fatalf("model called %d times with per_staff = 0", model.Calls())
	}
	if statuses := eventStatus(t, s.Shop, storeInbox(t, s.Shop).ID); len(statuses) != 1 || statuses[0] != "done" {
		t.Fatalf("events = %v", statuses)
	}
}

// 清单由代码排，模型只被叫一次写话术：不给工具，输入里没有编号、姓名和手机号；过程照样记进运行记录和用量。
func TestRevisitRunAssignsWithOneScriptCall(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("张先生", "13800000001")
	s.visit(customer, s.a, 70)
	s.storedCard(customer, "200.00")
	model := scriptModel(func(_ int, items []scriptItem) string {
		if len(items) != 1 || items[0].Reason != "card_balance" || items[0].Days != 70 || items[0].Amount == nil {
			t.Errorf("items = %+v", items)
		}
		return answerAll(items, "{称呼}，您 70 天没来了，卡里还有余额，这周有空吗？")
	})
	s.runList(model)
	if model.Calls() != 1 {
		t.Fatalf("model calls = %d", model.Calls())
	}
	request := model.Request(1)
	if !request.JSONMode || len(request.Tools) != 0 {
		t.Fatalf("script call: json mode %v, tools %d", request.JSONMode, len(request.Tools))
	}
	for _, message := range request.Messages {
		for _, private := range []string{customer.String(), s.a.String(), "张先生", "13800000001", "阿峰"} {
			if strings.Contains(message.Content, private) {
				t.Fatalf("script input leaks %q: %s", private, message.Content)
			}
		}
	}
	var reason, status, script string
	var staff uuid.UUID
	var day time.Time
	if err := s.Pool.QueryRow(context.Background(), `SELECT reason,status,script,staff_id,business_date FROM ai_revisits WHERE customer_id=$1`, customer).Scan(&reason, &status, &script, &staff, &day); err != nil {
		t.Fatal(err)
	}
	if reason != "card_balance" || status != "open" || staff != s.a || script != "{称呼}，您 70 天没来了，卡里还有余额，这周有空吗？" || day.Format(settings.DateLayout) != "2026-11-27" {
		t.Fatalf("row = %s %s %s %s %s", reason, status, script, staff, day)
	}
	session, messages := couponSession(t, s.Shop)
	if session != "closed" || !sameStrings(toolCallNames(messages), []string{"assign_revisit", "finish"}) || !strings.Contains(string(mustJSON(t, messages)), "script_by") {
		t.Fatalf("session = %s %v", session, toolCallNames(messages))
	}
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_model_calls", "run_kind = 'store'"); n != 1 {
		t.Fatalf("recorded model calls = %d", n)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// 每人到上限为止，今天已有的算进去；同一天再到点一次也不会多分。
func TestRevisitRunStopsAtPerStaffAcrossRuns(t *testing.T) {
	s := openRevisit(t)
	s.lapsedCustomers(s.a, 5)
	s.insertRevisit(0, s.a, s.customer("早上已列", "13900000001"), "open")
	model := goodScripts()
	s.runList(model)
	if s.assigned(s.a) != 3 || model.Calls() != 1 {
		t.Fatalf("assigned = %d, model calls = %d", s.assigned(s.a), model.Calls())
	}
	s.runList(model)
	if s.assigned(s.a) != 3 || model.Calls() != 1 {
		t.Fatalf("after the second run: assigned = %d, model calls = %d", s.assigned(s.a), model.Calls())
	}
}

// 写入时被规则拒绝的（这里是写话术期间别处先列了他）跳过，同一次运行里再取一批补上。
func TestRevisitRunRefillsAfterRejection(t *testing.T) {
	s := openRevisit(t)
	byDays := s.lapsedCustomers(s.a, 4)
	var taken uuid.UUID
	var sizes []int
	s.runList(scriptModel(func(call int, items []scriptItem) string {
		sizes = append(sizes, len(items))
		if call == 1 {
			taken = byDays[items[0].Days]
			s.insertRevisit(0, s.b, taken, "open")
		}
		return answerAll(items, goodScript)
	}))
	if len(sizes) != 2 || sizes[0] != 3 || sizes[1] != 1 {
		t.Fatalf("batch sizes = %v, want 3 then 1", sizes)
	}
	if s.assigned(s.a) != 3 || s.rows(taken) != 1 {
		t.Fatalf("assigned = %d, rows of the taken customer = %d", s.assigned(s.a), s.rows(taken))
	}
}

// 候选一直在、但每次写入都被拒绝（负责员工已停用，卡快到期）：每位只试一次，运行会停下来，别人的照常分。
func TestRevisitRunStopsWhenEveryCandidateIsRejected(t *testing.T) {
	s := openRevisit(t)
	gone, _ := s.Hire("离职员工", "009", "gone", s.Role("发型师"))
	expiring := s.customer("快到期", "13800000001")
	s.visit(expiring, gone, 5)
	s.storedCard(expiring, "200.00")
	if _, err := s.Pool.Exec(context.Background(), `UPDATE cards SET expires_on='2026-12-01' WHERE customer_id=$1`, expiring); err != nil {
		t.Fatal(err)
	}
	s.Call(t, s.Owner, "deactivate_staff", map[string]any{"staff_id": gone}, 200)
	if got := s.candidateFor(expiring); got == nil || got["staff_id"] != gone.String() {
		t.Fatalf("前提不成立：候选里应有负责员工已停用的快到期顾客，得到 %v", got)
	}
	other := s.customer("正常顾客", "13800000002")
	s.visit(other, s.a, 70)
	model := goodScripts()
	s.runList(model)
	if model.Calls() != 1 || s.rows(expiring) != 0 || s.rows(other) != 1 {
		t.Fatalf("model calls = %d, rows = %d and %d", model.Calls(), s.rows(expiring), s.rows(other))
	}
}

// 不合格的话术写不进库：先带着原因重写一次，还不行换固定话术。多余的序号丢掉。
func TestRevisitRunRewritesThenFallsBackToFixedScript(t *testing.T) {
	for _, tc := range []struct {
		name string
		// bad 是模型第一次的原文。
		bad func(items []scriptItem) string
	}{
		{"phone number", func(items []scriptItem) string { return answerAll(items, "{称呼}，打 13800138000 约一下") }},
		{"another customer's number", func(items []scriptItem) string { return answerAll(items, "{称呼}，您 999 天没来了") }},
		{"only an extra number", func([]scriptItem) string { return `{"items":[{"n":7,"script":"{称呼}，序号不对的话术"}]}` }},
		{"not json", func([]scriptItem) string { return "好的，这就写" }},
	} {
		for _, rewritten := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s rewritten=%v", tc.name, rewritten), func(t *testing.T) {
				s := openRevisit(t)
				customer := s.customer("张先生", "13800000001")
				s.visit(customer, s.a, 70)
				model := scriptModel(func(call int, items []scriptItem) string {
					if call == 2 && items[0].Problem == "" {
						t.Error("the rewrite must say what was wrong")
					}
					if call == 2 && rewritten {
						return answerAll(items, goodScript)
					}
					return tc.bad(items)
				})
				s.runList(model)
				got := s.script(customer)
				if model.Calls() != 2 || (got == goodScript) != rewritten {
					t.Fatalf("model calls = %d, script = %q", model.Calls(), got)
				}
				if !rewritten && !strings.Contains(got, "好久没见您了") {
					t.Fatalf("script = %q, want the fixed one", got)
				}
			})
		}
	}
}

// 合格的留下，只重写不合格的那几条。
func TestRevisitRunRewritesOnlyTheBadOnes(t *testing.T) {
	s := openRevisit(t)
	byDays := s.lapsedCustomers(s.a, 2)
	swapped := 0
	model := scriptModel(func(call int, items []scriptItem) string {
		if call == 2 {
			if len(items) != 1 || items[0].Days != swapped {
				t.Errorf("rewrite items = %+v, want only the one with %d days", items, swapped)
			}
			return answerAll(items, goodScript)
		}
		// 第一条写自己的天数，第二条错用了第一条的天数。
		swapped = items[1].Days
		own := "{称呼}，您 " + itoa(items[0].Days) + " 天没来了"
		return answerAll(items, own)
	})
	s.runList(model)
	if model.Calls() != 2 || s.script(byDays[swapped]) != goodScript {
		t.Fatalf("model calls = %d, script = %q", model.Calls(), s.script(byDays[swapped]))
	}
}

// 模型报错、没配模型、到每日上限：全部用固定话术，清单照出，报错后这次运行不再叫模型。
func TestRevisitRunWithoutUsableModelUsesFixedScripts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(s *revisitShop) (*aitest.Model, *storeai.Runner)
		calls int
	}{
		{"model error", func(s *revisitShop) (*aitest.Model, *storeai.Runner) {
			model := aitest.Err(errors.New("模型超时"))
			return model, newRunner(s.Shop, model)
		}, 1},
		{"no model", func(s *revisitShop) (*aitest.Model, *storeai.Runner) {
			return aitest.Err(nil), newRunner(s.Shop, nil)
		}, 0},
		{"daily limit", func(s *revisitShop) (*aitest.Model, *storeai.Runner) {
			setDailyLimit(s.t, s.Shop, 10)
			spendToday(s.t, s.Shop, s.now.Add(-time.Hour), 11)
			model := goodScripts()
			return model, limitedRunner(s.t, s.Shop, model, s.now)
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openRevisit(t)
			byDays := s.lapsedCustomers(s.a, 3)
			s.emitRevisitEvent()
			model, runner := tc.setup(s)
			runOnce(t, s.Shop, s.now, runner.Run)
			s.requireListDone()
			if model.Calls() != tc.calls {
				t.Fatalf("model calls = %d, want %d", model.Calls(), tc.calls)
			}
			for _, customer := range byDays {
				if script := s.script(customer); !strings.Contains(script, "好久没见您了") {
					t.Fatalf("script = %q, want the fixed one", script)
				}
			}
		})
	}
}

// 写完清单、事件还没标完成就出错：重跑不会给同一位再分一次，也不会超上限。
func TestRevisitRunRetryDoesNotAssignAgain(t *testing.T) {
	s := openRevisit(t)
	s.lapsedCustomers(s.a, 5)
	s.emitRevisitEvent()
	run := newRunner(s.Shop, goodScripts()).Run
	runOnce(t, s.Shop, s.now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		if _, err := run(ctx, in); err != nil {
			return storeai.RunResult{}, err
		}
		return storeai.RunResult{}, errors.New("提交后崩溃")
	})
	runOnce(t, s.Shop, s.now.Add(10*time.Minute), run)
	s.requireListDone()
	if s.assigned(s.a) != 3 {
		t.Fatalf("assigned = %d, want 3", s.assigned(s.a))
	}
}

// 一家门店出清单，别的门店的候选顾客一位也不动。
func TestRevisitRunLeavesOtherStoresAlone(t *testing.T) {
	s, other := openRevisit(t), openRevisit(t)
	foreign := other.customer("别店顾客", "13800000001")
	other.visit(foreign, other.a, 70)
	s.visit(s.customer("本店顾客", "13800000001"), s.a, 70)
	model := goodScripts()
	s.runList(model)
	if s.assigned(s.a) != 1 || other.rows(foreign) != 0 || model.Calls() != 1 {
		t.Fatalf("assigned = %d, other store rows = %d, model calls = %d", s.assigned(s.a), other.rows(foreign), model.Calls())
	}
}

// 写入前在锁里再查一遍：这些拒绝只有候选取出后情况变了才碰得到，直接调写入来断言。
func TestRevisitAssignRejects(t *testing.T) {
	s := openRevisit(t)
	_, otherStaff, otherCustomer := s.seedOtherStoreCustomer()
	customer := s.customer("张先生", "13800000001")
	cooled := s.customer("冷却顾客", "13800000002")
	s.insertRevisit(10, s.b, cooled, "done")
	for i := range 3 {
		s.insertRevisit(0, s.b, s.customer("满额顾客", "1390000000"+itoa(i)), "open")
	}
	extra := s.customer("第四位", "13800000009")
	gone, _ := s.Hire("离职员工", "009", "gone", s.Role("发型师"))
	s.Call(t, s.Owner, "deactivate_staff", map[string]any{"staff_id": gone}, 200)
	for _, tc := range []struct {
		name            string
		staff, customer uuid.UUID
		reason          string
	}{
		{"missing ids", uuid.Nil, customer, "员工不是本店在职员工"},
		{"other store staff", otherStaff, customer, "员工不是本店在职员工"},
		{"resigned staff", gone, customer, "员工不是本店在职员工"},
		{"other store customer", s.a, otherCustomer, "顾客不在本店"},
		{"cooldown", s.a, cooled, "这位顾客近期已列进回访清单，冷却期内不再列"},
		{"staff limit", s.b, extra, "这位员工今天的回访清单已满"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := s.rows(tc.customer)
			err := storeai.AssignRevisitForTest(t.Context(), s.Pool, s.Res.TenantID, s.Res.StoreID, s.now,
				storeai.RevisitCandidate{StaffID: tc.staff, CustomerID: tc.customer, Reason: storeai.RevisitReasonLapsed}, goodScript)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("assign = %v, want %q", err, tc.reason)
			}
			if after := s.rows(tc.customer); after != before {
				t.Fatalf("rejected assign wrote a row: %d -> %d", before, after)
			}
		})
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
	ownCount := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_revisits", "")
	otherCount := dbtest.Count(t, s.Pool, tenantB, "ai_revisits", "")
	if ownCount != 0 || otherCount != 1 {
		t.Fatalf("visible rows: own tenant %d, other tenant %d", ownCount, otherCount)
	}
}

func TestRevisitListsQueryCountIsConstant(t *testing.T) {
	s := openRevisit(t)
	s.setSetting(settings.KeyAIRevisitPerStaff, 20)
	app, counter := optest.CountingApp(t, s.Pool)
	app.SetNow(s.now)
	owner, mineCaller := s.MustCaller(s.Owner), s.MustCaller(s.aToken)
	measure := func() (int64, int64) {
		counter.Reset()
		cands := app.HTTP(t, &owner, "list_revisit_candidates", map[string]any{})
		candCount := counter.Count()
		counter.Reset()
		mine := app.HTTP(t, &mineCaller, "list_my_revisits", map[string]any{})
		if cands.Status != 200 || mine.Status != 200 {
			t.Fatalf("status %d %d", cands.Status, mine.Status)
		}
		return candCount, counter.Count()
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
			expectTenantSQLError(t, s.Shop, tc.code, tc.sql, tc.args...)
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

// 门店运行看全店候选：负责人是谁都分，不按员工收窄；没有负责人的给最近服务的员工。
func TestRevisitRunCoversWholeStore(t *testing.T) {
	s := openRevisit(t)
	customers := []uuid.UUID{s.customer("阿峰负责", "13800000001"), s.customer("小李负责", "13800000002"), s.customer("没有负责人", "13800000003")}
	for _, c := range customers {
		s.visit(c, s.a, 70)
	}
	s.responsible(s.a, customers[0])
	s.responsible(s.b, customers[1])
	s.runList(goodScripts())
	for _, c := range customers {
		if s.rows(c) != 1 {
			t.Fatalf("store run must assign every candidate, missing %s", c)
		}
	}
}

// 回访清单事件混进通用门店运行时报错重试，不能悄悄标成办完。
func TestStoreRunRefusesMixedRevisitEvents(t *testing.T) {
	s := openRevisit(t)
	s.emitRevisitEvent()
	inbox := storeInbox(t, s.Shop)
	emitEvent(t, s.Shop, inbox, s.now, eventForModel, source("other"), storeai.Subject{}, "{}")
	model := &scriptedModel{}
	_, err := newRunner(s.Shop, model).Run(t.Context(), storeai.RunInput{
		TenantID: s.Res.TenantID, StoreID: s.Res.StoreID, Inbox: inbox, Events: allEvents(t, s.Shop, inbox.ID), Now: s.now,
		Tx: func(ctx context.Context, fn func(*dbgen.Queries) error) error {
			return db.InTenant(ctx, s.Pool, s.Res.TenantID, fn)
		},
	})
	if err == nil || !strings.Contains(err.Error(), "must run separately") || model.calls != 0 {
		t.Fatalf("err = %v, model calls = %d", err, model.calls)
	}
}
