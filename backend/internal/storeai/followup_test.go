package storeai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// hookModel 在脚本模型每次被调用前先执行 before(从 0 数的调用序号)，用来在运行期间往收件箱里插事件。
type hookModel struct {
	*scriptedModel
	before func(call int)
}

func (m *hookModel) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	m.mu.Lock()
	call := m.calls
	m.mu.Unlock()
	if m.before != nil {
		m.before(call)
	}
	return m.scriptedModel.Chat(ctx, messages, tools)
}

// followUpFixture 是排队输入测试的公共准备：一个对象上的一条门店运行事件，hook 在第一次调模型时才往收件箱插新事件。
type followUpFixture struct {
	shop    *optest.Shop
	inbox   dbgen.AiInbox
	now     time.Time
	subject storeai.Subject
}

func newFollowUpFixture(t *testing.T) *followUpFixture {
	t.Helper()
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	f := &followUpFixture{shop: shop, inbox: storeInbox(t, shop), now: now, subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}}
	emitEvent(t, shop, f.inbox, now, storeai.EventFollowUpDue, source("first"), f.subject, `{"which":"first"}`)
	return f
}

// run 用 turns 脚本跑一轮；第一次调模型前执行 arrive（往收件箱插新事件）。
func (f *followUpFixture) run(t *testing.T, turns []ai.Message, arrive func()) (*scriptedModel, int) {
	t.Helper()
	scripted := &scriptedModel{turns: turns}
	model := &hookModel{scriptedModel: scripted, before: func(call int) {
		if call == 0 && arrive != nil {
			arrive()
		}
	}}
	var runs atomic.Int32
	runner := newRunner(f.shop, model)
	runOnce(t, f.shop, f.now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		runs.Add(1)
		return runner.Run(ctx, in)
	})
	return scripted, int(runs.Load())
}

func (f *followUpFixture) tx() func(context.Context, func(*dbgen.Queries) error) error {
	return func(ctx context.Context, fn func(*dbgen.Queries) error) error {
		return db.InTenant(ctx, f.shop.Pool, f.shop.Res.TenantID, fn)
	}
}

func (f *followUpFixture) lateSameSubject(t *testing.T) func() {
	return func() {
		emitEvent(t, f.shop, f.inbox, f.now, storeai.EventFollowUpDue, source("late"), f.subject, `{"which":"late"}`)
	}
}

func eventBySource(t *testing.T, events []dbgen.AiInboxEvent, prefix string) dbgen.AiInboxEvent {
	t.Helper()
	for _, event := range events {
		if strings.HasPrefix(event.SourceKey, prefix) {
			return event
		}
	}
	t.Fatalf("no event with source %q in %+v", prefix, events)
	return dbgen.AiInboxEvent{}
}

func TestFollowUpSameSubjectRunsInTheSameRun(t *testing.T) {
	f := newFollowUpFixture(t)
	model, runs := f.run(t, []ai.Message{finalTurn("先看第一条"), finalTurn("两条都看了")}, f.lateSameSubject(t))
	if runs != 1 || model.calls != 2 {
		t.Fatalf("runs = %d, model calls = %d, want 1 and 2", runs, model.calls)
	}
	sent := model.messages[1]
	last := sent[len(sent)-1]
	if last.Role != ai.RoleUser || !strings.Contains(last.Content, `"which":"late"`) || strings.Contains(last.Content, `"which":"first"`) {
		t.Fatalf("last message of the second call = %+v, want a user message holding only the late event", last)
	}
	sessions := allSessions(t, f.shop, f.inbox.ID)
	events := allEvents(t, f.shop, f.inbox.ID)
	if len(sessions) != 1 || len(events) != 2 {
		t.Fatalf("sessions = %d, events = %d", len(sessions), len(events))
	}
	for _, event := range events {
		if event.Status != "done" || event.SessionID == nil || *event.SessionID != sessions[0].ID {
			t.Fatalf("event %s: status %s, session %v, want done in session %s", event.SourceKey, event.Status, event.SessionID, sessions[0].ID)
		}
	}
	var saved []ai.Message
	if err := json.Unmarshal(sessions[0].Messages, &saved); err != nil {
		t.Fatal(err)
	}
	users := 0
	for _, message := range saved {
		if message.Role == ai.RoleUser {
			users++
		}
	}
	if users != 2 {
		t.Fatalf("saved session has %d user messages, want 2", users)
	}
}

