package storeai_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// resumeFixture 是接着跑测试的公共准备：一个对象上的一条门店运行事件，和一位可以被交办的员工。
type resumeFixture struct {
	shop    *optest.Shop
	now     time.Time
	staff   uuid.UUID
	subject storeai.Subject
}

func newResumeFixture(t *testing.T) *resumeFixture {
	t.Helper()
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, "coupon_redeemed:"+id.String(), id, "{}")
	return &resumeFixture{shop: shop, now: now, staff: staff, subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}}
}

func (f *resumeFixture) createRequestTurn() ai.Message {
	return toolTurn("create_request", map[string]any{"to_staff_id": f.staff, "kind": "inform", "subject_kind": f.subject.Kind, "subject_id": f.subject.ID})
}

func (f *resumeFixture) followUpCall(id string, minutes int) ai.ToolCall {
	return toolTurn("schedule_follow_up", map[string]any{"subject_kind": f.subject.Kind, "subject_id": f.subject.ID, "minutes": minutes}).ToolCalls[0]
}

func (f *resumeFixture) requestCount(t *testing.T) int {
	t.Helper()
	var count int
	tx := dbtest.AppTx(t, f.shop.Pool, f.shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM ai_requests`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f *resumeFixture) session(t *testing.T) (messages []ai.Message, marker []uuid.UUID) {
	t.Helper()
	sessions := allSessions(t, f.shop, storeInbox(t, f.shop).ID)
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d", len(sessions))
	}
	return sessionMessages(t, sessions[0].Messages), sessions[0].RunEventIds
}

// crashAfterCheckpoint 包住 run：第 n 次存检查点成功后取消运行的 ctx 并返回错误，像进程在那一刻崩溃，
// 事件留在 running，下一次认领时由 ResetRunningEvents 放回 pending。
func crashAfterCheckpoint(n int, cancel context.CancelFunc, run storeai.RunFunc) storeai.RunFunc {
	return func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		saved, count := in.Checkpoint, 0
		in.Checkpoint = func(ctx context.Context, messages json.RawMessage, ids []uuid.UUID) error {
			if err := saved(ctx, messages, ids); err != nil {
				return err
			}
			count++
			if count == n {
				cancel()
				return context.Canceled
			}
			return nil
		}
		return run(ctx, in)
	}
}

// crashThenResume 先让第一次运行在第 n 次检查点之后崩溃，再用 second 脚本跑第二次，返回第二次运行的模型。
func (f *resumeFixture) crashThenResume(t *testing.T, first []ai.Message, crashAt int, second []ai.Message) *scriptedModel {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run := crashAfterCheckpoint(crashAt, cancel, newRunner(f.shop, &scriptedModel{turns: first}).Run)
	storeai.RunOnce(ctx, f.shop.Pool, func() time.Time { return f.now }, run, discardLogger())
	if statuses := eventStatus(t, f.shop, storeInbox(t, f.shop).ID); len(statuses) != 1 || statuses[0] != "running" {
		t.Fatalf("after the crash events = %v, want running", statuses)
	}
	resumed := &scriptedModel{turns: second}
	runOnce(t, f.shop, f.now, f.splitRun(resumed))
	return resumed
}

// splitRun 让门店收件箱的运行用 store 模型，员工收件箱（门店运行里交办出去的事件）用自己的模型：
// 两边的调用不混进同一份脚本。
func (f *resumeFixture) splitRun(store *scriptedModel) storeai.RunFunc {
	storeRun := newRunner(f.shop, store).Run
	staffRun := newRunner(f.shop, &scriptedModel{turns: []ai.Message{finalTurn("知道了")}}).Run
	return func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		if in.Inbox.StaffID != nil {
			return staffRun(ctx, in)
		}
		return storeRun(ctx, in)
	}
}

func roles(messages []ai.Message, role string) []ai.Message {
	var out []ai.Message
	for _, message := range messages {
		if message.Role == role {
			out = append(out, message)
		}
	}
	return out
}

func TestResumeAfterWriteDoesNotRunItAgainAndNotesTheInterruptedCall(t *testing.T) {
	f := newResumeFixture(t)
	batch := ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{f.createRequestTurn().ToolCalls[0], f.followUpCall("follow", 30)}}
	batch.ToolCalls[0].ID = "write"
	batch.ToolCalls[1].ID = "follow"
	// 第 2 次检查点是写工具的结果存下之后、第二个调用执行之前。
	resumed := f.crashThenResume(t, []ai.Message{batch}, 2, []ai.Message{finalTurn("已确认")})
	if f.requestCount(t) != 1 {
		t.Fatalf("requests = %d, want the write to have run exactly once", f.requestCount(t))
	}
	if resumed.calls != 1 {
		t.Fatalf("resumed model calls = %d", resumed.calls)
	}
	sent := resumed.messages[0]
	if len(roles(sent, ai.RoleUser)) != 1 {
		t.Fatalf("resumed request has %d user messages, want the event batch only once", len(roles(sent, ai.RoleUser)))
	}
	tools := roles(sent, ai.RoleTool)
	if len(tools) != 2 || tools[0].ToolCallID != "write" || tools[1].ToolCallID != "follow" || !strings.Contains(tools[1].Content, "中断") {
		t.Fatalf("tool results = %+v, want the write result and an interruption note for the second call", tools)
	}
	if statuses := eventStatus(t, f.shop, storeInbox(t, f.shop).ID); len(statuses) != 1 || statuses[0] != "done" {
		t.Fatalf("events = %v", statuses)
	}
	if timers := allTimers(t, f.shop, storeInbox(t, f.shop).ID); len(timers) != 1 {
		t.Fatalf("timers = %d, want only the one the request created (the interrupted call did not run)", len(timers))
	}
}

func TestResumeFromACheckpointBeforeAnyToolRan(t *testing.T) {
	f := newResumeFixture(t)
	resumed := f.crashThenResume(t, []ai.Message{f.createRequestTurn()}, 1, []ai.Message{finalTurn("已确认")})
	if f.requestCount(t) != 0 {
		t.Fatalf("requests = %d, the interrupted call must not run again", f.requestCount(t))
	}
	sent := resumed.messages[0]
	tools := roles(sent, ai.RoleTool)
	if len(tools) != 1 || !strings.Contains(tools[0].Content, "不确定是否已经生效") || len(roles(sent, ai.RoleUser)) != 1 {
		t.Fatalf("tool results = %+v, user messages = %d", tools, len(roles(sent, ai.RoleUser)))
	}
}

func TestResumeWhenEveryToolResultIsSavedAddsNoNewInput(t *testing.T) {
	f := newResumeFixture(t)
	resumed := f.crashThenResume(t, []ai.Message{f.createRequestTurn()}, 2, []ai.Message{finalTurn("办完了")})
	if f.requestCount(t) != 1 {
		t.Fatalf("requests = %d, want 1", f.requestCount(t))
	}
	sent := resumed.messages[0]
	last := sent[len(sent)-1]
	if len(roles(sent, ai.RoleUser)) != 1 || last.Role != ai.RoleTool || strings.Contains(last.Content, "中断") {
		t.Fatalf("resumed request = %+v, want the saved history continued as it was", sent)
	}
}

func TestResumeFeedsOnlyEventsThatAreNotInTheSession(t *testing.T) {
	f := newResumeFixture(t)
	inbox := storeInbox(t, f.shop)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run := crashAfterCheckpoint(2, cancel, newRunner(f.shop, &scriptedModel{turns: []ai.Message{f.createRequestTurn()}}).Run)
	storeai.RunOnce(ctx, f.shop.Pool, func() time.Time { return f.now }, run, discardLogger())
	emitEvent(t, f.shop, inbox, f.now, storeai.EventCouponRedeemed, source("new"), f.subject, `{"which":"new"}`)
	resumed := &scriptedModel{turns: []ai.Message{{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{f.followUpCall("later", 30)}}, finalTurn("两条都看了")}}
	split := f.splitRun(resumed)
	var saved []uuid.UUID
	runOnce(t, f.shop, f.now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		original := in.Checkpoint
		in.Checkpoint = func(ctx context.Context, messages json.RawMessage, ids []uuid.UUID) error {
			saved = append([]uuid.UUID(nil), ids...)
			return original(ctx, messages, ids)
		}
		return split(ctx, in)
	})
	users := roles(resumed.messages[0], ai.RoleUser)
	if len(users) != 2 || !strings.Contains(users[1].Content, `"which":"new"`) || strings.Contains(users[1].Content, "coupon_redeemed:") {
		t.Fatalf("user messages = %+v, want the old batch once and a second batch holding only the new event", users)
	}
	if len(saved) != 2 {
		t.Fatalf("checkpoint event ids = %v, want the old event and the new one", saved)
	}
}

func TestCheckpointReturnsLeaseLostAndLeavesTheSessionAlone(t *testing.T) {
	f := newResumeFixture(t)
	var checkpointErr error
	runOnce(t, f.shop, f.now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		tx := dbtest.AppTx(t, f.shop.Pool, f.shop.Res.TenantID)
		dbtest.Exec(t, tx, "UPDATE ai_inboxes SET lease_token = gen_random_uuid() WHERE id = $1", in.Inbox.ID)
		dbtest.Commit(t, tx)
		checkpointErr = in.Checkpoint(ctx, json.RawMessage(`[{"role":"user","content":"x"}]`), []uuid.UUID{in.Events[0].ID})
		return storeai.RunResult{}, checkpointErr
	})
	if !errors.Is(checkpointErr, storeai.ErrLeaseLost) {
		t.Fatalf("checkpoint err = %v, want ErrLeaseLost", checkpointErr)
	}
	messages, marker := f.session(t)
	if len(messages) != 0 || marker != nil {
		t.Fatalf("session messages = %v, marker = %v, want it untouched", messages, marker)
	}
}

// checkpointThen 在一次运行里先存一个检查点，再返回 result 和 err。
func checkpointThen(result storeai.RunResult, err error) storeai.RunFunc {
	return func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		ids := make([]uuid.UUID, len(in.Events))
		for i, event := range in.Events {
			ids[i] = event.ID
		}
		if saveErr := in.Checkpoint(ctx, json.RawMessage(`[{"role":"user","content":"x"}]`), ids); saveErr != nil {
			return storeai.RunResult{}, saveErr
		}
		return result, err
	}
}

func TestCheckpointMarkerIsClearedWhenTheRunEnds(t *testing.T) {
	saved := json.RawMessage(`[{"role":"user","content":"x"},{"role":"assistant","content":"好"}]`)
	cases := []struct {
		name string
		run  storeai.RunFunc
	}{
		{"finished", checkpointThen(storeai.RunResult{Messages: saved, Status: "active"}, nil)},
		{"hit a run limit", checkpointThen(storeai.RunResult{Messages: saved, Status: "active"}, &storeai.RunLimitError{Detail: "重复调用"})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newResumeFixture(t)
			runOnce(t, f.shop, f.now, tc.run)
			if _, marker := f.session(t); marker != nil {
				t.Fatalf("marker = %v, want it cleared", marker)
			}
		})
	}
}

func TestCheckpointMarkerSurvivesRetryableFailuresUntilTheLastAttempt(t *testing.T) {
	f := newResumeFixture(t)
	inbox := storeInbox(t, f.shop)
	eventID := allEvents(t, f.shop, inbox.ID)[0].ID
	run := checkpointThen(storeai.RunResult{}, errors.New("model down"))
	for attempt := 1; attempt <= storeai.MaxAttempts; attempt++ {
		runOnce(t, f.shop, f.now.Add(time.Duration(attempt)*time.Hour), run)
		status := eventStatus(t, f.shop, inbox.ID)[0]
		_, marker := f.session(t)
		if attempt < storeai.MaxAttempts {
			if status != "pending" || len(marker) != 1 || marker[0] != eventID {
				t.Fatalf("attempt %d: status = %s, marker = %v, want a retry that keeps the checkpoint", attempt, status, marker)
			}
			continue
		}
		if status != "failed" || marker != nil {
			t.Fatalf("attempt %d: status = %s, marker = %v, want failed with the marker cleared", attempt, status, marker)
		}
	}
}

func TestCheckpointRecordsFollowUpEventsToo(t *testing.T) {
	f := newFollowUpFixture(t)
	resume := &resumeFixture{subject: f.subject}
	model := &hookModel{scriptedModel: &scriptedModel{turns: []ai.Message{
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{resume.followUpCall("a", 30)}}, finalTurn("先看第一条"),
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{resume.followUpCall("b", 60)}}, finalTurn("两条都看了"),
	}}, before: func(call int) {
		if call == 0 {
			f.lateSameSubject(t)()
		}
	}}
	runner := newRunner(f.shop, model)
	var saved [][]uuid.UUID
	runOnce(t, f.shop, f.now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		original := in.Checkpoint
		in.Checkpoint = func(ctx context.Context, messages json.RawMessage, ids []uuid.UUID) error {
			saved = append(saved, append([]uuid.UUID(nil), ids...))
			return original(ctx, messages, ids)
		}
		return runner.Run(ctx, in)
	})
	events := allEvents(t, f.shop, f.inbox.ID)
	if len(saved) != 4 || len(saved[0]) != 1 || len(saved[3]) != 2 || len(events) != 2 {
		t.Fatalf("checkpoint event ids = %v, events = %d, want the late event added after the follow-up", saved, len(events))
	}
	for _, event := range events {
		if !containsID(saved[3], event.ID) {
			t.Fatalf("event %s missing from the last checkpoint %v", event.SourceKey, saved[3])
		}
	}
}

func containsID(ids []uuid.UUID, id uuid.UUID) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

func TestRunWithoutCheckpointStillWorks(t *testing.T) {
	f := newResumeFixture(t)
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	runner := newRunner(f.shop, model)
	runOnce(t, f.shop, f.now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		in.Checkpoint = nil
		return runner.Run(ctx, in)
	})
	if _, marker := f.session(t); marker != nil || eventStatus(t, f.shop, storeInbox(t, f.shop).ID)[0] != "done" {
		t.Fatalf("marker = %v", marker)
	}
}

// withoutCheckpoint 让运行不存检查点（评测、测试走的路径），这时会话只靠运行结束时的保存。
func withoutCheckpoint(run storeai.RunFunc) storeai.RunFunc {
	return func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		in.Checkpoint = nil
		return run(ctx, in)
	}
}

func TestRunWithoutCheckpointLimitStillSavesTheSession(t *testing.T) {
	f := newLimitFixture(t)
	model := &scriptedModel{turns: []ai.Message{
		multiTurn(f.followUpCall("r1", 30)),
		multiTurn(ai.ToolCall{ID: "r2", Name: "schedule_follow_up", Arguments: ` {"minutes": 1030, "subject_id": "` + f.id.String() + `", "subject_kind": "` + storeai.SubjectCouponRedemption + `"} `}),
		finalTurn("不应到这里"),
	}}
	runOnce(t, f.shop, f.now, withoutCheckpoint(newRunner(f.shop, model).Run))
	f.requireRunFailed(t, model, 2, "重复调用 schedule_follow_up")
	saved := sessionMessages(t, allSessions(t, f.shop, storeInbox(t, f.shop).ID)[0].Messages)
	if last := saved[len(saved)-1]; last.Role != ai.RoleTool || !strings.Contains(last.Content, "重复调用") {
		t.Fatalf("saved history ends with %+v, want the stop notice as the last tool result", last)
	}
}

func TestRunWithoutCheckpointResumesAfterLimitWithTheStopNotices(t *testing.T) {
	f := newLimitFixture(t)
	first := &scriptedModel{turns: []ai.Message{multiTurn(f.followUpCall("c1", 30), f.followUpCall("c2", 30), f.followUpCall("c3", 31))}}
	runOnce(t, f.shop, f.now, withoutCheckpoint(newRunner(f.shop, first).Run))
	later := f.now.Add(time.Hour)
	emitCouponEventForTest(t, f.shop, later, storeai.EventCouponUnlinked, "coupon_unlinked:"+f.id.String(), f.id, "{}")
	second := &scriptedModel{turns: []ai.Message{finalTurn("接上了")}}
	runOnce(t, f.shop, later, newRunner(f.shop, second).Run)
	requireEveryToolCallAnswered(t, second.messages[0])
	for _, message := range roles(second.messages[0], ai.RoleTool) {
		if strings.Contains(message.Content, "不确定是否已经生效") {
			t.Fatalf("tool result %+v is an interruption note, want the answers the first run saved", message)
		}
	}
}

func TestCheckpointCutByTheRunDeadlineEndsAsATimeoutAbort(t *testing.T) {
	f := newLimitFixture(t)
	shortenRunTimeout(t, time.Second)
	model := &scriptedModel{turns: []ai.Message{multiTurn(counterCall("c1", "a")), finalTurn("不应到这里")}}
	runner := newRunner(f.shop, model)
	runOnce(t, f.shop, f.now, func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		// 写检查点时期限到了：写库被 ctx 打断，返回 ctx 错误。
		in.Checkpoint = func(ctx context.Context, _ json.RawMessage, _ []uuid.UUID) error {
			<-ctx.Done()
			return ctx.Err()
		}
		return runner.Run(ctx, in)
	})
	requireTimeoutAborted(t, f)
	if f.counter.Load() != 0 {
		t.Fatalf("tool ran %d times after the deadline", f.counter.Load())
	}
}
