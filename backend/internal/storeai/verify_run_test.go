package storeai_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

const verifierPromptStart = "你是门店 AI 的收尾核对员"

// verifyReply 是收尾核对模型的一次回复：reply 为空且 err 非空时模型出错，block 为真时一直等到 ctx 结束（超时）。
type verifyReply struct {
	reply string
	err   error
	block bool
	// truncated 让回复带上「被长度截断」标记。
	truncated bool
}

// verifierModel 是分类器位置上的假模型：核对请求（system 提示以核对员开头）按脚本依次回复并记下输入；
// 其余调用（记忆提取等）答一个无害的 JSON，不占脚本。
type verifierModel struct {
	mu      sync.Mutex
	replies []verifyReply
	inputs  []string
	// jsonMode 记下每次核对调用的 ctx 有没有开 JSON 模式。
	jsonMode []bool
}

func (m *verifierModel) Chat(ctx context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	if !strings.HasPrefix(messages[0].Content, verifierPromptStart) {
		return ai.Message{Role: ai.RoleAssistant, Content: `{"candidates":[]}`}, nil
	}
	m.mu.Lock()
	m.inputs = append(m.inputs, messages[len(messages)-1].Content)
	m.jsonMode = append(m.jsonMode, ai.JSONModeFrom(ctx))
	if len(m.inputs) > len(m.replies) {
		m.mu.Unlock()
		return ai.Message{}, errors.New("unexpected verification call")
	}
	next := m.replies[len(m.inputs)-1]
	m.mu.Unlock()
	if next.block {
		<-ctx.Done()
		return ai.Message{}, ctx.Err()
	}
	return ai.Message{Role: ai.RoleAssistant, Content: next.reply, Truncated: next.truncated}, next.err
}

func (m *verifierModel) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.inputs)
}

func verdict(done bool, reason string) verifyReply {
	if done {
		return verifyReply{reply: `{"done":true,"reason":""}`}
	}
	return verifyReply{reply: `{"done":false,"reason":"` + reason + `"}`}
}

func callTurn(id, name string, args map[string]any) ai.Message {
	turn := toolTurn(name, args)
	turn.ToolCalls[0].ID = id
	return turn
}

func planTurn(id string, items ...map[string]string) ai.Message {
	return callTurn(id, "plan_update", map[string]any{"items": items})
}

func planStep(step, status string) map[string]string {
	return map[string]string{"step": step, "status": status}
}

func finishClosed(id string) ai.Message {
	return callTurn(id, "finish", map[string]any{"status": "closed"})
}

// verifyStoreRun 给门店收件箱一个事件，让主模型照 turns 跑，核对模型照 replies 回复；返回收件箱和两个假模型。
func verifyStoreRun(t *testing.T, shop *optest.Shop, turns []ai.Message, replies ...verifyReply) (main *scriptedModel, verifier *verifierModel) {
	t.Helper()
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, "{}")
	main, verifier = &scriptedModel{turns: turns}, &verifierModel{replies: replies}
	runner := newRunner(shop, main)
	runner.Classifier = func() ai.Model { return verifier }
	runOnce(t, shop, now, runner.Run)
	return main, verifier
}

// classifierUsage 是一条 run_kind 为 classifier 的用量记录挂在哪个收件箱和会话下。
type classifierUsage struct{ InboxID, SessionID *uuid.UUID }

