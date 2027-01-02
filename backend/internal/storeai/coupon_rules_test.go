package storeai_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func couponRuleSetup(t *testing.T) (*optest.Shop, time.Time, uuid.UUID) {
	t.Helper()
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	return shop, now, insertCouponRedemption(t, shop, now)
}

// revokeRedemption 把券置为已撤销，模拟跟进到点前券已不再是未关联。
func revokeRedemption(t *testing.T, shop *optest.Shop, id uuid.UUID, now time.Time) {
	t.Helper()
	if _, err := shop.Pool.Exec(context.Background(),
		`UPDATE coupon_redemptions SET status='revoked', revoked_at=$2 WHERE id=$1`, id, now); err != nil {
		t.Fatal(err)
	}
}

func couponSession(t *testing.T, shop *optest.Shop) (status string, messages []ai.Message) {
	t.Helper()
	sessions := allSessions(t, shop, storeInbox(t, shop).ID)
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d", len(sessions))
	}
	return sessions[0].Status, sessionMessages(t, sessions[0].Messages)
}

func TestCouponRedeemedSchedulesFollowUpWithoutModel(t *testing.T) {
	shop, now, id := couponRuleSetup(t)
	shop.Call(t, shop.Owner, "change_setting", map[string]any{
		"key": settings.KeyAICouponLinkWaitMinutes, "value": 45, "effective_from": "2026-11-27",
	}, 200)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, source("redeemed"), id, "{}")
	model := &scriptedModel{}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 0 || len(model.messages) != 0 {
		t.Fatalf("model was called %d times", model.calls)
	}
	timers := allTimers(t, shop, storeInbox(t, shop).ID)
	if len(timers) != 1 || timers[0].Status != "scheduled" || timers[0].SubjectID == nil || *timers[0].SubjectID != id ||
		!timers[0].DueAt.Time.Equal(now.Add(45*time.Minute)) {
		t.Fatalf("timers = %+v", timers)
	}
	status, messages := couponSession(t, shop)
	if status != "active" || len(messages) != 3 || len(messages[1].ToolCalls) != 1 || messages[1].ToolCalls[0].Name != "schedule_follow_up" {
		t.Fatalf("session = %s %+v", status, messages)
	}
	for _, event := range allEvents(t, shop, storeInbox(t, shop).ID) {
		if event.Status != "done" {
			t.Fatalf("event %s is %s", event.Kind, event.Status)
		}
	}
}

func TestCouponLinkedAndRevokedCloseWithoutModel(t *testing.T) {
	for _, kind := range []string{storeai.EventCouponLinked, storeai.EventCouponRevoked} {
		t.Run(kind, func(t *testing.T) {
			shop, now, id := couponRuleSetup(t)
			emitCouponEventForTest(t, shop, now, kind, source(kind), id, "{}")
			model := &scriptedModel{}
			runOnce(t, shop, now, newRunner(shop, model).Run)
			if model.calls != 0 {
				t.Fatalf("model was called %d times", model.calls)
			}
			status, messages := couponSession(t, shop)
			if status != "closed" || len(messages) != 3 || messages[1].ToolCalls[0].Name != "finish" {
				t.Fatalf("session = %s %+v", status, messages)
			}
			if len(allTimers(t, shop, storeInbox(t, shop).ID)) != 0 {
				t.Fatal("no follow-up should be scheduled")
			}
		})
	}
}

func TestCouponUnlinkedSchedulesFollowUpAgainWithoutModel(t *testing.T) {
	shop, now, id := couponRuleSetup(t)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponUnlinked, source("unlinked"), id, "{}")
	model := &scriptedModel{}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 0 {
		t.Fatalf("model was called %d times", model.calls)
	}
	timers := allTimers(t, shop, storeInbox(t, shop).ID)
	if len(timers) != 1 || !timers[0].DueAt.Time.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("timers = %+v", timers)
	}
}

func TestCouponFollowUpDueAlreadyRevokedClosesWithoutModel(t *testing.T) {
	shop, now, id := couponRuleSetup(t)
	revokeRedemption(t, shop, id, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, source("due"), id, "{}")
	model := &scriptedModel{}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 0 {
		t.Fatalf("model was called %d times", model.calls)
	}
	if status, _ := couponSession(t, shop); status != "closed" {
		t.Fatalf("status = %s", status)
	}
}