func TestFollowUpLeavesOtherSubjectsAlone(t *testing.T) {
	f := newFollowUpFixture(t)
	other := uniqueSubject(storeai.SubjectCouponRedemption)
	model, runs := f.run(t, []ai.Message{finalTurn("只看这一条")}, func() {
		emitEvent(t, f.shop, f.inbox, f.now, storeai.EventFollowUpDue, source("other"), other, "{}")
		emitEvent(t, f.shop, f.inbox, f.now, storeai.EventRequest, source("nosubject"), storeai.Subject{}, "{}")
		emitEvent(t, f.shop, f.inbox, f.now, storeai.EventFollowUpDue, source("otherkind"), storeai.Subject{Kind: storeai.SubjectAftersale, ID: f.subject.ID}, "{}")
	})
	if runs != 1 || model.calls != 1 {
		t.Fatalf("runs = %d, model calls = %d, want 1 and 1", runs, model.calls)
	}
	events := allEvents(t, f.shop, f.inbox.ID)
	for _, prefix := range []string{"other", "nosubject", "otherkind"} {
		event := eventBySource(t, events, prefix)
		if event.Status != "pending" || event.Attempts != 0 || event.SessionID != nil {
			t.Fatalf("event %s = status %s, attempts %d, session %v, want untouched pending", prefix, event.Status, event.Attempts, event.SessionID)
		}
	}
	if first := eventBySource(t, events, "first"); first.Status != "done" {
		t.Fatalf("first event status = %s", first.Status)
	}
}

func TestFollowUpWithoutSubjectSkipsDigestEvents(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	inbox := storeInbox(t, shop)
	emitEvent(t, shop, inbox, now, storeai.EventRequest, source("first"), storeai.Subject{}, `{"which":"first"}`)
	model := &hookModel{scriptedModel: &scriptedModel{turns: []ai.Message{finalTurn("先看第一条"), finalTurn("无对象的也看了")}}}
	model.before = func(call int) {
		if call != 0 {
			return
		}
		emitEvent(t, shop, inbox, now, storeai.EventRequest, source("late"), storeai.Subject{}, `{"which":"late"}`)
		emitEvent(t, shop, inbox, now, storeai.EventFollowUpDue, source("subject"), uniqueSubject(storeai.SubjectCouponRedemption), "{}")
		emitEvent(t, shop, inbox, now, storeai.EventPeriodicDue, source("digest"), storeai.Subject{}, `{"periodic_key":"`+storeai.DigestDaily+`"}`)
	}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 2 {
		t.Fatalf("model calls = %d, want 2", model.calls)
	}
	events := allEvents(t, shop, inbox.ID)
	if late := eventBySource(t, events, "late"); late.Status != "done" {
		t.Fatalf("late no-subject event status = %s, want done", late.Status)
	}
	for _, prefix := range []string{"digest", "subject"} {
		if event := eventBySource(t, events, prefix); event.Status != "pending" || event.Attempts != 0 {
			t.Fatalf("event %s = status %s, attempts %d, want untouched pending", prefix, event.Status, event.Attempts)
		}
	}
}

