package storeai_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func digestTimers(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) map[string]dbgen.AiTimer {
	t.Helper()
	out := map[string]dbgen.AiTimer{}
	for _, timer := range allTimers(t, shop, inboxID) {
		if timer.Kind == "periodic" && timer.PeriodicKey != nil {
			out[*timer.PeriodicKey] = timer
		}
	}
	return out
}

func nextWeekday(atTime time.Time, weekday time.Weekday, clock string) time.Time {
	local := atTime.In(settings.Location)
	parsed, err := time.ParseInLocation("15:04", clock, settings.Location)
	if err != nil {
		panic(err)
	}
	due := time.Date(local.Year(), local.Month(), local.Day(), parsed.Hour(), parsed.Minute(), 0, 0, settings.Location)
	due = due.AddDate(0, 0, (int(weekday)-int(local.Weekday())+7)%7)
	if !due.After(atTime) {
		due = due.AddDate(0, 0, 7)
	}
	return due
}

func digestTimerSetup(t *testing.T) (*optest.Shop, uuid.UUID, dbgen.AiInbox, time.Time) {
	t.Helper()
	shop := open(t)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	now := at("2026-11-27", 8, 0)
	shop.SetNow(now)
	runOnce(t, shop, now, noRun)
	return shop, staff, staffInbox(t, shop, staff), now
}

func setDigestSetting(t *testing.T, shop *optest.Shop, key string, value any) {
	t.Helper()
	shop.Call(t, shop.Owner, "change_setting", map[string]any{"key": key, "value": value, "effective_from": "2026-11-27"}, 200)
}

func TestDigestTimersCreatedAndFollowSettings(t *testing.T) {
	shop, _, inbox, now := digestTimerSetup(t)
	timers := digestTimers(t, shop, inbox.ID)
	if len(timers) != 2 {
		t.Fatalf("timers = %+v", timers)
	}
	wantDaily := at("2026-11-27", 9, 30)
	wantWeekly := nextWeekday(now, time.Monday, "09:30")
	if timers[storeai.DigestDaily].Status != "scheduled" || !timers[storeai.DigestDaily].DueAt.Time.Equal(wantDaily) {
		t.Fatalf("daily = %+v, want %s", timers[storeai.DigestDaily], wantDaily)
	}
	if timers[storeai.DigestWeekly].Status != "scheduled" || !timers[storeai.DigestWeekly].DueAt.Time.Equal(wantWeekly) {
		t.Fatalf("weekly = %+v, want %s", timers[storeai.DigestWeekly], wantWeekly)
	}

	setDigestSetting(t, shop, settings.KeyAIDailyDigestAt, "10:15")
	setDigestSetting(t, shop, settings.KeyAIWeeklyDigestWeekday, "wed")
	setDigestSetting(t, shop, settings.KeyAIWeeklyDigestAt, "11:45")
	later := at("2026-11-27", 8, 5)
	shop.SetNow(later)
	runOnce(t, shop, later, noRun)
	timers = digestTimers(t, shop, inbox.ID)
	wantDaily = at("2026-11-27", 10, 15)
	wantWeekly = nextWeekday(later, time.Wednesday, "11:45")
	if !timers[storeai.DigestDaily].DueAt.Time.Equal(wantDaily) {
		t.Fatalf("daily after change = %s, want %s", timers[storeai.DigestDaily].DueAt.Time, wantDaily)
	}
	if !timers[storeai.DigestWeekly].DueAt.Time.Equal(wantWeekly) {
		t.Fatalf("weekly after change = %s, want %s", timers[storeai.DigestWeekly].DueAt.Time, wantWeekly)
	}
}

func TestDigestTimersCancelledAndRestored(t *testing.T) {
	shop, staff, inbox, now := digestTimerSetup(t)
	shop.Call(t, shop.Owner, "deactivate_staff", map[string]any{"staff_id": staff}, 200)
	runOnce(t, shop, now, noRun)
	for key, timer := range digestTimers(t, shop, inbox.ID) {
		if timer.Status != "cancelled" {
			t.Fatalf("%s after deactivate = %+v", key, timer)
		}
	}
	shop.Call(t, shop.Owner, "reactivate_staff", map[string]any{"staff_id": staff}, 200)
	runOnce(t, shop, now, noRun)
	for key, timer := range digestTimers(t, shop, inbox.ID) {
		if timer.Status != "scheduled" {
			t.Fatalf("%s after reactivate = %+v", key, timer)
		}
	}
}

func TestDigestTimerDueEmitsPeriodicEvent(t *testing.T) {
	shop, _, inbox, _ := digestTimerSetup(t)
	due := at("2026-11-27", 9, 31)
	shop.SetNow(due)
	runOnce(t, shop, due, noRun)
	events := allEvents(t, shop, inbox.ID)
	if len(events) != 1 || events[0].Kind != storeai.EventPeriodicDue {
		t.Fatalf("events = %+v", events)
	}
	var payload struct {
		PeriodicKey string `json:"periodic_key"`
	}
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.PeriodicKey != storeai.DigestDaily {
		t.Fatalf("payload = %+v", payload)
	}
	timer := digestTimers(t, shop, inbox.ID)[storeai.DigestDaily]
	if !timer.DueAt.Time.Equal(at("2026-11-28", 9, 30)) {
		t.Fatalf("daily after fire = %s", timer.DueAt.Time)
	}
}

func TestDigestNotRepeatedSameDayAfterTimeChange(t *testing.T) {
	t.Run("already sent", func(t *testing.T) {
		shop, staff, inbox, _ := digestTimerSetup(t)
		// 回访清单也在 09:30 到点；这里只看汇总，关掉回访清单让门店运行不占用脚本模型。
		setDigestSetting(t, shop, settings.KeyAIRevisitPerStaff, 0)
		digestQueue(t, shop, at("2026-11-27", 8, 30), staff, "daily", 1)
		fireAt := at("2026-11-27", 9, 30)
		shop.SetNow(fireAt)
		model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有通知。"})}}
		runOnce(t, shop, fireAt, newRunner(shop, model).Run)
		if rows := digestRows(t, shop, staff); len(rows) != 1 {
			t.Fatalf("digest rows = %+v", rows)
		}
		setDigestSetting(t, shop, settings.KeyAIDailyDigestAt, "11:00")
		later := at("2026-11-27", 10, 0)
		shop.SetNow(later)
		runOnce(t, shop, later, noRun)
		timer := digestTimers(t, shop, inbox.ID)[storeai.DigestDaily]
		if want := at("2026-11-28", 11, 0); !timer.DueAt.Time.Equal(want) {
			t.Fatalf("daily after sent + change = %s, want %s", timer.DueAt.Time, want)
		}
	})

	t.Run("not sent", func(t *testing.T) {
		shop, _, inbox, _ := digestTimerSetup(t)
		setDigestSetting(t, shop, settings.KeyAIDailyDigestAt, "11:00")
		later := at("2026-11-27", 8, 5)
		shop.SetNow(later)
		runOnce(t, shop, later, noRun)
		timer := digestTimers(t, shop, inbox.ID)[storeai.DigestDaily]
		if want := at("2026-11-27", 11, 0); !timer.DueAt.Time.Equal(want) {
			t.Fatalf("daily without send = %s, want %s", timer.DueAt.Time, want)
		}
	})
}
