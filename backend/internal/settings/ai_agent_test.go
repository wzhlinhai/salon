package settings_test

import (
	"context"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestAIAgentSettingDefaultsAndRanges(t *testing.T) {
	s := open(t)
	r := s.Call(t, s.Owner, "get_settings", map[string]any{}, 200)
	cases := []struct {
		key   string
		def   float64
		min   float64
		max   float64
		label string
	}{
		{settings.KeyAICouponLinkWaitMinutes, 30, 5, 240, "团购券核销后多久查关联"},
		{settings.KeyAIHandoverRemindMinutes, 30, 5, 240, "交办多久没处理再提醒"},
		{settings.KeyAIHandoverManagerMarginMinutes, 15, 0, 120, "交办离时限多久交店长"},
	}
	for _, tc := range cases {
		got := setting(t, r, tc.key)
		if got["group"] != "ai" || got["kind"] != "integer" || got["label"] != tc.label {
			t.Fatalf("%s = %v", tc.key, got)
		}
		if got["value"] != tc.def || got["default"] != tc.def || got["min"] != tc.min || got["max"] != tc.max || got["is_default"] != true {
			t.Fatalf("%s = %v", tc.key, got)
		}
	}
}

func TestAIDigestSettings(t *testing.T) {
	s := open(t)
	r := s.Call(t, s.Owner, "get_settings", map[string]any{}, 200)
	daily := setting(t, r, settings.KeyAIDailyDigestAt)
	if daily["group"] != "ai" || daily["kind"] != "time" || daily["label"] != "当日汇总几点发" || daily["value"] != "09:30" || daily["default"] != "09:30" || daily["is_default"] != true {
		t.Fatalf("daily digest = %v", daily)
	}
	weekday := setting(t, r, settings.KeyAIWeeklyDigestWeekday)
	if weekday["group"] != "ai" || weekday["kind"] != "choice" || weekday["label"] != "每周汇总星期几发" || weekday["value"] != "mon" || weekday["default"] != "mon" || weekday["is_default"] != true {
		t.Fatalf("weekly weekday = %v", weekday)
	}
	options := weekday["options"].([]any)
	if len(options) != 7 || options[0].(map[string]any)["value"] != "mon" || options[6].(map[string]any)["value"] != "sun" {
		t.Fatalf("weekday options = %v", options)
	}
	weekly := setting(t, r, settings.KeyAIWeeklyDigestAt)
	if weekly["group"] != "ai" || weekly["kind"] != "time" || weekly["label"] != "每周汇总几点发" || weekly["value"] != "09:30" || weekly["default"] != "09:30" || weekly["is_default"] != true {
		t.Fatalf("weekly digest = %v", weekly)
	}
}

func TestAIOffDutyNowRedirectSetting(t *testing.T) {
	s := open(t)
	r := s.Call(t, s.Owner, "get_settings", map[string]any{}, 200)
	got := setting(t, r, settings.KeyAIOffDutyNowRedirect)
	if got["group"] != "ai" || got["kind"] != "choice" || got["label"] != "不在班的人收到立即通知" {
		t.Fatalf("off-duty redirect = %v", got)
	}
	if got["value"] != "same_position_then_manager" || got["default"] != "same_position_then_manager" || got["is_default"] != true {
		t.Fatalf("off-duty redirect default = %v, want same_position_then_manager", got)
	}
	want := []struct {
		value string
		label string
	}{
		{"same_position_then_manager", "当班同岗位，没有就交店长"},
		{"manager", "只交当班店长"},
		{"off", "不改送"},
	}
	options := got["options"].([]any)
	if len(options) != len(want) {
		t.Fatalf("off-duty redirect options = %v, want %d", options, len(want))
	}
	for i, tc := range want {
		option := options[i].(map[string]any)
		if option["value"] != tc.value || option["label"] != tc.label {
			t.Fatalf("option %d = %v, want %s/%s", i, option, tc.value, tc.label)
		}
	}
	if bad := s.change(s.owner, settings.KeyAIOffDutyNowRedirect, "invalid", day(0), 409); bad.Detail() != "不在班的人收到立即通知的做法无效" {
		t.Fatal(bad)
	}
	for _, tc := range want {
		s.change(s.owner, settings.KeyAIOffDutyNowRedirect, tc.value, day(0), 200)
		s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
			rules, err := settings.Effective(ctx, q, s.Res.StoreID, settings.Date(time.Now()))
			if err != nil {
				return err
			}
			if mode := rules.AIOffDutyNowRedirect(); mode != tc.value {
				t.Errorf("AIOffDutyNowRedirect() = %s, want %s", mode, tc.value)
			}
			return nil
		})
	}
}