func TestStorePromptPicksQueuedEventFlowBeforeDailyBlock(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	inbox := storeInbox(t, shop)
	emitEvent(t, shop, inbox, now, storeai.EventRequest, source("first"), storeai.Subject{}, "{}")
	model := &hookModel{scriptedModel: &scriptedModel{turns: []ai.Message{finalTurn("先办第一件"), finalTurn("两件都办了")}}}
	model.before = func(call int) {
		if call == 0 {
			emitEvent(t, shop, inbox, now, storeai.EventPeriodicDue, source("late"), storeai.Subject{},
				`{"periodic_key":"payroll_precheck","payload":{"month":"2026-10"}}`)
		}
	}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 2 {
		t.Fatalf("model calls = %d, want 2", model.calls)
	}
	const flow = "工资锁定前检查："
	first, second := model.messages[0][0].Content, model.messages[1][0].Content
	if strings.Contains(first, flow) {
		t.Fatal("initial prompt included a flow before the event arrived")
	}
	flowAt, dayAt := strings.Index(second, flow), strings.Index(second, "今天营业日：")
	if flowAt < 0 || dayAt < 0 || flowAt >= dayAt {
		t.Fatalf("queued flow at %d, daily block at %d; want the flow before the daily block", flowAt, dayAt)
	}
}

func TestDigestRunTakesNoFollowUp(t *testing.T) {
	shop := open(t)
	createDigestBusinessDay(t, shop, "2026-11-26", "90.00")
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &hookModel{scriptedModel: &scriptedModel{turns: []ai.Message{
		toolTurn("send_digest", map[string]any{"body": "今天的汇总。"}), finalTurn("不应到这里"),
	}}}
	model.before = func(call int) {
		if call == 0 {
			emitEvent(t, shop, inbox, now, storeai.EventRequest, source("late"), storeai.Subject{}, "{}")
		}
	}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 1 {
		t.Fatalf("model calls = %d, want 1 (a digest run takes no follow-up)", model.calls)
	}
	if late := eventBySource(t, allEvents(t, shop, inbox.ID), "late"); late.Status != "pending" || late.Attempts != 0 {
		t.Fatalf("late event = status %s, attempts %d, want untouched pending", late.Status, late.Attempts)
	}
}

func TestFollowUpAfterFinishReopensTheSession(t *testing.T) {
	closed := toolTurn("finish", map[string]any{"status": "closed"})
	t.Run("final answer without finish leaves it active", func(t *testing.T) {
		f := newFollowUpFixture(t)
		model, _ := f.run(t, []ai.Message{closed, finalTurn("再看了新事件")}, f.lateSameSubject(t))
		if model.calls != 2 {
			t.Fatalf("model calls = %d, want 2", model.calls)
		}
		if session := allSessions(t, f.shop, f.inbox.ID)[0]; session.Status != "active" || session.WaitingFor != nil {
			t.Fatalf("session = %s/%v, want active: the earlier finish closed does not outlive the new input", session.Status, session.WaitingFor)
		}
	})
	t.Run("last finish decides", func(t *testing.T) {
		f := newFollowUpFixture(t)
		model, _ := f.run(t, []ai.Message{closed, toolTurn("finish", map[string]any{"status": "waiting", "waiting_for": "老板回复"})}, f.lateSameSubject(t))
		if model.calls != 2 {
			t.Fatalf("model calls = %d, want 2", model.calls)
		}
		session := allSessions(t, f.shop, f.inbox.ID)[0]
		if session.Status != "waiting" || session.WaitingFor == nil || *session.WaitingFor != "老板回复" {
			t.Fatalf("session = %s/%v, want waiting on the owner", session.Status, session.WaitingFor)
		}
	})
	t.Run("same finish again is not a repeat", func(t *testing.T) {
		f := newFollowUpFixture(t)
		model, _ := f.run(t, []ai.Message{closed, closed}, f.lateSameSubject(t))
		events := allEvents(t, f.shop, f.inbox.ID)
		if model.calls != 2 || events[0].Status != "done" || events[1].Status != "done" {
			t.Fatalf("model calls = %d, events = %+v, want both done after a second identical finish", model.calls, events)
		}
		if session := allSessions(t, f.shop, f.inbox.ID)[0]; session.Status != "closed" {
			t.Fatalf("session status = %s, want closed", session.Status)
		}
	})
}