func classifierUsageRows(t *testing.T, shop *optest.Shop) []classifierUsage {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	rows, err := tx.Query(context.Background(), `SELECT inbox_id, session_id FROM ai_model_calls WHERE run_kind = 'classifier' ORDER BY called_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []classifierUsage
	for rows.Next() {
		var r classifierUsage
		if err := rows.Scan(&r.InboxID, &r.SessionID); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func lastUserMessage(messages []ai.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == ai.RoleUser {
			return messages[i].Content
		}
	}
	return ""
}

func TestStoreRunVerificationCatchesAMissedStepAndTheRunContinues(t *testing.T) {
	shop := open(t)
	main, verifier := verifyStoreRun(t, shop, []ai.Message{
		planTurn("p1", planStep("查券", "done"), planStep("通知员工", "pending")),
		finishClosed("f1"),
		callTurn("g1", "get_redemption", map[string]any{"key": "x"}),
		finishClosed("f2"),
	}, verdict(false, "还没通知员工"), verdict(true, ""))

	if main.calls != 4 || verifier.calls() != 2 {
		t.Fatalf("main calls = %d, verifier calls = %d", main.calls, verifier.calls())
	}
	if got := lastUserMessage(main.messages[2]); got != "收尾核对没通过：还没通知员工。办完后再 finish(closed)；办不了就 finish(waiting) 并写清在等什么。" {
		t.Fatalf("message after the first finish = %q", got)
	}
	inbox := storeInbox(t, shop)
	sessions := allSessions(t, shop, inbox.ID)
	if events := allEvents(t, shop, inbox.ID); events[0].Status != "done" || len(sessions) != 1 || sessions[0].Status != "closed" {
		t.Fatalf("events = %+v, sessions = %+v", events, sessions)
	}
	// 核对看得到计划清单和工具结果：第一次只有清单，第二次有补做的那次调用。
	if !strings.Contains(verifier.inputs[0], "- [pending] 通知员工") || !strings.Contains(verifier.inputs[1], "工具 get_redemption 参数 {\"key\":\"x\"} 结果：") {
		t.Fatalf("verification inputs:\n%s\n---\n%s", verifier.inputs[0], verifier.inputs[1])
	}
	// 用量记在 classifier 名下，挂在本运行的收件箱和会话。
	usage := classifierUsageRows(t, shop)
	if len(usage) != 2 {
		t.Fatalf("classifier usage rows = %+v", usage)
	}
	for _, row := range usage {
		if row.InboxID == nil || *row.InboxID != inbox.ID || row.SessionID == nil || *row.SessionID != sessions[0].ID {
			t.Fatalf("usage row = %+v, want inbox %s session %s", row, inbox.ID, sessions[0].ID)
		}
	}
}

func TestStoreRunVerificationGivesTheToolResultsNotTheModelsOwnWords(t *testing.T) {
	shop := open(t)
	claim := finishClosed("f1")
	claim.Content = "自述：所有事情都已经办完了"
	read := callTurn("g1", "get_redemption", map[string]any{"key": "missing"})
	read.Content = "自述：我查过这张券了"
	_, verifier := verifyStoreRun(t, shop, []ai.Message{read, claim}, verdict(true, ""))

	input := verifier.inputs[0]
	if !strings.Contains(input, "工具 get_redemption 参数 {\"key\":\"missing\"} 结果：") || !strings.Contains(input, "follow_up_due") {
		t.Fatalf("input lacks the tool result or the event:\n%s", input)
	}
	if strings.Contains(input, "自述") || strings.Contains(input, "办完了") {
		t.Fatalf("the model's own words reached the verifier:\n%s", input)
	}
}

func TestStoreRunVerificationRejectLimitHandsTheRunBackToAPerson(t *testing.T) {
	shop := open(t)
	main, verifier := verifyStoreRun(t, shop, []ai.Message{
		planTurn("p1", planStep("查券", "done"), planStep("通知员工", "pending")),
		finishClosed("f1"),
		callTurn("g1", "get_redemption", map[string]any{"key": "a"}),
		finishClosed("f2"),
		callTurn("g2", "get_redemption", map[string]any{"key": "b"}),
		finishClosed("f3"),
	}, verdict(false, "缺通知"), verdict(false, "仍缺通知"), verdict(false, "还是缺通知"))

	// 前两次被打回，第 3 次核对仍没通过：不再打回，事件失败、不重试，状态不是 closed。
	if main.calls != 6 || verifier.calls() != 3 {
		t.Fatalf("main calls = %d, verifier calls = %d", main.calls, verifier.calls())
	}
	inbox := storeInbox(t, shop)
	events, sessions := allEvents(t, shop, inbox.ID), allSessions(t, shop, inbox.ID)
	want := "收尾核对没通过：还是缺通知；未完成：通知员工"
	if events[0].Status != "failed" || events[0].Attempts != 1 || events[0].LastError == nil || !strings.Contains(*events[0].LastError, want) {
		t.Fatalf("event = %+v", events[0])
	}
	if sessions[0].Status == "closed" {
		t.Fatalf("session = %+v, must not be closed", sessions[0])
	}
	if bodies := failureRows(t, shop, shop.Res.OwnerID); len(bodies) != 1 || !strings.Contains(bodies[0], want) {
		t.Fatalf("owner reminders = %v", bodies)
	}
	rejections := 0
	for _, message := range sessionMessages(t, sessions[0].Messages) {
		if message.Role == ai.RoleUser && strings.HasPrefix(message.Content, "收尾核对没通过：") {
			rejections++
		}
	}
	if rejections != 2 {
		t.Fatalf("rejections in the session = %d, want 2", rejections)
	}
}

// unknownVerdicts 是核对没法判断的几种回复，各配它在失败文字里的原因。
var unknownVerdicts = []struct {
	name, cause string
	reply       verifyReply
}{
	{"模型出错", "模型出错", verifyReply{err: errors.New("上游 500")}},
	{"回复不是 JSON", "回复解析不出来", verifyReply{reply: "办完了"}},
	{"回复里没有 done", "回复解析不出来", verifyReply{reply: `{"reason":"缺通知"}`}},
	// JSON 模式下严格解析：前置解释、代码围栏、被截断的回复都不采用，当作解析不出来。
	{"回复前有解释", "回复解析不出来", verifyReply{reply: "看过了，办完了。\n" + `{"done":true,"reason":""}`}},
	{"回复带代码围栏", "回复解析不出来", verifyReply{reply: "```json\n" + `{"done":true,"reason":""}` + "\n```"}},
	{"回复被截断", "回复解析不出来", verifyReply{reply: `{"done":true,"reason":""}`, truncated: true}},
	{"超时", "超时", verifyReply{block: true}},
}

func shortenVerifyTimeout(t *testing.T) {
	t.Helper()
	original := storeai.VerifyTimeout
	storeai.VerifyTimeout = 50 * time.Millisecond
	t.Cleanup(func() { storeai.VerifyTimeout = original })
	// 去掉核对期限时，阻塞的假模型要等到运行期限才会停：缩短它，变异时测试只失败而不是挂几分钟。
	shortenRunTimeout(t, 10*time.Second)
}

func TestVerifyTimeoutIsNinetySeconds(t *testing.T) {
	if storeai.VerifyTimeout != 90*time.Second {
		t.Fatalf("VerifyTimeout = %v", storeai.VerifyTimeout)
	}
}

func TestStoreRunVerificationRetriesOnceWhenItCannotJudgeAndTheSecondVerdictCounts(t *testing.T) {
	shortenVerifyTimeout(t)
	for _, first := range unknownVerdicts {
		t.Run(first.name+"后办完", func(t *testing.T) {
			shop := open(t)
			main, verifier := verifyStoreRun(t, shop, []ai.Message{finishClosed("f1")}, first.reply, verdict(true, ""))

			if main.calls != 1 || verifier.calls() != 2 {
				t.Fatalf("main calls = %d, verifier calls = %d", main.calls, verifier.calls())
			}
			inbox := storeInbox(t, shop)
			events, sessions := allEvents(t, shop, inbox.ID), allSessions(t, shop, inbox.ID)
			if events[0].Status != "done" || events[0].Attempts != 1 || len(sessions) != 1 || sessions[0].Status != "closed" {
				t.Fatalf("events = %+v, sessions = %+v", events, sessions)
			}
			if rows := failureRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
				t.Fatalf("owner reminders = %v", rows)
			}
		})
	}
}

func TestStoreRunVerificationSecondVerdictNotDoneRejectsTheFinish(t *testing.T) {
	shortenVerifyTimeout(t)
	for _, first := range unknownVerdicts {
		t.Run(first.name+"后打回", func(t *testing.T) {
			shop := open(t)
			main, verifier := verifyStoreRun(t, shop, []ai.Message{
				planTurn("p1", planStep("查券", "done"), planStep("通知员工", "pending")),
				finishClosed("f1"),
				callTurn("g1", "get_redemption", map[string]any{"key": "x"}),
				finishClosed("f2"),
			}, first.reply, verdict(false, "还没通知员工"), verdict(true, ""))

			if main.calls != 4 || verifier.calls() != 3 {
				t.Fatalf("main calls = %d, verifier calls = %d", main.calls, verifier.calls())
			}
			if got := lastUserMessage(main.messages[2]); got != "收尾核对没通过：还没通知员工。办完后再 finish(closed)；办不了就 finish(waiting) 并写清在等什么。" {
				t.Fatalf("message after the first finish = %q", got)
			}
			if events := allEvents(t, shop, storeInbox(t, shop).ID); events[0].Status != "done" {
				t.Fatalf("events = %+v", events)
			}
		})
	}
}

func TestStoreRunVerificationUnknownTwiceQueuesARetryWithoutAlerting(t *testing.T) {
	shortenVerifyTimeout(t)
	for _, first := range unknownVerdicts {
		t.Run(first.name, func(t *testing.T) {
			shop := open(t)
			// 第二次也没法判断（原因取第二次的）：这里第二次一律用模型出错。
			main, verifier := verifyStoreRun(t, shop, []ai.Message{finishClosed("f1")}, first.reply, verifyReply{err: errors.New("上游 500")})

			if main.calls != 1 || verifier.calls() != 2 {
				t.Fatalf("main calls = %d, verifier calls = %d", main.calls, verifier.calls())
			}
			inbox := storeInbox(t, shop)
			events := allEvents(t, shop, inbox.ID)
			if events[0].Status == "failed" || events[0].Attempts != 1 || events[0].LastError == nil ||
				*events[0].LastError != "收尾核对暂时没法判断：模型出错" || strings.Contains(*events[0].LastError, "撞上运行上限") {
				t.Fatalf("event = %+v", events[0])
			}
			if rows := failureRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
				t.Fatalf("owner reminders = %v", rows)
			}
			if sessions := allSessions(t, shop, inbox.ID); len(sessions) != 1 || sessions[0].Status == "closed" {
				t.Fatalf("sessions = %+v", sessions)
			}
		})
	}
}

func TestStoreRunVerificationUnknownTwiceNamesTheCause(t *testing.T) {
	shortenVerifyTimeout(t)
	for _, c := range unknownVerdicts {
		t.Run(c.name, func(t *testing.T) {
			shop := open(t)
			verifyStoreRun(t, shop, []ai.Message{finishClosed("f1")}, c.reply, c.reply)
			events := allEvents(t, shop, storeInbox(t, shop).ID)
			if events[0].LastError == nil || *events[0].LastError != "收尾核对暂时没法判断："+c.cause {
				t.Fatalf("event = %+v, want cause %s", events[0], c.cause)
			}
		})
	}
}

func TestStoreRunVerificationUnknownOnTheLastAttemptFailsAndAlertsWithTheNewText(t *testing.T) {
	shop := open(t)
	t0 := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, t0)
	emitCouponEventForTest(t, shop, t0, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, "{}")
	broken := verifyReply{err: errors.New("上游 500")}
	main := &scriptedModel{turns: []ai.Message{finishClosed("f1"), finishClosed("f2"), finishClosed("f3")}}
	verifier := &verifierModel{replies: []verifyReply{broken, broken, broken, broken, broken, broken}}
	runner := newRunner(shop, main)
	runner.Classifier = func() ai.Model { return verifier }

	runOnce(t, shop, t0, runner.Run)
	runOnce(t, shop, t0.Add(2*time.Minute), runner.Run)
	inbox := storeInbox(t, shop)
	if events := allEvents(t, shop, inbox.ID); events[0].Status == "failed" || events[0].Attempts != 2 {
		t.Fatalf("event after two attempts = %+v", events[0])
	}
	if rows := failureRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("alerted before the retry limit: %v", rows)
	}
	runOnce(t, shop, t0.Add(5*time.Minute), runner.Run)

	want := "收尾核对暂时没法判断：模型出错"
	events := allEvents(t, shop, inbox.ID)
	if events[0].Status != "failed" || events[0].Attempts != 3 || events[0].LastError == nil || *events[0].LastError != want {
		t.Fatalf("event = %+v", events[0])
	}
	rows := failureRows(t, shop, shop.Res.OwnerID)
	if len(rows) != 1 || !strings.Contains(rows[0], "原因："+want) || strings.Contains(rows[0], "撞上运行上限") {
		t.Fatalf("owner reminders = %v", rows)
	}
}

func TestStoreRunWaitingAndNoFinishAreNotVerified(t *testing.T) {
	for name, turns := range map[string][]ai.Message{
		"waiting":   {callTurn("f1", "finish", map[string]any{"status": "waiting", "waiting_for": "等老板回复"})},
		"不调 finish": {finalTurn("安静")},
	} {
		t.Run(name, func(t *testing.T) {
			_, verifier := verifyStoreRun(t, open(t), turns)
			if verifier.calls() != 0 {
				t.Fatalf("verifier calls = %d", verifier.calls())
			}
		})
	}
}

func TestDigestRunIsNotVerified(t *testing.T) {
	shop, now, inbox, _ := setupOwnerDailyDigest(t, 1)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	main, verifier := &scriptedModel{turns: []ai.Message{finishClosed("f1")}}, &verifierModel{}
	runner := newRunner(shop, main)
	runner.Classifier = func() ai.Model { return verifier }
	runOnce(t, shop, now, runner.Run)

	if main.calls != 1 || verifier.calls() != 0 || slices.Contains(main.toolNames(0), "plan_update") {
		t.Fatalf("main calls = %d, verifier calls = %d, tools = %v", main.calls, verifier.calls(), main.toolNames(0))
	}
	// 汇总照常办完：事件 done，不是因为没有核对模型而崩掉。
	if events := allEvents(t, shop, inbox.ID); len(events) != 1 || events[0].Status != "done" {
		t.Fatalf("events = %+v", events)
	}
}

func TestDigestRunCannotUsePlanUpdate(t *testing.T) {
	shop, now, inbox, _ := setupOwnerDailyDigest(t, 1)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	main := &scriptedModel{turns: []ai.Message{planTurn("p1", planStep("查券", "pending")), finishClosed("f1")}}
	runOnce(t, shop, now, newRunner(shop, main).Run)

	sent := main.messages[1]
	if last := sent[len(sent)-1]; last.Role != ai.RoleTool || !strings.Contains(last.Content, "工具不存在或不可用") {
		t.Fatalf("plan_update in a digest run: %+v", last)
	}
}

func TestStoreRunVerificationInFlightWhenTheRunDeadlineHitsIsATimeout(t *testing.T) {
	shop := open(t)
	shortenRunTimeout(t, time.Second)
	main, verifier := verifyStoreRun(t, shop, []ai.Message{finishClosed("f1")}, verifyReply{block: true})

	if main.calls != 1 || verifier.calls() != 1 {
		t.Fatalf("main calls = %d, verifier calls = %d", main.calls, verifier.calls())
	}
	inbox := storeInbox(t, shop)
	events, sessions := allEvents(t, shop, inbox.ID), allSessions(t, shop, inbox.ID)
	if events[0].Status != "failed" || events[0].Attempts != 1 || events[0].LastError == nil || !strings.Contains(*events[0].LastError, "运行超时，已中止") {
		t.Fatalf("event = %+v", events[0])
	}
	if sessions[0].Status == "closed" {
		t.Fatalf("session = %+v, must not be closed", sessions[0])
	}
}

func TestStoreRunStoppingAfterARejectHandsTheRunBack(t *testing.T) {
	shop := open(t)
	main, verifier := verifyStoreRun(t, shop, []ai.Message{
		planTurn("p1", planStep("查券", "done"), planStep("通知员工", "pending")),
		finishClosed("f1"),
		finalTurn("先这样"),
	}, verdict(false, "缺通知"))

	// 被打回后模型不再 finish、直接停下：不能当作办完。
	if main.calls != 3 || verifier.calls() != 1 {
		t.Fatalf("main calls = %d, verifier calls = %d", main.calls, verifier.calls())
	}
	inbox := storeInbox(t, shop)
	events, sessions := allEvents(t, shop, inbox.ID), allSessions(t, shop, inbox.ID)
	want := "收尾核对没通过：缺通知；未完成：通知员工"
	if events[0].Status != "failed" || events[0].Attempts != 1 || events[0].LastError == nil || !strings.Contains(*events[0].LastError, want) {
		t.Fatalf("event = %+v", events[0])
	}
	if sessions[0].Status == "closed" {
		t.Fatalf("session = %+v, must not be closed", sessions[0])
	}
}

func TestStoreRunVerificationComesBeforeQueuedInput(t *testing.T) {
	f := newFollowUpFixture(t)
	scripted := &scriptedModel{turns: []ai.Message{finishClosed("f1"), finishClosed("f2"), finishClosed("f3")}}
	model := beforeCall(scripted, func(call int) {
		if call == 0 {
			f.lateSameSubject(t)()
		}
	})
	verifier := &verifierModel{replies: []verifyReply{verdict(false, "缺通知"), verdict(true, ""), verdict(true, "")}}
	runner := newRunner(f.shop, model)
	runner.Classifier = func() ai.Model { return verifier }
	runOnce(t, f.shop, f.now, runner.Run)

	// 排队进来的新事件在核对通过之后才接进会话：第一次核对只看到第一条事件。
	if verifier.calls() < 1 || !strings.Contains(verifier.inputs[0], `"which":"first"`) || strings.Contains(verifier.inputs[0], `"which":"late"`) {
		t.Fatalf("first verification input:\n%v", verifier.inputs)
	}
	for _, event := range allEvents(t, f.shop, f.inbox.ID) {
		if event.Status != "done" {
			t.Fatalf("event %s: %s", event.SourceKey, event.Status)
		}
	}
}

func TestEmployeeRunIsVerifiedAtClosed(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}})
	main, verifier := &scriptedModel{turns: []ai.Message{finishClosed("f1"), finishClosed("f2")}}, &verifierModel{replies: []verifyReply{verdict(false, "没写提醒"), verdict(true, "")}}
	runner := newRunner(shop, main)
	runner.Classifier = func() ai.Model { return verifier }
	runOnce(t, shop, now, runner.Run)

	// 打回后模型原样再 finish 一次，不会被「同一调用连续重复」拦下。
	if main.calls != 2 || verifier.calls() != 2 {
		t.Fatalf("main calls = %d, verifier calls = %d", main.calls, verifier.calls())
	}
	if got := lastUserMessage(main.messages[1]); !strings.HasPrefix(got, "收尾核对没通过：没写提醒") {
		t.Fatalf("message after the first finish = %q", got)
	}
}

func TestPlanUpdateIsOnlyInStoreAndEmployeeRunsBeforeFinish(t *testing.T) {
	shop := open(t)
	store := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, "{}")
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}})
	employee := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	runOnce(t, shop, now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		model := ai.Model(store)
		if in.Inbox.StaffID != nil {
			model = employee
		}
		return newRunner(shop, model).Run(ctx, in)
	})

	for name, model := range map[string]*scriptedModel{"门店运行": store, "员工运行": employee} {
		tools := model.toolNames(0)
		plan, finish := slices.Index(tools, "plan_update"), slices.Index(tools, "finish")
		if plan < 0 || finish != plan+1 {
			t.Fatalf("%s tools = %v, want plan_update right before finish", name, tools)
		}
	}
}

func TestRunPromptsTellTheModelToPlanMultiStepWork(t *testing.T) {
	const sentence = "要分几步办的事，或一次来了几件事要逐件办，先用 plan_update 列出步骤，边做边更新；只有一件事、一步就能办完的不用列。"
	for name, prompt := range map[string]string{"门店运行": storeai.StoreRunFixedPrompt, "员工运行": storeai.EmployeeRunFixedPrompt} {
		if !strings.Contains(prompt, sentence) {
			t.Fatalf("%s fixed prompt lacks the plan_update guidance", name)
		}
	}
}

func TestStoreRunPromptTellsWhenToDelegateAndWhatToKeep(t *testing.T) {
	for _, want := range []string{
		"要翻多条记录、对账、追来龙去脉的事，派 delegate 子运行去查，只拿回一句结论",
		"一两次查询就能判断的自己查",
		"只留发生了什么、决定了什么、交给了谁",
	} {
		if !strings.Contains(storeai.StoreRunFixedPrompt, want) {
			t.Fatalf("store run fixed prompt lacks %q", want)
		}
	}
}

func TestStoreRunRemindsAboutAStalePlanOnceEveryThreeRounds(t *testing.T) {
	f := newLimitFixture(t)
	// 这里连查 9 次：调高「子运行提醒的直接查询次数」，免得那条提醒占掉计划提醒的轮次。
	setRunSetting(t, f.shop, "ai_delegate_hint_reads", 50)
	turns := []ai.Message{planTurn("p1", planStep("查券", "in_progress"))}
	for _, key := range []string{"a", "b", "c", "d", "e", "f"} {
		turns = append(turns, countTurn(`{"key":"`+key+`"}`))
	}
	model := &scriptedModel{turns: append(turns, planTurn("p2", planStep("查券", "done")), countTurn(`{"key":"g"}`), countTurn(`{"key":"h"}`), countTurn(`{"key":"i"}`), finalTurn("好"))}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)

	// 第 1 次调用是清单，之后三轮没更新，第 5 次调用前提醒；再三轮，第 8 次调用前再提醒；
	// 第 8 次调用把清单更新成全 done，之后不再提醒。每次调用发出的消息里有几条提醒：
	for call, want := range []int{0, 0, 0, 0, 1, 1, 1, 2, 2, 2, 2, 2} {
		got := 0
		for _, message := range model.messages[call] {
			if message.Role == ai.RoleUser && message.Content == "【提醒】计划清单已 3 轮没更新：做完的步骤标 done，正在做的标 in_progress。" {
				got++
			}
		}
		if got != want {
			t.Fatalf("model call %d carries %d reminders, want %d", call+1, got, want)
		}
	}
}

func TestStoreRunCompactionKeepsTheEventAsTheCurrentRequestNotTheReminder(t *testing.T) {
	f := newLimitFixture(t)
	probe := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, probe).Run)
	base := messageRunes(probe.messages[0], probe.tools[0])

	id := insertCouponRedemption(t, f.shop, f.now)
	emitCouponEventForTest(t, f.shop, f.now, storeai.EventFollowUpDue, "coupon_redeemed:"+id.String(), id, "{}")
	big := func(key string) ai.Message {
		turn := countTurn(`{"key":"` + key + `"}`)
		turn.Content = strings.Repeat(key, 10000)
		return turn
	}
	// 清单一直不更新，三轮后追加提醒；第 5 次调模型前压缩：保留的「当前请求」要是事件，不是提醒。
	turns := []ai.Message{planTurn("p1", planStep("查券", "in_progress")), big("甲"), big("乙"), withUsage(big("丙"), int64(base+30000), 0, 10), finalTurn("办完")}
	var mu sync.Mutex
	var regular [][]ai.Message
	model := aitest.Func(func(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		mu.Lock()
		defer mu.Unlock()
		if isSummaryRequest(messages) {
			return finalTurn("摘要"), nil
		}
		regular = append(regular, append([]ai.Message(nil), messages...))
		return turns[len(regular)-1], nil
	})
	runner := newRunner(f.shop, model)
	runner.Compaction = ai.CompactConfig{Window: base + 26000, Reserve: 1000, KeepRecent: 12000}
	runOnce(t, f.shop, f.now, runner.Run)

	var sent []ai.Message
	for _, messages := range regular {
		if len(messages) > 1 && strings.HasPrefix(messages[1].Content, ai.SummaryPrefix) {
			sent = messages
		}
	}
	if sent == nil {
		t.Fatalf("no request was sent after compaction (%d requests)", len(regular))
	}
	request := sent[2]
	if request.Role != ai.RoleUser || !strings.Contains(request.Content, "follow_up_due") || strings.HasPrefix(request.Content, "【提醒】") {
		t.Fatalf("current request after compaction = %+v", request)
	}
}

func TestStoreRunVerificationAfterRejectAllowsTheSameFinishAgain(t *testing.T) {
	shop := open(t)
	main, verifier := verifyStoreRun(t, shop, []ai.Message{finishClosed("f1"), finishClosed("f2")}, verdict(false, "缺通知"), verdict(true, ""))

	// 被打回后原样再 finish 一次，不被「同一调用连续重复」拦下，核对通过后正常结束。
	if main.calls != 2 || verifier.calls() != 2 {
		t.Fatalf("main calls = %d, verifier calls = %d", main.calls, verifier.calls())
	}
	inbox := storeInbox(t, shop)
	if events := allEvents(t, shop, inbox.ID); events[0].Status != "done" {
		t.Fatalf("events = %+v", events)
	}
}

func TestStoreRunVerificationHandBackDetailKeepsToTheLimit(t *testing.T) {
	shop := open(t)
	var steps []map[string]string
	for _, name := range []string{"一", "二", "三", "四", "五"} {
		steps = append(steps, planStep(strings.Repeat(name, 30), "pending"))
	}
	// 前两次被打回、第 3 次仍没通过：交还给人（没法判断现在走普通重试，不再交还）。
	verifyStoreRun(t, shop, []ai.Message{
		planTurn("p1", steps...), finishClosed("f1"),
		callTurn("g1", "get_redemption", map[string]any{"key": "a"}), finishClosed("f2"),
		callTurn("g2", "get_redemption", map[string]any{"key": "b"}), finishClosed("f3"),
	}, verdict(false, "缺通知"), verdict(false, "缺通知"), verdict(false, "缺通知"))

	events := allEvents(t, shop, storeInbox(t, shop).ID)
	if events[0].Status != "failed" || events[0].LastError == nil {
		t.Fatalf("event = %+v", events[0])
	}
	// 失败原因 = 「撞上运行上限：」加说明；说明守 100 字，清单步骤放不下的被截掉。
	if got := len([]rune(*events[0].LastError)); got > len([]rune("撞上运行上限："))+100 || !strings.Contains(*events[0].LastError, "未完成：一") {
		t.Fatalf("last_error (%d runes) = %s", got, *events[0].LastError)
	}
}

func TestStoreRunVerificationOnlyReadsThisRunsMessages(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	first := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+first.String(), first, "{}")
	main := &scriptedModel{turns: []ai.Message{
		callTurn("g1", "get_redemption", map[string]any{"key": "第一次运行的查询"}), callTurn("f1", "finish", map[string]any{"status": "waiting", "waiting_for": "等老板回复"}),
		callTurn("g2", "get_redemption", map[string]any{"key": "第二次运行的查询"}), finishClosed("f2"),
	}}
	verifier := &verifierModel{replies: []verifyReply{verdict(true, "")}}
	runner := newRunner(shop, main)
	runner.Classifier = func() ai.Model { return verifier }
	runOnce(t, shop, now, runner.Run)
	// 同一个对象的第二个事件接着第一次的会话。
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:again:"+first.String(), first, "{}")
	runOnce(t, shop, now, runner.Run)

	// 第二次运行接着第一次（waiting）的会话：模型看得到第一次的查询，核对只看第二次的。
	if main.calls != 4 || !strings.Contains(strings.Join(messageContents(main.messages[2]), "\n"), "第一次运行的查询") {
		t.Fatalf("main calls = %d: the second run must continue the first run's session", main.calls)
	}
	if verifier.calls() != 1 || !strings.Contains(verifier.inputs[0], "第二次运行的查询") || strings.Contains(verifier.inputs[0], "第一次运行的查询") {
		t.Fatalf("verification input:\n%v", verifier.inputs)
	}
}

func messageContents(messages []ai.Message) []string {
	var out []string
	for _, message := range messages {
		out = append(out, message.Content)
		for _, call := range message.ToolCalls {
			out = append(out, call.Arguments)
		}
	}
	return out
}

func TestStoreRunVerificationAsksInJSONMode(t *testing.T) {
	shop := open(t)
	_, verifier := verifyStoreRun(t, shop, []ai.Message{finishClosed("f1")}, verdict(true, ""))
	if len(verifier.jsonMode) != 1 || !verifier.jsonMode[0] {
		t.Fatalf("json mode per call = %v", verifier.jsonMode)
	}
}

func TestStoreRunVerificationDoesNotRetryWhenCircuitOpen(t *testing.T) {
	shop := open(t)
	_, verifier := verifyStoreRun(t, shop, []ai.Message{finishClosed("f1")},
		verifyReply{err: &ai.CircuitOpenError{RetryAt: at("2026-11-27", 10, 5)}},
		verdict(true, ""),
	)
	if verifier.calls() != 1 {
		t.Fatalf("verifier calls = %d, want 1 (must not retry when circuit is open)", verifier.calls())
	}
}

func TestStoreRunVerificationCountsOneCircuitFailureAcrossRetry(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, "{}")
	main := &scriptedModel{turns: []ai.Message{finishClosed("f1")}}
	verifier := &verifierModel{replies: []verifyReply{
		{err: &ai.ModelError{Status: 503}},
		{err: &ai.ModelError{Status: 503}},
	}}
	breaker := ai.NewCircuitBreaker(ai.CircuitBreakerConfig{
		FailureThreshold: 2,
		OpenTimeout:      30 * time.Second,
		Now:              func() time.Time { return now },
	})
	wrappedVerifier := breaker.Wrap(verifier)
	runner := newRunner(shop, main)
	runner.Classifier = func() ai.Model { return wrappedVerifier }
	runOnce(t, shop, now, runner.Run)

	if verifier.calls() != 2 {
		t.Fatalf("verifier calls = %d, want 2 (1 initial + 1 retry)", verifier.calls())
	}
	snap := breaker.Snapshot()
	if snap.State != ai.CircuitClosed || snap.ConsecutiveFailures != 1 {
		t.Fatalf("breaker snap = %+v, want closed with 1 failure across both verify attempts", snap)
	}
}
