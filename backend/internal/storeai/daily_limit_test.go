package storeai_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 每日上限测试：模型单价 10 元/百万 token，所以输入 100 万 token 的一次调用花 10 元。
const (
	limitModelName  = "limit-model"
	limitReason     = "撞上运行上限：今天的 AI 额度用完了（上限 10 元）"
	limitChatAnswer = "今天的 AI 额度用完了，明天再试或请老板在设置里调高上限。"
)

// namedModel 给假模型一个名字，限制器按名字查单价。
type namedModel struct{ ai.Model }

func (namedModel) ModelName() string { return limitModelName }

// countingModel 数被调用的次数，回答一个无害的 JSON（分类器、记忆都能读）。
type countingModel struct {
	mu    sync.Mutex
	calls int
}

func (m *countingModel) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	return ai.Message{Role: ai.RoleAssistant, Content: `{"decision":"allow","done":true}`}, nil
}

func (m *countingModel) Calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func limitPrices(t *testing.T) aiusage.Prices {
	t.Helper()
	prices, err := aiusage.ParsePrices(limitModelName + "=10,0,10")
	if err != nil {
		t.Fatal(err)
	}
	return prices
}

// limitedRunner 返回带每日上限检查的运行器；limiter 的时钟固定在 now。
func limitedRunner(t *testing.T, shop *optest.Shop, model ai.Model, now time.Time) *storeai.Runner {
	t.Helper()
	runner := newRunner(shop, namedModel{model})
	runner.Limit = aiusage.NewLimiter(limitPrices(t), func() time.Time { return now })
	return runner
}

func setDailyLimit(t *testing.T, shop *optest.Shop, yuan int) {
	t.Helper()
	shop.SetNow(at("2026-11-27", 9, 0))
	shop.Call(t, shop.Owner, "change_setting", map[string]any{"key": "ai_daily_cost_limit_yuan", "value": yuan, "effective_from": "2026-11-27"}, 200)
}

// spendToday 在库里记一笔 yuan 元的调用（limitModelName 的单价）。
func spendToday(t *testing.T, shop *optest.Shop, calledAt time.Time, yuan int64) {
	t.Helper()
	input := yuan * 100_000
	call := ai.ModelCall{
		TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, Model: limitModelName, RunKind: ai.RunKindChat,
		CalledAt: calledAt, OK: true, Usage: &ai.Usage{InputTokens: &input},
	}
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		return aiusage.Insert(context.Background(), q, call)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func quotaRows(t *testing.T, shop *optest.Shop, recipient uuid.UUID) []dbgen.AiOutbox {
	t.Helper()
	var rows []dbgen.AiOutbox
	for _, row := range outboxRows(t, shop, recipient) {
		if row.SubjectKind == storeai.SubjectAIQuota {
			rows = append(rows, row)
		}
	}
	return rows
}

func requireOnlyQuotaReminders(t *testing.T, shop *optest.Shop, want int) {
	t.Helper()
	rows := quotaRows(t, shop, shop.Res.OwnerID)
	if len(rows) != want {
		t.Fatalf("quota reminders = %d, want %d", len(rows), want)
	}
	if want > 0 {
		if body := "AI 今天的额度用完了（上限 10 元）：后台运行已暂停、员工对话暂时不能用，新的营业日自动恢复。要现在继续用，请在设置里调高「AI 每天最多花多少钱」。"; rows[0].Body != body || rows[0].Tier != "now" {
			t.Fatalf("reminder = %q (%s)", rows[0].Body, rows[0].Tier)
		}
	}
	if rows := failureRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("a quota stop must not also send per-event failure reminders: %v", rows)
	}
}

// emitRedemptionEvent 给门店收件箱放一个核销事件，返回它的编号。
func emitRedemptionEvent(t *testing.T, shop *optest.Shop, now time.Time) uuid.UUID {
	t.Helper()
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_redeemed:"+id.String(), id, "{}")
	return id
}

func requireHandedBack(t *testing.T, shop *optest.Shop) {
	t.Helper()
	events := allEvents(t, shop, storeInbox(t, shop).ID)
	if len(events) != 1 || events[0].Status != "failed" || events[0].Attempts != 1 {
		t.Fatalf("events = %+v", events)
	}
	if events[0].LastError == nil || *events[0].LastError != limitReason {
		t.Fatalf("last_error = %v, want %q", events[0].LastError, limitReason)
	}
}

