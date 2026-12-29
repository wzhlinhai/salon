package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/analysis"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/devclock"
	"github.com/wzhlinhai/salon/backend/internal/httpapi"
	"github.com/wzhlinhai/salon/backend/internal/metrics"
	"github.com/wzhlinhai/salon/backend/internal/ops"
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

func TestDevOnlyFlagsRefusedOutsideDevMode(t *testing.T) {
	if err := checkDevOnlyFlags(devEnv(nil)); err != nil {
		t.Fatalf("unset flags should pass, got %v", err)
	}
	if err := checkDevOnlyFlags(devEnv(map[string]string{wechatFakeEnv: "1"})); err == nil || !strings.Contains(err.Error(), "WECHAT_FAKE") || !strings.Contains(err.Error(), "DEV_MODE=1") {
		t.Fatalf("WECHAT_FAKE outside DEV_MODE: err = %v", err)
	}
	if err := checkDevOnlyFlags(devEnv(map[string]string{groupbuyFakePlatformsEnv: "meituan"})); err == nil || !strings.Contains(err.Error(), "GROUPBUY_FAKE_PLATFORMS") || !strings.Contains(err.Error(), "DEV_MODE=1") {
		t.Fatalf("GROUPBUY_FAKE_PLATFORMS outside DEV_MODE: err = %v", err)
	}
	if _, _, err := fakeGroupbuyFromEnv(devEnv(map[string]string{groupbuyFakePlatformsEnv: "meituan"}), time.Now()); err == nil || !strings.Contains(err.Error(), "DEV_MODE=1") {
		t.Fatalf("fakeGroupbuyFromEnv outside DEV_MODE: err = %v", err)
	}
	if err := checkDevOnlyFlags(devEnv(map[string]string{devModeEnv: "1", wechatFakeEnv: "1", groupbuyFakePlatformsEnv: "meituan"})); err != nil {
		t.Fatalf("flags inside DEV_MODE=1 should pass, got %v", err)
	}
	providers, platforms, err := fakeGroupbuyFromEnv(devEnv(map[string]string{devModeEnv: "1", groupbuyFakePlatformsEnv: "meituan"}), time.Now())
	if err != nil || len(platforms) != 1 || providers.Get("meituan") == nil {
		t.Fatalf("fakeGroupbuyFromEnv in DEV_MODE=1: err=%v platforms=%v", err, platforms)
	}
}

func TestWechatLoginProviderSelection(t *testing.T) {
	t.Run("unconfigured", func(t *testing.T) {
		provider, err := wechatLoginProvider(devEnv(nil))
		if err != nil || provider != nil {
			t.Fatalf("provider = %v, err = %v", provider, err)
		}
	})
	t.Run("fake in dev mode", func(t *testing.T) {
		provider, err := wechatLoginProvider(devEnv(map[string]string{devModeEnv: "1", wechatFakeEnv: "1"}))
		if err != nil || provider == nil {
			t.Fatalf("provider = %v, err = %v", provider, err)
		}
	})
	t.Run("fake outside dev mode refused", func(t *testing.T) {
		_, err := wechatLoginProvider(devEnv(map[string]string{wechatFakeEnv: "1"}))
		if err == nil || !strings.Contains(err.Error(), "DEV_MODE=1") {
			t.Fatalf("want DEV_MODE refusal, got %v", err)
		}
	})
	t.Run("real", func(t *testing.T) {
		provider, err := wechatLoginProvider(devEnv(map[string]string{"WECHAT_APPID": "app", "WECHAT_SECRET": "secret"}))
		if err != nil || provider == nil {
			t.Fatalf("provider = %v, err = %v", provider, err)
		}
	})
	t.Run("both", func(t *testing.T) {
		if _, err := wechatLoginProvider(devEnv(map[string]string{devModeEnv: "1", "WECHAT_APPID": "app", "WECHAT_SECRET": "secret", wechatFakeEnv: "1"})); err == nil {
			t.Fatal("want refusal with both fake and real")
		}
	})
	t.Run("incomplete real", func(t *testing.T) {
		if _, err := wechatLoginProvider(devEnv(map[string]string{"WECHAT_APPID": "app"})); err == nil {
			t.Fatal("want refusal with only appid")
		}
	})
}

