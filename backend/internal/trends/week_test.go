package trends_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/trends"
)

func TestCollectionWeek(t *testing.T) {
	cases := []struct {
		name string
		now  string
		hour int
		week string
	}{
		{"周日 22 点整就是这一周", "2026-12-06", 22, "2026-11-30"},
		{"周日 21 点还是上一周的采集", "2026-12-06", 21, "2026-11-23"},
		{"周一早上是刚采完的那一周", "2026-12-07", 9, "2026-11-30"},
		{"周六还是上周日采的那一周", "2026-12-12", 23, "2026-11-30"},
		{"下个周日 22 点换下一周", "2026-12-13", 22, "2026-12-07"},
	}
	for _, c := range cases {
		week, since := trends.CollectionWeek(optest.At(c.now, c.hour, 0))
		if got := trends.DateString(week); got != c.week {
			t.Errorf("%s: week = %s, want %s", c.name, got, c.week)
		}
		if !since.Equal(optest.At(c.week, 0, 0)) {
			t.Errorf("%s: since = %s", c.name, since)
		}
	}
}

func TestMonthRange(t *testing.T) {
	from, to := trends.MonthRange(optest.At("2026-12-31", 23, 30))
	if !from.Equal(optest.At("2026-12-01", 0, 0)) || !to.Equal(optest.At("2027-01-01", 0, 0)) {
		t.Fatalf("range = %s – %s", from, to)
	}
}

func TestFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	svc, err := trends.FromEnv(env(nil))
	if svc != nil || err != nil {
		t.Fatalf("unconfigured = %v, %v: the feature must not start", svc, err)
	}
	if svc.Enabled() {
		t.Fatal("nil service must report disabled")
	}
	svc, err = trends.FromEnv(env(map[string]string{trends.EnvFake: "on", trends.EnvMonthlyCalls: "50"}))
	if err != nil || !svc.Enabled() || svc.Limit() != 50 || len(svc.Platforms()) != 3 {
		t.Fatalf("fake = %+v, %v", svc, err)
	}
	if svc, _ := trends.FromEnv(env(map[string]string{trends.EnvFake: "on"})); svc.Limit() != trends.DefaultMonthlyCalls {
		t.Fatalf("default limit = %d", svc.Limit())
	}
	for _, bad := range []map[string]string{
		{trends.EnvMonthlyCalls: "0"}, {trends.EnvMonthlyCalls: "abc"},
		{trends.EnvXiaohongshuURL: "http://127.0.0.1:18060"}, {trends.EnvWechatURL: "http://127.0.0.1:18061", trends.EnvFake: "on"},
	} {
		if svc, err := trends.FromEnv(env(bad)); err == nil || svc != nil {
			t.Errorf("env %v must fail to start, got %v", bad, svc)
		}
	}
}
