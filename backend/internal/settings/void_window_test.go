package settings_test

import (
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestVoidWindowSetting(t *testing.T) {
	s := open(t)
	for _, ch := range s.Channels() {
		row := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{}), settings.KeyVoidWindowMinutes)
		if row["value"] != float64(0) || row["default"] != float64(0) {
			t.Fatal(row)
		}
	}
	for _, n := range []int{-1, 61} {
		if r := s.change(s.owner, settings.KeyVoidWindowMinutes, n, day(0), 409); r.Detail() != "撤单授权窗口须为 0 到 60 的整数" {
			t.Fatal(r)
		}
	}
	s.change(s.owner, settings.KeyVoidWindowMinutes, 60, day(0), 200)
	if got := s.effective(settings.Date(time.Now())).VoidWindowMinutes(); got != 60 {
		t.Fatal(got)
	}
}