func TestShutdownConfigFromEnv(t *testing.T) {
	prod, err := shutdownConfigFromEnv(devEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if prod.Timeout != 20*time.Second || prod.DrainDelay != 2*time.Second {
		t.Fatalf("prod defaults = %+v, want 20s / 2s", prod)
	}

	dev, err := shutdownConfigFromEnv(devEnv(map[string]string{devModeEnv: "1"}))
	if err != nil {
		t.Fatal(err)
	}
	if dev.Timeout != 20*time.Second || dev.DrainDelay != 0 {
		t.Fatalf("dev defaults = %+v, want 20s / 0s", dev)
	}

	custom, err := shutdownConfigFromEnv(devEnv(map[string]string{shutdownTimeoutEnv: "15s", shutdownDrainDelayEnv: "500ms"}))
	if err != nil {
		t.Fatal(err)
	}
	if custom.Timeout != 15*time.Second || custom.DrainDelay != 500*time.Millisecond {
		t.Fatalf("custom = %+v", custom)
	}

	if _, err := shutdownConfigFromEnv(devEnv(map[string]string{shutdownTimeoutEnv: "0s"})); err == nil || !strings.Contains(err.Error(), shutdownTimeoutEnv) {
		t.Fatalf("zero timeout err = %v", err)
	}
	if _, err := shutdownConfigFromEnv(devEnv(map[string]string{shutdownDrainDelayEnv: "-1s"})); err == nil || !strings.Contains(err.Error(), shutdownDrainDelayEnv) {
		t.Fatalf("negative drain delay err = %v", err)
	}
}

func TestLoginRateLimitFromEnv(t *testing.T) {
	defaults, err := loginRateLimitFromEnv(devEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if defaults.Max != httpapi.DefaultLoginRateLimitMax || defaults.Window != httpapi.DefaultLoginRateLimitWindow {
		t.Fatalf("defaults = %+v", defaults)
	}

	custom, err := loginRateLimitFromEnv(devEnv(map[string]string{
		"LOGIN_RATE_LIMIT_MAX":    "25",
		"LOGIN_RATE_LIMIT_WINDOW": "30s",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if custom.Max != 25 || custom.Window != 30*time.Second {
		t.Fatalf("custom = %+v", custom)
	}

	if _, err := loginRateLimitFromEnv(devEnv(map[string]string{"LOGIN_RATE_LIMIT_MAX": "0"})); err == nil || !strings.Contains(err.Error(), "LOGIN_RATE_LIMIT_MAX") {
		t.Fatalf("zero max err = %v", err)
	}
	if _, err := loginRateLimitFromEnv(devEnv(map[string]string{"LOGIN_RATE_LIMIT_WINDOW": "-5s"})); err == nil || !strings.Contains(err.Error(), "LOGIN_RATE_LIMIT_WINDOW") {
		t.Fatalf("negative window err = %v", err)
	}
}

func TestSchemaParityCheck(t *testing.T) {
	emptyPool := dbtest.NewEmptyPool(t)
	if err := checkSchemaParity(context.Background(), emptyPool, false); err == nil || !strings.Contains(err.Error(), "pending migration") {
		t.Fatalf("unmigrated db without allowDrift: err = %v, want pending migration error", err)
	}
	if err := checkSchemaParity(context.Background(), emptyPool, true); err != nil {
		t.Fatalf("unmigrated db with allowDrift: err = %v, want nil", err)
	}

	migratedPool := dbtest.NewPool(t)
	if err := checkSchemaParity(context.Background(), migratedPool, false); err != nil {
		t.Fatalf("migrated db: err = %v, want nil", err)
	}
}

// TestGracefulShutdownFlipsReadyzAndWaitsForInFlightWorkerBeforePoolClose 验证优雅停机顺序：
// 收到停机信号后 /readyz 立即变为 503 draining，HTTP 排空后后台 worker 在 pool.Close 之前完成数据库写入。
func TestGracefulShutdownFlipsReadyzAndWaitsForInFlightWorkerBeforePoolClose(t *testing.T) {
	pool := dbtest.NewPool(t)
	var ready atomic.Bool
	e, _ := httpapi.New(pool, httpapi.Config{
		Authenticate: func(*http.Request) (ops.Caller, bool) { return ops.Caller{}, false },
		Login:        func(context.Context, string, string) (string, error) { return "", errors.New("no login") },
		Ready:        ready.Load,
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()

	workerStarted := make(chan struct{})
	workerFinished := make(chan error, 1)
	var poolClosed atomic.Bool
	var traceFlushed atomic.Bool
	var order []string
	record := func(step string) { order = append(order, step) }

	sigCtx, cancelSig := context.WithCancel(context.Background())
	lifecycleDone := make(chan error, 1)
	go func() {
		lifecycleDone <- runServerLifecycle(sigCtx, lifecycleConfig{
			StartConfig: echo.StartConfig{
				Listener:        ln,
				HideBanner:      true,
				HidePort:        true,
				GracefulTimeout: 5 * time.Second,
			},
			Handler:         e,
			Ready:           &ready,
			DrainDelay:      200 * time.Millisecond,
			ShutdownTimeout: 5 * time.Second,
			Loops: []func(context.Context){
				func(loopCtx context.Context) {
					close(workerStarted)
					<-loopCtx.Done()
					// 模拟在途后台 AI 运行收到取消信号后收尾写库，此时连接池必须仍可用。
					time.Sleep(80 * time.Millisecond)
					if poolClosed.Load() {
						workerFinished <- errors.New("pool closed before background worker finished")
						return
					}
					var one int
					err := pool.QueryRow(context.Background(), "SELECT 1").Scan(&one)
					if err == nil && one != 1 {
						err = errors.New("unexpected SELECT 1 result")
					}
					record("worker_done")
					workerFinished <- err
				},
			},
			FlushTrace: func(context.Context) error {
				traceFlushed.Store(true)
				record("trace_flushed")
				return nil
			},
			ClosePool: func() {
				poolClosed.Store(true)
				record("pool_closed")
				pool.Close()
			},
		})
	}()

	<-workerStarted

	// 1. 启动完成时 /readyz 返回 200。
	client := &http.Client{Timeout: 2 * time.Second}
	var resp *http.Response
	for range 40 {
		resp, err = client.Get("http://" + addr + "/readyz")
		if err == nil && resp.StatusCode == http.StatusOK {
			_ = resp.Body.Close()
			break
		}
		if resp != nil {
			_ = resp.Body.Close()
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil || resp.StatusCode != http.StatusOK {
		cancelSig()
		t.Fatalf("initial /readyz failed: err=%v resp=%v", err, resp)
	}

	// 2. 触发停机信号：在 DrainDelay 窗口内 /readyz 必须立刻返回 503 draining。
	cancelSig()
	deadline := time.Now().Add(150 * time.Millisecond)
	sawDraining := false
	for time.Now().Before(deadline) {
		r, getErr := client.Get("http://" + addr + "/readyz")
		if getErr == nil {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = r.Body.Close()
			if r.StatusCode == http.StatusServiceUnavailable && body["status"] == "draining" {
				sawDraining = true
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !sawDraining {
		t.Fatal("expected /readyz to return 503 status=draining immediately after shutdown signal")
	}

	// 3. 等待整个停机流程结束：后台任务在 pool.Close 前成功写库，随后刷新 trace，最后关闭 pool。
	if err := <-lifecycleDone; err != nil {
		t.Fatalf("runServerLifecycle returned error: %v", err)
	}
	if err := <-workerFinished; err != nil {
		t.Fatalf("background worker failed during shutdown: %v", err)
	}
	if !traceFlushed.Load() || !poolClosed.Load() {
		t.Fatalf("expected trace flushed (%v) and pool closed (%v)", traceFlushed.Load(), poolClosed.Load())
	}
	wantOrder := []string{"worker_done", "trace_flushed", "pool_closed"}
	if !reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("shutdown order = %v, want %v", order, wantOrder)
	}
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
	var lock, seal, ai time.Time
	startLoops(w, true, true, true,
		func(now func() time.Time) { lock = now() },
		func(now func() time.Time) { seal = now() },
		func(now func() time.Time) { ai = now() })
	if !lock.Equal(fixed) || !seal.Equal(fixed) || !ai.Equal(fixed) {
		t.Fatalf("loops must run on the wired clock, got lock=%s seal=%s ai=%s", lock, seal, ai)
	}
	lock, seal, ai = time.Time{}, time.Time{}, time.Time{}
	startLoops(w, false, false, false,
		func(func() time.Time) { lock = fixed },
		func(func() time.Time) { seal = fixed },
		func(func() time.Time) { ai = fixed })
	if !lock.IsZero() || !seal.IsZero() || !ai.IsZero() {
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
	runner, err := newStoreRunner(devEnv(map[string]string{ai.ConstraintsOffEnv: " plan , skills "}), nil, nil, ai.CompactConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !runner.ConstraintsOff.Has(ai.ConstraintPlan) || !runner.ConstraintsOff.Has(ai.ConstraintSkills) || len(runner.ConstraintsOff.Names()) != 2 {
		t.Fatalf("runner.ConstraintsOff = %v, want plan and skills", runner.ConstraintsOff.Names())
	}
	runner, err = newStoreRunner(devEnv(map[string]string{ai.ConstraintsOffEnv: "finish-verify,loop-guard"}), nil, nil, ai.CompactConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !runner.ConstraintsOff.Has(ai.ConstraintFinishVerify) || !runner.ConstraintsOff.Has(ai.ConstraintLoopGuard) || len(runner.ConstraintsOff.Names()) != 2 {
		t.Fatalf("runner.ConstraintsOff = %v, want finish-verify and loop-guard", runner.ConstraintsOff.Names())
	}
	runner, err = newStoreRunner(devEnv(nil), nil, nil, ai.CompactConfig{}, nil)
	if err != nil || len(runner.ConstraintsOff.Names()) != 0 {
		t.Fatalf("unset: %v, %v, want everything on", runner.ConstraintsOff, err)
	}
}

func TestPrintVersionOutputsBuildInfo(t *testing.T) {
	var buf bytes.Buffer
	if err := printVersion(&buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "salon ") || !strings.Contains(out, "commit=") || !strings.Contains(out, "go=") {
		t.Fatalf("unexpected version output: %q", out)
	}
}

func TestRunServerLifecycleServesAndShutsDownSeparateMetricsServer(t *testing.T) {
	publicLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	publicAddr := publicLn.Addr().String()
	_ = publicLn.Close()

	metricsLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	metricsAddr := metricsLn.Addr().String()

	reg := metrics.New()
	reg.ObserveHTTP("GET", "/livez", 200, 10*time.Millisecond)
	metricsSrv := newMetricsServer(metricsAddr, reg)

	e := echo.New()
	e.GET("/livez", func(c *echo.Context) error { return c.String(http.StatusOK, "ok") })

	sigCtx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- runServerLifecycle(sigCtx, lifecycleConfig{
			StartConfig: echo.StartConfig{
				Address:         publicAddr,
				HideBanner:      true,
				GracefulTimeout: 2 * time.Second,
			},
			Handler:         e,
			MetricsServer:   metricsSrv,
			MetricsListener: metricsLn,
			DrainDelay:      0,
			ShutdownTimeout: 2 * time.Second,
		})
	}()

	// 等待内部 metrics 端口就绪并校验 Prometheus 输出。
	var body string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + metricsAddr + "/metrics")
		if err == nil {
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				body = string(raw)
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(body, "# TYPE salon_http_requests_total counter") || !strings.Contains(body, `route="/livez"`) {
		t.Fatalf("unexpected /metrics body: %q", body)
	}

	// 公网端口绝不暴露 /metrics。
	pubResp, err := http.Get("http://" + publicAddr + "/metrics")
	if err == nil {
		_ = pubResp.Body.Close()
		if pubResp.StatusCode != http.StatusNotFound {
			t.Fatalf("public /metrics status = %d, want 404", pubResp.StatusCode)
		}
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runServerLifecycle returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runServerLifecycle did not shut down cleanly")
	}
}

func TestShutdownTotalBudgetBoundsAllPhases(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	e := echo.New()
	e.GET("/livez", func(c *echo.Context) error { return c.String(http.StatusOK, "ok") })

	sigCtx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	start := time.Now()
	var poolClosed atomic.Bool

	go func() {
		errCh <- runServerLifecycle(sigCtx, lifecycleConfig{
			StartConfig: echo.StartConfig{
				Address:         addr,
				HideBanner:      true,
				GracefulTimeout: 10 * time.Second,
			},
			Handler:             e,
			DrainDelay:          50 * time.Millisecond,
			ShutdownTimeout:     10 * time.Second,
			TotalShutdownBudget: 300 * time.Millisecond,
			Loops: []func(ctx context.Context){
				func(ctx context.Context) {
					// 模拟不及时响应取消的后台循环。
					time.Sleep(3 * time.Second)
				},
			},
			DrainOnlineEval: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			},
			FlushTrace: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			},
			ClosePool: func() { poolClosed.Store(true) },
		})
	}()

	// 等服务就绪后再触发停机。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get("http://" + addr + "/livez"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runServerLifecycle returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runServerLifecycle exceeded total shutdown budget")
	}
	elapsed := time.Since(start)
	if elapsed > 1200*time.Millisecond {
		t.Fatalf("shutdown took %s, expected truncation near 300ms budget", elapsed)
	}
	if !poolClosed.Load() {
		t.Fatal("expected ClosePool to be called even when budget is exhausted")
	}
}

func TestShutdownOnSIGTERMWithOpenSSE(t *testing.T) {
	if os.Getenv("SALON_SSE_SIGTERM_HELPER") == "1" {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()

		e := echo.New()
		e.GET("/sse", func(c *echo.Context) error {
			header := c.Response().Header()
			header.Set("Content-Type", "text/event-stream")
			header.Set("Cache-Control", "no-cache")
			c.Response().WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(c.Response(), "data: ready\n\n")
			_ = http.NewResponseController(c.Response()).Flush()
			<-c.Request().Context().Done()
			return nil
		})

		sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer stop()

		go func() {
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond); err == nil {
					_ = conn.Close()
					fmt.Printf("READY %s\n", addr)
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()

		if err := runServerLifecycle(sigCtx, lifecycleConfig{
			StartConfig: echo.StartConfig{
				Address:         addr,
				HideBanner:      true,
				GracefulTimeout: 10 * time.Second,
			},
			Handler:             e,
			DrainDelay:          50 * time.Millisecond,
			ShutdownTimeout:     2 * time.Second,
			TotalShutdownBudget: 2 * time.Second,
		}); err != nil {
			t.Fatalf("helper runServerLifecycle failed: %v", err)
		}
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestShutdownOnSIGTERMWithOpenSSE$")
	cmd.Env = append(os.Environ(), "SALON_SSE_SIGTERM_HELPER=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	scanner := bufio.NewScanner(stdout)
	var addr string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "READY ") {
			addr = strings.TrimPrefix(line, "READY ")
			break
		}
	}
	if addr == "" {
		_ = cmd.Process.Kill()
		t.Fatal("helper did not report READY address")
	}

	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/sse", nil)
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("failed to build SSE request: %v", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("failed to open SSE stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	sseScan := bufio.NewScanner(resp.Body)
	if !sseScan.Scan() || sseScan.Text() != "data: ready" {
		_ = cmd.Process.Kill()
		t.Fatalf("unexpected initial SSE line: %q", sseScan.Text())
	}

	start := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("failed to send SIGTERM: %v", err)
	}

	// 读取剩余内容确认流在服务端收到 SIGTERM 后被主动关闭。
	_, _ = io.ReadAll(resp.Body)

	if err := cmd.Wait(); err != nil {
		t.Fatalf("helper exited with error after SIGTERM: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("SIGTERM shutdown with open SSE took %s, expected far less than 10s graceful timeout", elapsed)
	}
}

type failingTestModel struct {
	err error
}

func (m failingTestModel) ModelName() string { return "test-model" }

func (m failingTestModel) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	return ai.Message{}, m.err
}

func TestWrapModelWithCircuitBreakerWiresMetrics(t *testing.T) {
	reg := metrics.New()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cfg := ai.CircuitBreakerConfig{
		FailureThreshold: 2,
		OpenTimeout:      15 * time.Second,
		MaxOpenTimeout:   time.Minute,
		Now:              func() time.Time { return now },
	}
	wrapped := wrapModelWithCircuitBreaker("primary", failingTestModel{err: &ai.ModelError{Status: 503}}, cfg, reg, slog.Default())
	if got := ai.ModelName(wrapped); got != "test-model" {
		t.Fatalf("ModelName = %q, want test-model", got)
	}

	// 初始状态为 closed（0）。
	var out strings.Builder
	if err := reg.WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `salon_ai_circuit_state{name="primary"} 0`) {
		t.Fatalf("expected initial closed metric, got:\n%s", out.String())
	}

	// 连续 2 次 503 触发熔断，第 3 次被快速失败拒绝。
	_, _ = wrapped.Chat(context.Background(), nil, nil)
	_, _ = wrapped.Chat(context.Background(), nil, nil)
	_, err := wrapped.Chat(context.Background(), nil, nil)
	if !errors.Is(err, ai.ErrCircuitOpen) {
		t.Fatalf("3rd call err = %v, want ErrCircuitOpen", err)
	}

	out.Reset()
	if err := reg.WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	body := out.String()
	for _, want := range []string{
		`salon_ai_circuit_state{name="primary"} 2`,
		`salon_ai_circuit_trips_total{name="primary"} 1`,
		`salon_ai_circuit_rejected_total{name="primary"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in metrics:\n%s", want, body)
		}
	}

	// FailureThreshold <= 0 时不包装，原样返回。
	raw := failingTestModel{err: &ai.ModelError{Status: 503}}
	if got := wrapModelWithCircuitBreaker("primary", raw, ai.CircuitBreakerConfig{FailureThreshold: 0}, reg, slog.Default()); got != raw {
		t.Fatal("disabled circuit breaker should return inner model unchanged")
	}
}