func TestDailyLimitUnderTheLimitRunsNormally(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	setDailyLimit(t, shop, 10)
	spendToday(t, shop, now.Add(-time.Hour), 5)
	emitRedemptionEvent(t, shop, now)
	model := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	runOnce(t, shop, now, limitedRunner(t, shop, model, now).Run)
	if model.calls != 1 {
		t.Fatalf("model calls = %d, want 1 under the limit", model.calls)
	}
	if events := allEvents(t, shop, storeInbox(t, shop).ID); len(events) != 1 || events[0].Status != "done" {
		t.Fatalf("events = %+v", events)
	}
	requireOnlyQuotaReminders(t, shop, 0)
}

func TestDailyLimitStopsABackgroundRunBeforeTheModel(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	setDailyLimit(t, shop, 10)
	spendToday(t, shop, now.Add(-time.Hour), 10)
	emitRedemptionEvent(t, shop, now)
	model := &scriptedModel{turns: []ai.Message{finalTurn("不该调到")}}
	sub := &countingModel{}
	runner := limitedRunner(t, shop, model, now)
	runner.Classifier = func() ai.Model { return namedModel{sub} }
	runOnce(t, shop, now, runner.Run)
	// 之后再怎么跑也不重试。
	runOnce(t, shop, now.Add(5*time.Minute), runner.Run)
	if model.calls != 0 || sub.Calls() != 0 {
		t.Fatalf("model calls = main %d, classifier %d, want none at the limit", model.calls, sub.Calls())
	}
	requireHandedBack(t, shop)
	requireOnlyQuotaReminders(t, shop, 1)
}

// 记账后已用量立刻增加：一次花满上限的调用之后，同一个运行里的下一次模型调用已经被拦。
func TestDailyLimitCountsTheCallJustMade(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	setDailyLimit(t, shop, 10)
	emitRedemptionEvent(t, shop, now)
	model := &scriptedModel{turns: []ai.Message{
		withUsage(toolTurn("get_redemption", map[string]any{"key": "missing"}), 1_000_000, 0, 0),
		finalTurn("不该调到"),
	}}
	runOnce(t, shop, now, limitedRunner(t, shop, model, now).Run)
	if model.calls != 1 {
		t.Fatalf("model calls = %d, want 1: the second call is past the limit", model.calls)
	}
	requireHandedBack(t, shop)
	requireOnlyQuotaReminders(t, shop, 1)
}

func TestDailyLimitStopsAConversationWithoutCallingTheModel(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("不该调到")}}
	shop, now, staffID, token := chatShop(t, model)
	setDailyLimit(t, shop, 10)
	spendToday(t, shop, now.Add(-time.Hour), 10)
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	runOnce(t, shop, now, limitedRunner(t, shop, model, now).Run)
	if model.calls != 0 {
		t.Fatalf("model calls = %d, want 0 at the limit", model.calls)
	}
	conversation := getConversation(t, shop, token, conversationID)
	if !sameStrings(messageSummary(conversation), []string{"user:查一下", "assistant!:" + limitChatAnswer}) || conversation["pending"] != false {
		t.Fatalf("conversation = %v", conversation)
	}
	if events := staffEvents(t, shop, staffID); len(events) != 1 || events[0].Status != "failed" || events[0].Attempts != 1 {
		t.Fatalf("events = %+v", events)
	}
	requireOnlyQuotaReminders(t, shop, 1)
	if rows := outboxRows(t, shop, staffID); len(rows) != 0 {
		t.Fatalf("the staff member must not get the owner's reminder: %+v", rows)
	}
}

// 提醒一天一次：同一营业日撞两次只一条；新建限制器（模拟重启）也不重发；下一个营业日再发一条。
func TestDailyLimitRemindsTheOwnerOncePerBusinessDay(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	setDailyLimit(t, shop, 10)
	spendToday(t, shop, now.Add(-time.Hour), 10)
	inbox := storeInbox(t, shop)
	model := &scriptedModel{}

	emitRedemptionEvent(t, shop, now)
	runOnce(t, shop, now, limitedRunner(t, shop, model, now).Run)
	requireOnlyQuotaReminders(t, shop, 1)

	later := now.Add(2 * time.Hour)
	emitRedemptionEvent(t, shop, later)
	runOnce(t, shop, later, limitedRunner(t, shop, model, later).Run) // 新的运行器和限制器：进程重启
	requireOnlyQuotaReminders(t, shop, 1)

	if events := allEvents(t, shop, inbox.ID); len(events) != 2 || events[1].Status != "failed" {
		t.Fatalf("events = %+v", events)
	}
	if model.calls != 0 {
		t.Fatalf("model calls = %d", model.calls)
	}

	// 下一个营业日花满了，再撞一次：新的一天，再发一条。
	next := at("2026-11-28", 10, 0)
	spendToday(t, shop, next.Add(-time.Hour), 10)
	emitRedemptionEvent(t, shop, next)
	runOnce(t, shop, next, limitedRunner(t, shop, model, next).Run)
	if rows := quotaRows(t, shop, shop.Res.OwnerID); len(rows) != 2 {
		t.Fatalf("quota reminders = %d, want one per business day", len(rows))
	}
}

