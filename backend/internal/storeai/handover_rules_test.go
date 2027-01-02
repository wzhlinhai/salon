package storeai_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// couponRequest 给 to 建一条真券上的交办，规则路径要核对对象还在本店。
func (e *handoverEnv) couponRequest(to uuid.UUID) (dbgen.AiRequest, storeai.Subject) {
	e.t.Helper()
	subject := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: insertCouponRedemption(e.t, e.shop, e.now)}
	return createRequest(e.t, e.shop, e.now, storeai.CreateRequestInput{
		StoreID: e.shop.Res.StoreID, ToStaffID: to, Kind: "inform", Subject: subject,
	}), subject
}

// emitHandoverDue 放一条交办到点事件，载荷和跟进定时器到点时写的一样。
func (e *handoverEnv) emitHandoverDue(subject storeai.Subject, requestID uuid.UUID) {
	e.t.Helper()
	emitEvent(e.t, e.shop, storeInbox(e.t, e.shop), e.now, storeai.EventFollowUpDue, source("handover"), subject,
		`{"subject_kind":"`+subject.Kind+`","subject_id":"`+subject.ID.String()+`","payload":{"request_id":"`+requestID.String()+`"}}`)
}

// requests 数这家店某个对象上的交办，改交会多一条。
func (e *handoverEnv) requests(subject storeai.Subject) int {
	e.t.Helper()
	return dbtest.Count(e.t, e.shop.Pool, e.shop.Res.TenantID, "ai_requests", "subject_id = $1", subject.ID)
}

func (e *handoverEnv) requireStoreEventsDone() {
	e.t.Helper()
	for _, status := range eventStatus(e.t, e.shop, storeInbox(e.t, e.shop).ID) {
		if status != "done" {
			e.t.Fatalf("store events = %v", eventStatus(e.t, e.shop, storeInbox(e.t, e.shop).ID))
		}
	}
}

func toolCallNames(messages []ai.Message) []string {
	var names []string
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			names = append(names, call.Name)
		}
	}
	return names
}

// 同一条交办这批里来两次只办一次，没有模型调用，下一次跟进照排，会话留着等它。
func TestHandoverDueRemindsOnceWithoutModel(t *testing.T) {
	e := newHandoverEnv(t)
	staff, _ := e.hire("小李", "002", "li01", "发型师", nil)
	request, subject := e.couponRequest(staff)
	e.emitHandoverDue(subject, request.ID)
	e.emitHandoverDue(subject, request.ID)
	model := &scriptedModel{}
	runOnce(t, e.shop, e.now, skipStaffRuns(newRunner(e.shop, model).Run))
	if model.calls != 0 {
		t.Fatalf("model was called %d times", model.calls)
	}
	if got := requestByID(t, e.shop, request.ID); got.Attempt != 1 || got.Status != "open" {
		t.Fatalf("request = %+v, want one reminder", got)
	}
	status, messages := couponSession(t, e.shop)
	if names := toolCallNames(messages); status != "active" || !sameStrings(names, []string{"hand_over"}) {
		t.Fatalf("session = %s, calls %v", status, names)
	}
	timers := allTimers(t, e.shop, storeInbox(t, e.shop).ID)
	if len(timers) != 1 || timers[0].Status != "scheduled" || !timers[0].DueAt.Time.Equal(e.now.Add(30*time.Minute)) {
		t.Fatalf("timers = %+v", timers)
	}
	e.requireStoreEventsDone()
}

// 原收件人离职就改交给店长，代码决定，不调模型。
func TestHandoverDueReassignsWithoutModel(t *testing.T) {
	e := newHandoverEnv(t)
	staff, _ := e.hire("小李", "002", "li01", "发型师", nil)
	manager, token := e.hire("张店长", "003", "manager", "店长", nil)
	e.clock(token, -time.Hour)
	request, subject := e.couponRequest(staff)
	e.shop.Call(t, e.shop.Owner, "deactivate_staff", map[string]any{"staff_id": staff}, 200)
	e.emitHandoverDue(subject, request.ID)
	model := &scriptedModel{}
	runOnce(t, e.shop, e.now, skipStaffRuns(newRunner(e.shop, model).Run))
	if model.calls != 0 || e.requests(subject) != 2 || requestByID(t, e.shop, request.ID).Status != "reassigned" {
		t.Fatalf("model calls = %d, requests = %d", model.calls, e.requests(subject))
	}
	if events := allEvents(t, e.shop, staffInbox(t, e.shop, manager).ID); len(events) != 1 || events[0].Kind != storeai.EventRequest {
		t.Fatalf("manager events = %+v", events)
	}
}

