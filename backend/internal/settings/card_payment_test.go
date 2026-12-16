package settings_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestCardPaymentSettings(t *testing.T) {
	s := open(t)
	for _, tc := range []struct{ key, def, value, wantDetail string }{
		{settings.KeyCardDeductionOrder, "principal_first", "bonus_first", "扣款顺序的做法无效"},
		{settings.KeyOthersCardPayment, "not_allowed", "allowed", "他人卡代付的做法无效"},
	} {
		for _, ch := range s.Channels() {
			got := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{}), tc.key)
			if got["value"] != tc.def || got["default"] != tc.def {
				t.Fatal(got)
			}
		}
		if r := s.change(s.owner, tc.key, "invalid", day(0), 409); r.Detail() != tc.wantDetail {
			t.Fatal(r)
		}
		s.change(s.owner, tc.key, tc.value, day(0), 200)
		for _, ch := range s.Channels() {
			got := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{}), tc.key)
			if got["value"] != tc.value || got["is_default"] != false {
				t.Fatal(got)
			}
		}
	}
	if rules := s.takeAndLoadSnapshot(); rules.CardDeductionOrder() != "bonus_first" || rules.OthersCardPayment() != "allowed" {
		t.Fatal(rules)
	}
}

func TestCardDeductionProportional(t *testing.T) {
	s := open(t)
	if r := s.change(s.owner, settings.KeyCardDeductionOrder, "by_ratio", day(0), 409); r.Detail() != "扣款顺序的做法无效" {
		t.Fatal(r)
	}
	s.change(s.owner, settings.KeyCardDeductionOrder, "proportional", day(0), 200)
	for _, ch := range s.Channels() {
		got := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{}), settings.KeyCardDeductionOrder)
		if got["value"] != "proportional" || got["is_default"] != false {
			t.Fatal(got)
		}
	}
}