func TestFollowUpEventsFailWithTheRun(t *testing.T) {
	f := newLimitFixture(t)
	inbox := storeInbox(t, f.shop)
	subject := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: f.id}
	model := &hookModel{scriptedModel: &scriptedModel{turns: []ai.Message{
		finalTurn("先看第一条"), multiTurn(f.followUpCall("r1", 30)), multiTurn(f.followUpCall("r2", 30)),
	}}}
	model.before = func(call int) {
		if call == 0 {
			emitEvent(t, f.shop, inbox, f.now, storeai.EventFollowUpDue, source("late"), subject, "{}")
		}
	}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	events := allEvents(t, f.shop, inbox.ID)
	if len(events) != 2 {
		t.Fatalf("events = %+v", events)
	}
	for _, event := range events {
		if event.Status != "failed" || event.Attempts != 1 || event.LastError == nil || !strings.Contains(*event.LastError, "重复调用") {
			t.Fatalf("event %s = status %s, attempts %d, error %v, want failed by the repeat", event.SourceKey, event.Status, event.Attempts, event.LastError)
		}
	}
}

func TestFollowUpEventsRetryWithTheRun(t *testing.T) {
	f := newFollowUpFixture(t)
	scripted := &scriptedModel{turns: []ai.Message{finalTurn("先看第一条")}, errAt: 2, err: errors.New("model down")}
	model := &hookModel{scriptedModel: scripted, before: func(call int) {
		if call == 0 {
			f.lateSameSubject(t)()
		}
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	for _, event := range allEvents(t, f.shop, f.inbox.ID) {
		if event.Status != "pending" || event.Attempts != 1 || event.LastError == nil {
			t.Fatalf("event %s = status %s, attempts %d, error %v, want queued for retry with the run", event.SourceKey, event.Status, event.Attempts, event.LastError)
		}
	}
}

func TestFollowUpTakesNothingWithoutTheLease(t *testing.T) {
	cases := []struct {
		name string
		lose string
		want int
	}{
		{"lease held", "", 1},
		{"token replaced", "UPDATE ai_inboxes SET lease_token = gen_random_uuid() WHERE id = $1", 0},
		{"lease expired", "UPDATE ai_inboxes SET lease_until = $2 WHERE id = $1", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFollowUpFixture(t)
			var taken int
			var takeErr error
			runOnce(t, f.shop, f.now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
				f.lateSameSubject(t)()
				if tc.lose != "" {
					tx := dbtest.AppTx(t, f.shop.Pool, f.shop.Res.TenantID)
					if strings.Contains(tc.lose, "$2") {
						dbtest.Exec(t, tx, tc.lose, in.Inbox.ID, f.now.Add(-time.Minute))
					} else {
						dbtest.Exec(t, tx, tc.lose, in.Inbox.ID)
					}
					dbtest.Commit(t, tx)
				}
				var events []dbgen.AiInboxEvent
				events, takeErr = in.FollowUp(ctx)
				taken = len(events)
				return storeai.RunResult{Status: "active"}, nil
			})
			if takeErr != nil || taken != tc.want {
				t.Fatalf("follow-up took %d events (err %v), want %d", taken, takeErr, tc.want)
			}
		})
	}
}

func TestFollowUpErrorEndsTheRunNormally(t *testing.T) {
	f := newFollowUpFixture(t)
	var logs bytes.Buffer
	model := &scriptedModel{turns: []ai.Message{finalTurn("办完了")}}
	runner := newRunner(f.shop, model)
	runner.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	events := allEvents(t, f.shop, f.inbox.ID)
	session := dbgen.AiSession{ID: uuid.New()}
	result, err := runner.Run(context.Background(), storeai.RunInput{
		TenantID: f.shop.Res.TenantID, StoreID: f.shop.Res.StoreID, Inbox: f.inbox, Session: session,
		Events: events, Now: f.now,
		Tx:       f.tx(),
		FollowUp: func(context.Context) ([]dbgen.AiInboxEvent, error) { return nil, errors.New("db down") },
	})
	if err != nil || result.Status != "active" || model.calls != 1 {
		t.Fatalf("result = %+v, err = %v, model calls = %d, want a normal single-call finish", result, err, model.calls)
	}
	if got := strings.Count(logs.String(), "take follow-up events"); got != 1 {
		t.Fatalf("log lines about the follow-up failure = %d, want 1: %s", got, logs.String())
	}
}