// 交办已经答复（HandoverNone）：什么都不做，照常结束会话。
func TestHandoverDueOnAnsweredRequestCloses(t *testing.T) {
	e := newHandoverEnv(t)
	staff, _ := e.hire("小李", "002", "li01", "发型师", nil)
	request, subject := e.couponRequest(staff)
	cancelHandoverRequest(t, e.shop, request.ID)
	e.emitHandoverDue(subject, request.ID)
	model := &scriptedModel{}
	runOnce(t, e.shop, e.now, skipStaffRuns(newRunner(e.shop, model).Run))
	status, messages := couponSession(t, e.shop)
	if model.calls != 0 || status != "closed" || !sameStrings(toolCallNames(messages), []string{"hand_over", "finish"}) {
		t.Fatalf("model calls = %d, session = %s %v", model.calls, status, toolCallNames(messages))
	}
	if timers := allTimers(t, e.shop, storeInbox(t, e.shop).ID); len(timers) != 0 {
		t.Fatalf("timers = %+v", timers)
	}
}

// 转交已提交、事件还没标完成就出错：重跑认得上次办过，不再转交一次，也不叫模型。
func TestHandoverDueRetryDoesNotHandOverAgain(t *testing.T) {
	e := newHandoverEnv(t)
	staff, _ := e.hire("小李", "002", "li01", "发型师", nil)
	request, subject := e.couponRequest(staff)
	e.emitHandoverDue(subject, request.ID)
	model := &scriptedModel{}
	run := newRunner(e.shop, model).Run
	runs := 0
	runOnce(t, e.shop, e.now, skipStaffRuns(func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		runs++
		if _, err := run(ctx, in); err != nil {
			return storeai.RunResult{}, err
		}
		return storeai.RunResult{}, errors.New("提交后崩溃")
	}))
	runOnce(t, e.shop, e.now.Add(10*time.Minute), skipStaffRuns(func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		runs++
		return run(ctx, in)
	}))
	if runs != 2 || model.calls != 0 {
		t.Fatalf("runs = %d, model calls = %d", runs, model.calls)
	}
	// 再转交一次会改交给老板：原来那条变成 reassigned，另多一条。
	if got := requestByID(t, e.shop, request.ID); got.Attempt != 1 || got.Status != "open" || e.requests(subject) != 1 {
		t.Fatalf("request = %s, attempt %d, %d requests, want the one reminder only", got.Status, got.Attempt, e.requests(subject))
	}
	if status, _ := couponSession(t, e.shop); status != "active" {
		t.Fatalf("session = %s", status)
	}
	e.requireStoreEventsDone()
}

// 混着别的事件照旧整批给模型。
func TestHandoverDueInMixedBatchRunsModel(t *testing.T) {
	e := newHandoverEnv(t)
	staff, _ := e.hire("小李", "002", "li01", "发型师", nil)
	request, subject := e.couponRequest(staff)
	e.emitHandoverDue(subject, request.ID)
	emitCouponEventForTest(t, e.shop, e.now, storeai.EventCouponUnlinked, source("unlinked"), subject.ID, "{}")
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	runOnce(t, e.shop, e.now, skipStaffRuns(newRunner(e.shop, model).Run))
	if model.calls != 1 || requestByID(t, e.shop, request.ID).Attempt != 0 {
		t.Fatalf("model calls = %d", model.calls)
	}
}