// 到点仍未关联：同一张券来两次也只给核销人建一条交办，时限是撤销时限，下次跟进按门店设置，不调模型。
func TestCouponFollowUpDueStillUnlinkedInformsRedeemer(t *testing.T) {
	shop, now, id := couponRuleSetup(t)
	setAIHandoverSetting(t, shop, now, settings.KeyAIHandoverRemindMinutes, 20)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, source("due"), id, "{}")
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, source("due"), id, "{}")
	model := &scriptedModel{}
	runOnce(t, shop, now, skipStaffRuns(newRunner(shop, model).Run))
	if model.calls != 0 {
		t.Fatalf("model was called %d times", model.calls)
	}
	due := couponRequestDue(t, shop, id, shop.Res.OwnerID)
	if due == nil || !due.Equal(now.Add(time.Hour)) {
		t.Fatalf("due = %v, want the revocable deadline", due)
	}
	timers := allTimers(t, shop, storeInbox(t, shop).ID)
	if len(timers) != 1 || !timers[0].DueAt.Time.Equal(now.Add(20*time.Minute)) || !strings.Contains(string(timers[0].Payload), "request_id") {
		t.Fatalf("timers = %+v", timers)
	}
	status, messages := couponSession(t, shop)
	if status != "active" || !sameStrings(toolCallNames(messages), []string{"create_request"}) {
		t.Fatalf("session = %s %v", status, toolCallNames(messages))
	}

	// 隔一轮再到点一次：交办还开着，不再建第二条。
	later := now.Add(10 * time.Minute)
	emitCouponEventForTest(t, shop, later, storeai.EventFollowUpDue, source("due"), id, "{}")
	runOnce(t, shop, later, skipStaffRuns(newRunner(shop, model).Run))
	if model.calls != 0 {
		t.Fatalf("model was called %d times", model.calls)
	}
	couponRequestDue(t, shop, id, shop.Res.OwnerID)
}

// couponRequestDue 断言这张券上只有一条给 to 的通知类交办，返回它的时限。
func couponRequestDue(t *testing.T, shop *optest.Shop, id, to uuid.UUID) *time.Time {
	t.Helper()
	if n := dbtest.Count(t, shop.Pool, shop.Res.TenantID, "ai_requests", "subject_id = $1", id); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
	var kind string
	var staff uuid.UUID
	var due *time.Time
	if err := shop.Pool.QueryRow(context.Background(), `SELECT kind, to_staff_id, due_at FROM ai_requests WHERE subject_id=$1`, id).Scan(&kind, &staff, &due); err != nil {
		t.Fatal(err)
	}
	if kind != "inform" || staff != to {
		t.Fatalf("request = %s to %s", kind, staff)
	}
	return due
}