func TestFollowUpNotTakenWhenRunHitsALimit(t *testing.T) {
	f := newLimitFixture(t)
	inbox := storeInbox(t, f.shop)
	subject := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: f.id}
	model := &hookModel{scriptedModel: &scriptedModel{turns: []ai.Message{
		multiTurn(f.followUpCall("r1", 30)), multiTurn(f.followUpCall("r2", 30)), finalTurn("不应到这里"),
	}}}
	model.before = func(call int) {
		if call == 0 {
			emitEvent(t, f.shop, inbox, f.now, storeai.EventFollowUpDue, source("late"), subject, "{}")
		}
	}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	if model.calls != 2 {
		t.Fatalf("model calls = %d, want 2: a run stopped by a limit must not pick up new input", model.calls)
	}
	if late := eventBySource(t, allEvents(t, f.shop, inbox.ID), "late"); late.Status != "pending" || late.Attempts != 0 {
		t.Fatalf("late event = status %s, attempts %d, want untouched pending", late.Status, late.Attempts)
	}
}

func TestFollowUpAfterNaturalEndAllowsTheSameCallAgain(t *testing.T) {
	f := newLimitFixture(t)
	inbox := storeInbox(t, f.shop)
	subject := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: f.id}
	model := &hookModel{scriptedModel: &scriptedModel{turns: []ai.Message{
		multiTurn(f.followUpCall("r1", 30)), finalTurn("办完了"), multiTurn(f.followUpCall("r2", 30)), finalTurn("新事件也办完了"),
	}}}
	model.before = func(call int) {
		if call == 1 {
			emitEvent(t, f.shop, inbox, f.now, storeai.EventFollowUpDue, source("late"), subject, "{}")
		}
	}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	events := allEvents(t, f.shop, inbox.ID)
	if model.calls != 4 || len(events) != 2 || events[0].Status != "done" || events[1].Status != "done" {
		t.Fatalf("model calls = %d, events = %+v, want the same call allowed again after the new input", model.calls, events)
	}
}

// deadlineModel 等到运行期限到了才回答，让「自然结束」恰好发生在期限之后。
type deadlineModel struct{}

func (deadlineModel) Chat(ctx context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
	<-ctx.Done()
	return finalTurn("来晚了"), nil
}

func TestFollowUpNotAskedAfterTheDeadline(t *testing.T) {
	f := newFollowUpFixture(t)
	shortenRunTimeout(t, time.Second)
	var asked atomic.Int32
	runner := newRunner(f.shop, deadlineModel{})
	runOnce(t, f.shop, f.now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		follow := in.FollowUp
		in.FollowUp = func(ctx context.Context) ([]dbgen.AiInboxEvent, error) {
			asked.Add(1)
			return follow(ctx)
		}
		return runner.Run(ctx, in)
	})
	if asked.Load() != 0 {
		t.Fatalf("follow-up asked %d times after the run deadline, want 0", asked.Load())
	}
}

