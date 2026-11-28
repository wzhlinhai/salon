package settings_test

import (
	"testing"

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