func TestDailyLimitZeroMeansUnlimited(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	setDailyLimit(t, shop, 0)
	spendToday(t, shop, now.Add(-time.Hour), 100000)
	emitRedemptionEvent(t, shop, now)
	model := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	runOnce(t, shop, now, limitedRunner(t, shop, model, now).Run)
	if model.calls != 1 {
		t.Fatalf("model calls = %d, want 1 with no limit", model.calls)
	}
	requireOnlyQuotaReminders(t, shop, 0)
}

// 跨营业日重新计：昨天花满的钱不算今天，今天照常调模型。
func TestDailyLimitStartsOverOnTheNextBusinessDay(t *testing.T) {
	shop := open(t)
	day1 := at("2026-11-27", 10, 0)
	setDailyLimit(t, shop, 10)
	spendToday(t, shop, day1, 10)
	emitRedemptionEvent(t, shop, day1)
	model := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	runner := limitedRunner(t, shop, model, day1)
	runOnce(t, shop, day1, runner.Run)
	if model.calls != 0 {
		t.Fatalf("model calls = %d on the day the limit was hit", model.calls)
	}
	day2 := at("2026-11-28", 10, 0)
	emitRedemptionEvent(t, shop, day2)
	runner = limitedRunner(t, shop, model, day2)
	runOnce(t, shop, day2, runner.Run)
	if model.calls != 1 {
		t.Fatalf("model calls = %d, want 1: the next business day counts from zero", model.calls)
	}
}

// 子运行（delegate）、分类器同款模型、记忆整理都走分类器那条取模型的路，到上限也不调。
func TestDailyLimitGatesTheClassifierModelPaths(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fallback bool // 没配分类器：取主模型
	}{{"classifier configured", false}, {"classifier falls back to the main model", true}} {
		t.Run(tc.name, func(t *testing.T) {
			shop := open(t)
			now := at("2026-11-27", 10, 0)
			setDailyLimit(t, shop, 10)
			// 单次运行预算关掉：这里要测的是每日上限拦子运行，不是运行预算先让门店 AI 收尾。
			setRunSetting(t, shop, "ai_budget_store_run_cents", 0)
			emitRedemptionEvent(t, shop, now)
			// 主模型第一轮花满上限并让它派一个子运行；子运行（和记忆）再调模型就该被拦。
			main := &scriptedModel{turns: []ai.Message{withUsage(delegateTurn("查一下"), 1_000_000, 0, 0), finalTurn("不该调到")}}
			sub := &countingModel{}
			runner := limitedRunner(t, shop, main, now)
			if tc.fallback {
				runner.Classifier = nil
				runner.Model = func() ai.Model { return namedModel{&mixedModel{main: main, other: sub}} }
			} else {
				runner.Classifier = func() ai.Model { return namedModel{sub} }
			}
			runOnce(t, shop, now, runner.Run)
			if sub.Calls() != 0 {
				t.Fatalf("the sub-run / memory model was called %d times past the limit", sub.Calls())
			}
			if main.calls != 1 {
				t.Fatalf("the main script was consumed %d times, want 1 (the sub-run must not reach the model)", main.calls)
			}
			requireOnlyQuotaReminders(t, shop, 1)
		})
	}
}

// mixedModel 带工具的调用走主脚本，不带工具的（记忆、子运行里无工具的调用）算到 other。
type mixedModel struct {
	main  *scriptedModel
	other *countingModel
}

func (m *mixedModel) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	if len(tools) == 0 {
		return m.other.Chat(ctx, messages, tools)
	}
	return m.main.Chat(ctx, messages, tools)
}

// 员工对话里的 delegate 子运行也取分类器同款模型：主模型花满上限后，子运行不调模型。
func TestDailyLimitGatesAConversationDelegate(t *testing.T) {
	main := &scriptedModel{turns: []ai.Message{withUsage(delegateTurn("查一下"), 1_000_000, 0, 0), finalTurn("不该调到")}}
	shop, now, _, token := chatShop(t, main)
	setDailyLimit(t, shop, 10)
	// 单次回答预算关掉：这里要测的是每日上限拦子运行，不是回答预算先让对话收尾。
	setRunSetting(t, shop, "ai_budget_conversation_cents", 0)
	conversationID, _ := mustSend(t, shop, token, "帮我查一下", nil)
	sub := &countingModel{}
	runner := limitedRunner(t, shop, main, now)
	runner.Classifier = func() ai.Model { return namedModel{sub} }
	runOnce(t, shop, now, runner.Run)
	if main.calls != 1 || sub.Calls() != 0 {
		t.Fatalf("model calls = main %d, sub-run %d, want 1 and 0", main.calls, sub.Calls())
	}
	conversation := getConversation(t, shop, token, conversationID)
	if got := messageSummary(conversation); got[len(got)-1] != "assistant!:"+limitChatAnswer {
		t.Fatalf("conversation = %v", got)
	}
}

