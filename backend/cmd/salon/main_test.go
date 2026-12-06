package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/analysis"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/devclock"
	"github.com/wzhlinhai/salon/backend/internal/httpapi"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func TestDatabasePoolUsesStoreTimeZone(t *testing.T) {
	previous := time.Local
	losAngeles, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	time.Local = losAngeles
	t.Cleanup(func() { time.Local = previous })
	t.Setenv("DATABASE_URL", dbtest.DSN(t))
	pool, err := openDatabase(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var scanned time.Time
	if err := pool.QueryRow(context.Background(), "SELECT '2026-11-11T12:00:00+08:00'::timestamptz").Scan(&scanned); err != nil {
		t.Fatal(err)
	}
	if got := scanned.Format(time.RFC3339); got != "2026-11-11T12:00:00+08:00" {
		t.Fatalf("scanned time = %s, want 2026-11-11T12:00:00+08:00", got)
	}
}

func TestFakeGroupbuyRegistry(t *testing.T) {
	providers, platforms := fakeGroupbuy("", time.Now())
	if len(platforms) != 0 || providers.Get("meituan") != nil {
		t.Fatal("unset GROUPBUY_FAKE_PLATFORMS must register nothing")
	}
	providers, platforms = fakeGroupbuy(" meituan, douyin,meituan,", time.Now())
	if !reflect.DeepEqual(platforms, []string{"meituan", "douyin"}) {
		t.Fatal(platforms)
	}
	if providers.Get("meituan") == nil || providers.Get("douyin") == nil || providers.Get("other") != nil {
		t.Fatal("registered platforms do not match")
	}
}

func TestWechatLoginProviderSelection(t *testing.T) {
	t.Run("unconfigured", func(t *testing.T) {
		t.Setenv("WECHAT_APPID", "")
		t.Setenv("WECHAT_SECRET", "")
		t.Setenv("WECHAT_FAKE", "")
		provider, err := wechatLoginProvider()
		if err != nil || provider != nil {
			t.Fatalf("provider = %v, err = %v", provider, err)
		}
	})
	t.Run("fake", func(t *testing.T) {
		t.Setenv("WECHAT_APPID", "")
		t.Setenv("WECHAT_SECRET", "")
		t.Setenv("WECHAT_FAKE", "1")
		provider, err := wechatLoginProvider()
		if err != nil || provider == nil {
			t.Fatalf("provider = %v, err = %v", provider, err)
		}
	})
	t.Run("real", func(t *testing.T) {
		t.Setenv("WECHAT_APPID", "app")
		t.Setenv("WECHAT_SECRET", "secret")
		t.Setenv("WECHAT_FAKE", "")
		provider, err := wechatLoginProvider()
		if err != nil || provider == nil {
			t.Fatalf("provider = %v, err = %v", provider, err)
		}
	})
	t.Run("both", func(t *testing.T) {
		t.Setenv("WECHAT_APPID", "app")
		t.Setenv("WECHAT_SECRET", "secret")
		t.Setenv("WECHAT_FAKE", "1")
		if _, err := wechatLoginProvider(); err == nil {
			t.Fatal("want refusal with both fake and real")
		}
	})
	t.Run("incomplete real", func(t *testing.T) {
		t.Setenv("WECHAT_APPID", "app")
		t.Setenv("WECHAT_SECRET", "")
		t.Setenv("WECHAT_FAKE", "")
		if _, err := wechatLoginProvider(); err == nil {
			t.Fatal("want refusal with only appid")
		}
	})
}

func TestAIAgentEnabled(t *testing.T) {
	for _, tc := range []struct {
		value string
		model bool
		want  bool
	}{
		{"on", true, true},
		{"on", false, false},
		{"off", true, false},
		{"", true, false},
		{"ON", true, false},
		{"other", true, false},
	} {
		if got := aiAgentEnabled(tc.value, tc.model); got != tc.want {
			t.Fatalf("aiAgentEnabled(%q, %v) = %v, want %v", tc.value, tc.model, got, tc.want)
		}
	}
}

func devEnv(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

func TestClockWiringWithoutVariablesUsesRealTime(t *testing.T) {
	real := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	w, err := newClockWiring(devEnv(nil), func() time.Time { return real })
	if err != nil {
		t.Fatal(err)
	}
	if w.Dev != nil || !w.Now().Equal(real) {
		t.Fatalf("no clock variables must use real time, got dev=%v now=%s", w.Dev, w.Now())
	}
}

func TestClockWiringBuildsDevClockAndScalesLease(t *testing.T) {
	previous := storeai.LeaseDuration
	t.Cleanup(func() { storeai.LeaseDuration = previous })
	storeai.LeaseDuration = 5 * time.Minute
	real := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	env := devEnv(map[string]string{"DEV_MODE": "1", "DEV_CLOCK_START": "2026-10-10T08:45:00+08:00", "DEV_CLOCK_SPEED": "12"})
	w, err := newClockWiring(env, func() time.Time { return real })
	if err != nil {
		t.Fatal(err)
	}
	if w.Dev == nil || w.Now().Format(time.RFC3339) != "2026-10-10T08:45:00+08:00" {
		t.Fatalf("dev clock not wired: dev=%v now=%s", w.Dev, w.Now())
	}
	if storeai.LeaseDuration != time.Hour {
		t.Fatalf("lease = %s, want 1h at speed 12", storeai.LeaseDuration)
	}
}

func TestClockWiringRefusesClockOutsideDevMode(t *testing.T) {
	_, err := newClockWiring(devEnv(map[string]string{"DEV_CLOCK_START": "2026-10-10T08:45:00+08:00"}), time.Now)
	if err == nil {
		t.Fatal("clock variables without DEV_MODE must fail")
	}
}

func TestClockWiringAppliesToHTTPConfigAndLoops(t *testing.T) {
	fixed := time.Date(2026, 10, 10, 8, 45, 0, 0, time.UTC)
	clock, err := devclock.New(fixed, 12, func() time.Time { return fixed })
	if err != nil {
		t.Fatal(err)
	}
	w := clockWiring{Now: func() time.Time { return fixed }, Dev: clock}
	var cfg httpapi.Config
	w.apply(&cfg)
	if cfg.DevClock != clock {
		t.Fatal("httpapi.Config.DevClock must be the wired dev clock")
	}
	if cfg.Now == nil || !cfg.Now().Equal(fixed) {
		t.Fatal("httpapi.Config.Now must be the wired clock")
	}
	var lock, ai time.Time
	startLoops(w, true, true,
		func(now func() time.Time) { lock = now() },
		func(now func() time.Time) { ai = now() })
	if !lock.Equal(fixed) || !ai.Equal(fixed) {
		t.Fatalf("loops must run on the wired clock, got lock=%s ai=%s", lock, ai)
	}
	lock, ai = time.Time{}, time.Time{}
	startLoops(w, false, false,
		func(func() time.Time) { lock = fixed },
		func(func() time.Time) { ai = fixed })
	if !lock.IsZero() || !ai.IsZero() {
		t.Fatal("disabled loops must not start")
	}
}

// ANALYSIS_SOCKET 没设置、空串或只有空白：返回接口 nil（员工对话没有 analyze_data）；设了路径：返回执行器客户端。
func TestAnalysisExecutorFollowsTheSocketVariable(t *testing.T) {
	for _, value := range []string{"", " ", "\t\n"} {
		if got := analysisExecutor(devEnv(map[string]string{analysisSocketEnv: value})); got != nil {
			t.Errorf("ANALYSIS_SOCKET=%q: executor = %#v, want an interface nil", value, got)
		}
	}
	if got := analysisExecutor(devEnv(nil)); got != nil {
		t.Errorf("unset: executor = %#v, want nil", got)
	}
	got := analysisExecutor(devEnv(map[string]string{analysisSocketEnv: " /run/salon/analysis.sock "}))
	if _, ok := got.(*analysis.Client); !ok {
		t.Fatalf("with a socket path: executor = %#v, want *analysis.Client", got)
	}
}

func TestNewStoreRunnerReadsTheConstraintsVariable(t *testing.T) {
	if _, err := newStoreRunner(devEnv(map[string]string{ai.ConstraintsOffEnv: "plan,nope"}), nil, nil, ai.CompactConfig{}, nil); err == nil || !strings.Contains(err.Error(), ai.ConstraintsOffEnv) || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("unknown name: err = %v, want an error naming %s and the bad name", err, ai.ConstraintsOffEnv)
	}
	runner, err := newStoreRunner(devEnv(map[string]string{ai.ConstraintsOffEnv: " plan , delegate "}), nil, nil, ai.CompactConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !runner.ConstraintsOff.Has(ai.ConstraintPlan) || !runner.ConstraintsOff.Has(ai.ConstraintDelegate) || len(runner.ConstraintsOff.Names()) != 2 {
		t.Fatalf("runner.ConstraintsOff = %v, want plan and delegate", runner.ConstraintsOff.Names())
	}
	runner, err = newStoreRunner(devEnv(nil), nil, nil, ai.CompactConfig{}, nil)
	if err != nil || len(runner.ConstraintsOff.Names()) != 0 {
		t.Fatalf("unset: %v, %v, want everything on", runner.ConstraintsOff, err)
	}
}
