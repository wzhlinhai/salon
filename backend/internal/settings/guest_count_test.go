package settings_test

import (
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestGuestCountSetting(t *testing.T) {
	s := open(t)
	for _, ch := range s.Channels() {
		d := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{}), settings.KeyGuestCountSplit)
		if d["default"] != "first_slot" || d["value"] != "first_slot" || d["label"] != "客数归属" {
			t.Fatal(d)
		}
	}
	if r := s.change(s.owner, settings.KeyGuestCountSplit, "bad", day(0), 409); r.Detail() != "客数归属的做法无效" {
		t.Fatal(r)
	}
	s.change(s.owner, settings.KeyGuestCountSplit, "equal", day(0), 200)
	if got := s.effective(settings.Date(time.Now())).GuestCountSplit(); got != "equal" {
		t.Fatal(got)
	}
}