// 没有可改交的在职员工：整批回滚（同批已办的也不留），交给模型。券没关联时不能另给核销人建交办。
func TestHandoverDueWithNobodyLeftRollsBackToModel(t *testing.T) {
	e := newHandoverEnv(t)
	staff, _ := e.hire("小李", "002", "li01", "发型师", nil)
	leaver, _ := e.hire("小王", "003", "wang01", "发型师", nil)
	kept, subject := e.couponRequest(staff)
	stuck := createRequest(t, e.shop, e.now, storeai.CreateRequestInput{StoreID: e.shop.Res.StoreID, ToStaffID: leaver, Kind: "inform", Subject: subject})
	e.emitHandoverDue(subject, kept.ID)
	e.emitHandoverDue(subject, stuck.ID)
	// 核销人在职：要是落到团购券规则，它会以为交办已经建好、就此收尾，没人再管办不了的那条。
	if _, err := e.shop.Pool.Exec(context.Background(), `UPDATE coupon_redemptions SET redeemed_by=$2 WHERE id=$1`, subject.ID, staff); err != nil {
		t.Fatal(err)
	}
	if _, err := e.shop.Pool.Exec(context.Background(), `UPDATE staff SET active=false, deactivated_at=now() WHERE id IN ($1,$2)`, leaver, e.shop.Res.OwnerID); err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{turns: []ai.Message{toolTurn("finish", map[string]any{"status": "waiting", "waiting_for": "在职的店长或老板"}), finalTurn("好")}}
	runOnce(t, e.shop, e.now, skipStaffRuns(newRunner(e.shop, model).Run))
	if model.calls == 0 {
		t.Fatal("the model must decide when nobody can take over")
	}
	if got := requestByID(t, e.shop, kept.ID); got.Attempt != 0 || e.requests(subject) != 2 {
		t.Fatalf("the batch must roll back: attempt %d, requests %d", got.Attempt, e.requests(subject))
	}
}

// 事件带着别的门店的交办编号：拒绝，别的门店的交办一点不动。
func TestHandoverDueIgnoresOtherStoresRequest(t *testing.T) {
	e, other := newHandoverEnv(t), newHandoverEnv(t)
	staff, _ := other.hire("小李", "002", "li01", "发型师", nil)
	foreign, _ := other.couponRequest(staff)
	_, subject := e.couponRequest(e.shop.Res.OwnerID)
	e.emitHandoverDue(subject, foreign.ID)
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	runOnce(t, e.shop, e.now, skipStaffRuns(newRunner(e.shop, model).Run))
	if got := requestByID(t, other.shop, foreign.ID); got.Attempt != 0 || got.Status != "open" || model.calls != 1 {
		t.Fatalf("foreign request = %+v, model calls = %d", got, model.calls)
	}
}

// 数据库故障不吞，照常返回给事件重试，也不叫模型。
func TestHandoverDueReturnsDatabaseErrors(t *testing.T) {
	e := newHandoverEnv(t)
	request, subject := e.couponRequest(e.shop.Res.OwnerID)
	e.emitHandoverDue(subject, request.ID)
	boom, calls, model := errors.New("boom"), 0, &scriptedModel{}
	_, err := newRunner(e.shop, model).Run(t.Context(), storeai.RunInput{
		TenantID: e.shop.Res.TenantID, StoreID: e.shop.Res.StoreID, Inbox: storeInbox(t, e.shop),
		Events: allEvents(t, e.shop, storeInbox(t, e.shop).ID), Now: e.now,
		Tx: func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
			// 第 1 次读设置，第 2 次就是转交的事务。
			if calls++; calls == 2 {
				return boom
			}
			return db.InTenant(ctx, e.shop.Pool, e.shop.Res.TenantID, fn)
		},
	})
	if !errors.Is(err, boom) || model.calls != 0 {
		t.Fatalf("err = %v, model calls = %d", err, model.calls)
	}
}

// skipStaffRuns 只跑门店收件箱：交办会同轮叫起员工运行，这里只数门店运行调了几次模型。
func skipStaffRuns(run storeai.RunFunc) storeai.RunFunc {
	return func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		if in.Inbox.StaffID != nil {
			return storeai.RunResult{Messages: in.Session.Messages, Status: "closed"}, nil
		}
		return run(ctx, in)
	}
}