// 员工收件箱的排队输入也要走员工分支的准备：非本人交办的被滤掉，本人交办的带上售后单 facts。
func TestFollowUpStaffInboxFiltersAndLoadsFacts(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := newAftersale(t, shop, "2026-11-26")
	subject := storeai.Subject{Kind: storeai.SubjectAftersale, ID: id}
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	other, _ := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	inbox := staffInbox(t, shop, staff)
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: subject})
	scripted := &scriptedModel{turns: []ai.Message{finalTurn("先看第一条"), finalTurn("看完了")}}
	model := &hookModel{scriptedModel: scripted, before: func(call int) {
		if call != 0 {
			return
		}
		createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "review", Options: []string{"approved", "rejected"}, Subject: subject})
		foreign := createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: other, Kind: "inform", Subject: subject})
		emitEvent(t, shop, inbox, now, storeai.EventRequest, "foreign", subject, `{"request_id":"`+foreign.ID.String()+`"}`)
	}}
	runner := newRunner(shop, model)
	// 新建售后单时门店收件箱也有一条事件，这里只看员工收件箱的运行。
	runOnce(t, shop, now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		if in.Inbox.StaffID == nil {
			return storeai.RunResult{Status: "active"}, nil
		}
		return runner.Run(ctx, in)
	})
	if scripted.calls != 2 {
		t.Fatalf("model calls = %d, want 2", scripted.calls)
	}
	sent := scripted.messages[1]
	last := sent[len(sent)-1]
	if last.Role != ai.RoleUser || strings.Count(last.Content, `"kind":"request"`) != 1 || !strings.Contains(last.Content, `"facts":{"aftersale_id":"`+id.String()+`"`) {
		t.Fatalf("last message of the second call = %+v, want one own request carrying facts", last)
	}
	for _, event := range allEvents(t, shop, inbox.ID) {
		if event.Status != "done" {
			t.Fatalf("event %s status = %s, want done", event.SourceKey, event.Status)
		}
	}
}

// 还没到 not_before 的同对象事件不能被排队输入取走。
func TestFollowUpLeavesNotYetDueEventsPending(t *testing.T) {
	f := newFollowUpFixture(t)
	model, runs := f.run(t, []ai.Message{finalTurn("只看这一条")}, func() {
		emitEvent(t, f.shop, f.inbox, f.now.Add(time.Hour), storeai.EventFollowUpDue, source("later"), f.subject, `{"which":"later"}`)
	})
	if runs != 1 || model.calls != 1 {
		t.Fatalf("runs = %d, model calls = %d, want 1 and 1", runs, model.calls)
	}
	later := eventBySource(t, allEvents(t, f.shop, f.inbox.ID), "later")
	if later.Status != "pending" || later.Attempts != 0 || later.SessionID != nil {
		t.Fatalf("later event = status %s, attempts %d, session %v, want untouched pending", later.Status, later.Attempts, later.SessionID)
	}
}

func TestFollowUpEndlessInputStopsTheRunAsALimitHit(t *testing.T) {
	f := newFollowUpFixture(t)
	turns := make([]ai.Message, 0, ai.MaxStopContinues+5)
	for range ai.MaxStopContinues + 5 {
		turns = append(turns, finalTurn("看到了"))
	}
	scripted := &scriptedModel{turns: turns}
	model := &hookModel{scriptedModel: scripted, before: func(call int) {
		// 每次调模型前都来一条新的同对象事件：BeforeStop 每次都能接上，一直排队下去。
		emitEvent(t, f.shop, f.inbox, f.now, storeai.EventFollowUpDue, source(fmt.Sprintf("late-%d", call)), f.subject, `{}`)
	}}
	runOnce(t, f.shop, f.now, newRunner(f.shop, model).Run)
	if want := ai.MaxStopContinues + 1; scripted.calls != want {
		t.Fatalf("model calls = %d, want %d (first call plus %d continues)", scripted.calls, want, ai.MaxStopContinues)
	}
	first := eventBySource(t, allEvents(t, f.shop, f.inbox.ID), "first")
	if first.Status != "failed" || first.LastError == nil || !strings.Contains(*first.LastError, "排队输入连续不断，已中止") {
		t.Fatalf("first event = status %s, last_error %v, want failed with the stop-limit reason", first.Status, first.LastError)
	}
	if sessions := allSessions(t, f.shop, f.inbox.ID); len(sessions) != 1 || string(sessions[0].Messages) == "[]" {
		t.Fatalf("sessions = %+v, want the history saved", sessions)
	}
	if rows := failureRows(t, f.shop, f.shop.Res.OwnerID); len(rows) != 1 || !strings.Contains(rows[0], "撞上运行上限：排队输入连续不断，已中止") {
		t.Fatalf("owner reminders = %v", rows)
	}
}