func TestCouponFollowUpDueWithoutKnownDeadlineLeavesDueEmpty(t *testing.T) {
	shop, now, id := couponRuleSetup(t)
	if _, err := shop.Pool.Exec(context.Background(), `UPDATE coupon_redemptions SET platform='meituan' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, source("due"), id, "{}")
	model := &scriptedModel{}
	runOnce(t, shop, now, skipStaffRuns(newRunner(shop, model).Run))
	if due := couponRequestDue(t, shop, id, shop.Res.OwnerID); due != nil || model.calls != 0 {
		t.Fatalf("due = %v, model calls = %d", due, model.calls)
	}
}

// 核销人已离职：代码不猜该给谁，交给模型另找人。
func TestCouponFollowUpDueRedeemerLeftRunsModel(t *testing.T) {
	shop, now, id := couponRuleSetup(t)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	if _, err := shop.Pool.Exec(context.Background(), `UPDATE coupon_redemptions SET redeemed_by=$2 WHERE id=$1`, id, staff); err != nil {
		t.Fatal(err)
	}
	shop.Call(t, shop.Owner, "deactivate_staff", map[string]any{"staff_id": staff}, 200)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, source("due"), id, "{}")
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("create_request", map[string]any{
			"to_staff_id": shop.Res.OwnerID, "kind": "inform", "subject_kind": storeai.SubjectCouponRedemption, "subject_id": id,
		}),
		finalTurn("好"),
	}}
	runOnce(t, shop, now, skipStaffRuns(newRunner(shop, model).Run))
	if model.calls != 2 {
		t.Fatalf("model calls = %d", model.calls)
	}
	couponRequestDue(t, shop, id, shop.Res.OwnerID)
}

// 一批里几张券各办各的：未关联的建交办，已撤销的跳过。
func TestCouponFollowUpDueHandlesEachCouponInTheBatch(t *testing.T) {
	shop, now, first := couponRuleSetup(t)
	second, revoked := insertCouponRedemption(t, shop, now), insertCouponRedemption(t, shop, now)
	revokeRedemption(t, shop, revoked, now)
	for _, id := range []uuid.UUID{revoked, first, second} {
		emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, source("due"), id, "{}")
	}
	model := &scriptedModel{}
	result, err := newRunner(shop, model).Run(t.Context(), storeai.RunInput{
		TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, Inbox: storeInbox(t, shop),
		Events: allEvents(t, shop, storeInbox(t, shop).ID), Now: now,
		Tx: func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
			return db.InTenant(ctx, shop.Pool, shop.Res.TenantID, fn)
		},
	})
	if err != nil || model.calls != 0 || result.Status != "active" {
		t.Fatalf("result = %+v, err = %v, model calls = %d", result, err, model.calls)
	}
	couponRequestDue(t, shop, first, shop.Res.OwnerID)
	couponRequestDue(t, shop, second, shop.Res.OwnerID)
	if n := dbtest.Count(t, shop.Pool, shop.Res.TenantID, "ai_requests", "subject_id = $1", revoked); n != 0 {
		t.Fatalf("revoked coupon got %d requests", n)
	}
}

// 券上的交办到点时券已撤销：转交被规则拒绝，由团购券规则收尾，不叫模型、不另建交办。
func TestCouponHandoverDueAfterRevokeClosesWithoutModel(t *testing.T) {
	e := newHandoverEnv(t)
	request, subject := e.couponRequest(e.shop.Res.OwnerID)
	revokeRedemption(t, e.shop, subject.ID, e.now)
	e.emitHandoverDue(subject, request.ID)
	model := &scriptedModel{}
	runOnce(t, e.shop, e.now, skipStaffRuns(newRunner(e.shop, model).Run))
	if status, _ := couponSession(t, e.shop); status != "closed" || model.calls != 0 || e.requests(subject) != 1 {
		t.Fatalf("session = %s, model calls = %d, requests = %d", status, model.calls, e.requests(subject))
	}
}

func TestCouponMixedBatchRunsModel(t *testing.T) {
	shop, now, id := couponRuleSetup(t)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, source("redeemed"), id, "{}")
	emitCouponEventForTest(t, shop, now, storeai.EventCouponLinked, source("linked"), id, "{}")
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 1 || !strings.Contains(model.messages[0][len(model.messages[0])-1].Content, storeai.EventCouponLinked) {
		t.Fatalf("model calls = %d", model.calls)
	}
}

func TestCouponWithOtherKindOnSameSubjectRunsModel(t *testing.T) {
	shop, now, id := couponRuleSetup(t)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, source("redeemed"), id, "{}")
	emitCouponEventForTest(t, shop, now, storeai.EventRequest, source("request"), id, "{}")
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 1 {
		t.Fatalf("model calls = %d", model.calls)
	}
}

func TestCouponRedeemedAlreadyRevokedClosesWithoutModel(t *testing.T) {
	shop, now, id := couponRuleSetup(t)
	revokeRedemption(t, shop, id, now)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, source("redeemed"), id, "{}")
	model := &scriptedModel{}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 0 || len(allTimers(t, shop, storeInbox(t, shop).ID)) != 0 {
		t.Fatalf("model calls = %d", model.calls)
	}
	if status, _ := couponSession(t, shop); status != "closed" {
		t.Fatalf("status = %s", status)
	}
}

func TestCouponScheduleRejectedByRuleRunsModelButOtherErrorsReturn(t *testing.T) {
	t.Run("rule rejection runs the model", func(t *testing.T) {
		shop, now, id := couponRuleSetup(t)
		// 240 分钟晚于抖音券 1 小时的撤销时限，定跟进被规则拦下。
		shop.Call(t, shop.Owner, "change_setting", map[string]any{
			"key": settings.KeyAICouponLinkWaitMinutes, "value": 240, "effective_from": "2026-11-27",
		}, 200)
		emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, source("redeemed"), id, "{}")
		model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
		runOnce(t, shop, now, newRunner(shop, model).Run)
		if model.calls != 1 {
			t.Fatalf("model calls = %d", model.calls)
		}
	})
	t.Run("other errors are returned", func(t *testing.T) {
		shop, now, id := couponRuleSetup(t)
		emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, source("redeemed"), id, "{}")
		boom := errors.New("boom")
		calls := 0
		model := &scriptedModel{}
		_, err := newRunner(shop, model).Run(t.Context(), storeai.RunInput{
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, Inbox: storeInbox(t, shop),
			Events: allEvents(t, shop, storeInbox(t, shop).ID), Now: now,
			Tx: func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
				calls++
				// 第 1 次读设置、第 2 次读券，第 3 次是定跟进前的对象检查：在这里模拟数据库故障。
				if calls == 3 {
					return boom
				}
				return db.InTenant(ctx, shop.Pool, shop.Res.TenantID, fn)
			},
		})
		if !errors.Is(err, boom) || model.calls != 0 {
			t.Fatalf("err = %v, model calls = %d", err, model.calls)
		}
	})
}