// 分类器检查（remind_me）也过上限：主模型花满后，分类器不再被调。
func TestDailyLimitGatesTheToolClassifier(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	setDailyLimit(t, shop, 10)
	subject := insertCouponRedemption(t, shop, now)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}})
	main := &scriptedModel{turns: []ai.Message{
		withUsage(toolTurn("remind_me", map[string]any{"tier": "now", "subject_kind": storeai.SubjectCouponRedemption, "subject_id": subject, "body": "这张券还没关联单据"}), 1_000_000, 0, 0),
		finalTurn("不该调到"),
	}}
	classifier := &countingClassifier{}
	runner := limitedRunner(t, shop, main, now)
	runner.Classifier = func() ai.Model { return namedModel{classifier} }
	runOnce(t, shop, now, runner.Run)
	if classifier.Count() != 0 || main.calls != 1 {
		t.Fatalf("model calls = classifier %d, main %d, want 0 and 1 past the limit", classifier.Count(), main.calls)
	}
	if rows := outboxRows(t, shop, staff); len(rows) != 0 {
		t.Fatalf("a reminder went out without the classifier check: %+v", rows)
	}
}

// 记忆的召回也过上限：额度用完后，记忆模型不被调（召回退回关键词，不影响运行本身的失败处理）。
func TestDailyLimitGatesTheMemoryModel(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("不该调到")}}
	shop, now, staffID, token := chatShop(t, model)
	setDailyLimit(t, shop, 10)
	spendToday(t, shop, now.Add(-time.Hour), 10)
	seedNotes(t, shop, staffInbox(t, shop, staffID).ID, map[string]string{"cash": "收银抹零到十位"})
	seedFiller(t, shop, staffInbox(t, shop, staffID).ID) // 笔记超过召回字节上限，才会真去调模型挑选
	mc := &memoryClassifier{recall: picks("notes/cash.md")}
	runner := memoryRunner(shop, model, mc)
	runner.Limit = aiusage.NewLimiter(limitPrices(t), func() time.Time { return now })
	askOnce(t, shop, now, token, runner.Run, "收银怎么算")
	if model.calls != 0 || mc.calls["recall"] != 0 {
		t.Fatalf("model calls = main %d, recall %d, want none at the limit", model.calls, mc.calls["recall"])
	}
}

// 收尾核对撞上额度：运行已经 finish，核对模型再被拦，说明写额度用完、不是「核对没通过」，老板收到一条额度提醒。
func TestDailyLimitHandsBackWhenTheVerifierHitsTheLimit(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	setDailyLimit(t, shop, 10)
	emitRedemptionEvent(t, shop, now)
	main := &scriptedModel{turns: []ai.Message{withUsage(finishClosed("f1"), 1_000_000, 0, 0), finalTurn("不该调到")}}
	verifier := &verifierModel{replies: []verifyReply{verdict(true, "")}}
	runner := limitedRunner(t, shop, main, now)
	runner.Classifier = func() ai.Model { return namedModel{verifier} }
	runOnce(t, shop, now, runner.Run)
	if main.calls != 1 || verifier.calls() != 0 {
		t.Fatalf("model calls = main %d, verifier %d, want 1 and 0", main.calls, verifier.calls())
	}
	requireHandedBack(t, shop)
	requireOnlyQuotaReminders(t, shop, 1)
}

// 两个事务同时撞上额度：提醒按对象加咨询锁判重，只写一条。
// 测试先自己持有那把锁，等两个事务都堵在锁上再放开，所以不靠时序碰运气；没加锁时两个事务不会堵住，等不到两个等待者，测试失败。
func TestDailyLimitQuotaReminderLocksTheSubject(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	day := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	subject := storeai.QuotaSubjectForTest(shop.Res.StoreID, day)
	lock := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	key := fmt.Sprintf("%s/ai_outbox/%s/%s", shop.Res.StoreID, subject.Kind, subject.ID)
	dbtest.Exec(t, lock, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", key)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			results <- db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
				return storeai.NotifyQuotaForTest(context.Background(), q, now, shop.Res.TenantID, shop.Res.StoreID, 10, day)
			})
		}()
	}
	waitLockWaiters(t, shop, 2)
	dbtest.Rollback(t, lock)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	requireOnlyQuotaReminders(t, shop, 1)
}
