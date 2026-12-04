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
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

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
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	shop.Call(t, shop.Owner, "change_setting", map[string]any{
		"key": settings.KeyAICouponLinkWaitMinutes, "value": 45, "effective_from": "2026-11-27",
	}, 200)
	id := insertCouponRedemption(t, shop, now)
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
			shop := open(t)
			now := at("2026-11-27", 10, 0)
			shop.SetNow(now)
			id := insertCouponRedemption(t, shop, now)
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
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	id := insertCouponRedemption(t, shop, now)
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
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	id := insertCouponRedemption(t, shop, now)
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

func TestCouponFollowUpDueStillUnlinkedRunsModel(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, source("due"), id, "{}")
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("create_request", map[string]any{
			"to_staff_id": shop.Res.OwnerID, "kind": "inform", "subject_kind": storeai.SubjectCouponRedemption, "subject_id": id,
		}),
		finalTurn("好"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 2 {
		t.Fatalf("model calls = %d", model.calls)
	}
	var requests int
	if err := shop.Pool.QueryRow(context.Background(), `SELECT count(*) FROM ai_requests WHERE subject_id=$1`, id).Scan(&requests); err != nil || requests != 1 {
		t.Fatalf("requests = %d, %v", requests, err)
	}
}

func TestCouponMixedBatchRunsModel(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, source("redeemed"), id, "{}")
	emitCouponEventForTest(t, shop, now, storeai.EventCouponLinked, source("linked"), id, "{}")
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 1 || !strings.Contains(model.messages[0][len(model.messages[0])-1].Content, storeai.EventCouponLinked) {
		t.Fatalf("model calls = %d", model.calls)
	}
}

func TestCouponWithOtherKindOnSameSubjectRunsModel(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, source("redeemed"), id, "{}")
	emitCouponEventForTest(t, shop, now, storeai.EventRequest, source("request"), id, "{}")
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if model.calls != 1 {
		t.Fatalf("model calls = %d", model.calls)
	}
}

func TestCouponRedeemedAlreadyRevokedClosesWithoutModel(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	id := insertCouponRedemption(t, shop, now)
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
		shop := open(t)
		now := at("2026-11-27", 10, 0)
		shop.SetNow(now)
		// 240 分钟晚于抖音券 1 小时的撤销时限，定跟进被规则拦下。
		shop.Call(t, shop.Owner, "change_setting", map[string]any{
			"key": settings.KeyAICouponLinkWaitMinutes, "value": 240, "effective_from": "2026-11-27",
		}, 200)
		id := insertCouponRedemption(t, shop, now)
		emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, source("redeemed"), id, "{}")
		model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
		runOnce(t, shop, now, newRunner(shop, model).Run)
		if model.calls != 1 {
			t.Fatalf("model calls = %d", model.calls)
		}
	})
	t.Run("other errors are returned", func(t *testing.T) {
		shop := open(t)
		now := at("2026-11-27", 10, 0)
		shop.SetNow(now)
		id := insertCouponRedemption(t, shop, now)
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
