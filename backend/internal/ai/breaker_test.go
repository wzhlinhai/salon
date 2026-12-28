package ai_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

type namedStubModel struct {
	name string
	fn   func(ctx context.Context) (ai.Message, error)
}

func (m *namedStubModel) ModelName() string { return m.name }

func (m *namedStubModel) Chat(ctx context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
	return m.fn(ctx)
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestCircuitBreakerConfigFromEnv(t *testing.T) {
	cfg, err := ai.CircuitBreakerConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FailureThreshold != ai.DefaultCircuitFailureThreshold ||
		cfg.OpenTimeout != ai.DefaultCircuitOpenTimeout ||
		cfg.MaxOpenTimeout != ai.DefaultCircuitMaxOpenTimeout {
		t.Fatalf("default cfg = %+v", cfg)
	}

	// 显式关闭熔断器（threshold=0）。
	disabled, err := ai.CircuitBreakerConfigFromEnv(func(k string) string {
		if k == ai.CircuitBreakerThresholdEnv {
			return "0"
		}
		return ""
	})
	if err != nil || disabled.FailureThreshold != 0 {
		t.Fatalf("disabled cfg = %+v, err = %v", disabled, err)
	}
	if b := ai.NewCircuitBreaker(disabled); b != nil {
		t.Fatalf("threshold=0 should return nil breaker, got %+v", b)
	}

	// OpenTimeout 超过默认 MaxOpenTimeout 且未显式设 MaxOpenTimeout 时自动抬高上限。
	longOpen, err := ai.CircuitBreakerConfigFromEnv(func(k string) string {
		if k == ai.CircuitBreakerOpenTimeoutEnv {
			return "10m"
		}
		return ""
	})
	if err != nil || longOpen.OpenTimeout != 10*time.Minute || longOpen.MaxOpenTimeout != 10*time.Minute {
		t.Fatalf("longOpen cfg = %+v, err = %v", longOpen, err)
	}

	// 合法自定义参数。
	customEnv := map[string]string{
		ai.CircuitBreakerThresholdEnv:      "3",
		ai.CircuitBreakerOpenTimeoutEnv:    "15s",
		ai.CircuitBreakerMaxOpenTimeoutEnv: "2m",
	}
	custom, err := ai.CircuitBreakerConfigFromEnv(func(k string) string { return customEnv[k] })
	if err != nil || custom.FailureThreshold != 3 || custom.OpenTimeout != 15*time.Second || custom.MaxOpenTimeout != 2*time.Minute {
		t.Fatalf("custom cfg = %+v, err = %v", custom, err)
	}

	// 非法参数一律拒绝。
	badCases := []map[string]string{
		{ai.CircuitBreakerThresholdEnv: "-1"},
		{ai.CircuitBreakerThresholdEnv: "five"},
		{ai.CircuitBreakerOpenTimeoutEnv: "0s"},
		{ai.CircuitBreakerOpenTimeoutEnv: "-5s"},
		{ai.CircuitBreakerOpenTimeoutEnv: "abc"},
		{ai.CircuitBreakerMaxOpenTimeoutEnv: "0s"},
		{ai.CircuitBreakerMaxOpenTimeoutEnv: "xyz"},
		{ai.CircuitBreakerOpenTimeoutEnv: "1m", ai.CircuitBreakerMaxOpenTimeoutEnv: "30s"},
	}
	for _, env := range badCases {
		if _, err := ai.CircuitBreakerConfigFromEnv(func(k string) string { return env[k] }); err == nil {
			t.Fatalf("expected error for invalid env %+v", env)
		}
	}
}

func TestCircuitBreakerLifecycleBackoffAndRecovery(t *testing.T) {
	clk := newFakeClock()
	type transition struct {
		from, to ai.CircuitState
		trips    int
		openFor  time.Duration
	}
	var transitions []transition
	var rejects int

	var innerCalls atomic.Int32
	failMode := true
	inner := &namedStubModel{
		name: "deepseek-flash",
		fn: func(context.Context) (ai.Message, error) {
			innerCalls.Add(1)
			if failMode {
				return ai.Message{}, &ai.ModelError{Status: 503}
			}
			return ai.Message{Content: "恢复了"}, nil
		},
	}

	breaker := ai.NewCircuitBreaker(ai.CircuitBreakerConfig{
		FailureThreshold: 3,
		OpenTimeout:      10 * time.Second,
		MaxOpenTimeout:   30 * time.Second,
		Now:              clk.Now,
		OnStateChange: func(from, to ai.CircuitState, trips int, openFor time.Duration) {
			transitions = append(transitions, transition{from, to, trips, openFor})
		},
		OnReject: func(ai.CircuitState) { rejects++ },
	})
	wrapped := breaker.Wrap(inner)
	if got := ai.ModelName(wrapped); got != "deepseek-flash" {
		t.Fatalf("ModelName = %q, want deepseek-flash", got)
	}

	// 失败 2 次后成功一次，连续失败计数应清零，不触发熔断。
	for range 2 {
		if _, err := wrapped.Chat(context.Background(), question, nil); err == nil {
			t.Fatal("expected 503 error")
		}
	}
	failMode = false
	if msg, err := wrapped.Chat(context.Background(), question, nil); err != nil || msg.Content != "恢复了" {
		t.Fatalf("msg=%+v err=%v", msg, err)
	}
	if breaker.State() != ai.CircuitClosed || breaker.Snapshot().ConsecutiveFailures != 0 {
		t.Fatalf("snapshot = %+v, want closed with 0 failures", breaker.Snapshot())
	}

	// 连续 3 次上游 503 -> 触发首次熔断（冷却 10s）。
	failMode = true
	for range 3 {
		_, err := wrapped.Chat(context.Background(), question, nil)
		if errors.Is(err, ai.ErrCircuitOpen) {
			t.Fatalf("unexpected early circuit open: %v", err)
		}
	}
	if breaker.State() != ai.CircuitOpen {
		t.Fatalf("state = %v, want open", breaker.State())
	}

	// 冷却期内直接快速失败，底层模型不再被调用。
	beforeCalls := innerCalls.Load()
	_, err := wrapped.Chat(context.Background(), question, nil)
	if !errors.Is(err, ai.ErrCircuitOpen) || !errors.Is(err, ai.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrCircuitOpen & ErrUnavailable", err)
	}
	if innerCalls.Load() != beforeCalls || rejects != 1 {
		t.Fatalf("innerCalls=%d (before=%d) rejects=%d", innerCalls.Load(), beforeCalls, rejects)
	}

	// 10s 冷却到期 -> 半开探测失败 -> 指数退避二次熔断（20s）。
	clk.Advance(10 * time.Second)
	if breaker.State() != ai.CircuitHalfOpen {
		t.Fatalf("state after cooldown = %v, want half_open", breaker.State())
	}
	_, err = wrapped.Chat(context.Background(), question, nil)
	if errors.Is(err, ai.ErrCircuitOpen) {
		t.Fatalf("probe should have reached inner model, got %v", err)
	}
	if breaker.State() != ai.CircuitOpen {
		t.Fatalf("state after failed probe = %v, want open", breaker.State())
	}
	clk.Advance(19 * time.Second)
	if _, err := wrapped.Chat(context.Background(), question, nil); !errors.Is(err, ai.ErrCircuitOpen) {
		t.Fatalf("expected still open at 19s of 20s backoff, got %v", err)
	}

	// 20s 冷却到期 -> 半开探测再次失败 -> 三次熔断被上限截断为 30s（原为 40s）。
	clk.Advance(time.Second)
	_, _ = wrapped.Chat(context.Background(), question, nil)
	if got := transitions[len(transitions)-1]; got.to != ai.CircuitOpen || got.trips != 3 || got.openFor != 30*time.Second {
		t.Fatalf("3rd trip transition = %+v, want open trips=3 openFor=30s", got)
	}

	// 30s 后探测成功 -> 恢复关闭，连续熔断次数归零。
	clk.Advance(30 * time.Second)
	failMode = false
	msg, err := wrapped.Chat(context.Background(), question, nil)
	if err != nil || msg.Content != "恢复了" {
		t.Fatalf("recovery probe failed: msg=%+v err=%v", msg, err)
	}
	snap := breaker.Snapshot()
	if snap.State != ai.CircuitClosed || snap.ConsecutiveTrips != 0 || snap.ConsecutiveFailures != 0 || snap.ProbeInFlight {
		t.Fatalf("recovered snapshot = %+v", snap)
	}
}

func TestCircuitBreakerIgnoresNonUpstreamErrors(t *testing.T) {
	clk := newFakeClock()
	breaker := ai.NewCircuitBreaker(ai.CircuitBreakerConfig{
		FailureThreshold: 2,
		OpenTimeout:      10 * time.Second,
		Now:              clk.Now,
	})

	cases := []struct {
		name string
		ctx  func() context.Context
		err  error
	}{
		{"caller canceled", func() context.Context { c, cancel := context.WithCancel(context.Background()); cancel(); return c }, context.Canceled},
		{"caller deadline", func() context.Context {
			c, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()
			return c
		}, &ai.ModelError{Status: 500}},
		{"daily limit", context.Background, &ai.DailyLimitError{LimitYuan: 100}},
		{"context too long", context.Background, &ai.ModelError{Status: 400, ContextTooLong: true}},
		{"http 400", context.Background, &ai.ModelError{Status: 400}},
		{"http 404", context.Background, &ai.ModelError{Status: 404}},
		{"not configured", context.Background, ai.ErrNotConfigured},
	}

	for _, tc := range cases {
		wrapped := breaker.Wrap(&namedStubModel{
			name: "m",
			fn:   func(context.Context) (ai.Message, error) { return ai.Message{}, tc.err },
		})
		for range 3 {
			_, _ = wrapped.Chat(tc.ctx(), question, nil)
		}
		if breaker.State() != ai.CircuitClosed {
			t.Fatalf("%s unexpectedly tripped circuit breaker", tc.name)
		}
	}

	// 相反，429 和连接错误（Status=0）在 ctx 存活时必须计入上游故障并触发熔断。
	wrapped := breaker.Wrap(&namedStubModel{
		name: "m",
		fn: func(context.Context) (ai.Message, error) {
			return ai.Message{}, &ai.ModelError{Status: 429, RetryAfter: 45 * time.Second}
		},
	})
	_, _ = wrapped.Chat(context.Background(), question, nil)
	_, _ = wrapped.Chat(context.Background(), question, nil)
	snap := breaker.Snapshot()
	if snap.State != ai.CircuitOpen {
		t.Fatalf("expected 429 to trip circuit breaker, snap = %+v", snap)
	}
	// RetryAfter 45s 超过初始 10s，应按 RetryAfter 延长冷却。
	if got := snap.OpenUntil.Sub(clk.Now()); got != 45*time.Second {
		t.Fatalf("cooldown = %v, want 45s from Retry-After", got)
	}
}

func TestCircuitBreakerHalfOpenAllowsSingleProbeAndHandlesCancelOrPanic(t *testing.T) {
	clk := newFakeClock()
	breaker := ai.NewCircuitBreaker(ai.CircuitBreakerConfig{
		FailureThreshold: 1,
		OpenTimeout:      5 * time.Second,
		Now:              clk.Now,
	})

	// 1. 先触发熔断并等到半开。
	failOnce := breaker.Wrap(&namedStubModel{
		name: "m",
		fn:   func(context.Context) (ai.Message, error) { return ai.Message{}, &ai.ModelError{Status: 500} },
	})
	_, _ = failOnce.Chat(context.Background(), question, nil)
	clk.Advance(5 * time.Second)

	// 2. 半开探测正在执行时，其他并发调用立即被 ErrCircuitOpen 挡回（防惊群）。
	started := make(chan struct{})
	var startOnce sync.Once
	release := make(chan struct{})
	var probeCalls atomic.Int32
	blockingModel := breaker.Wrap(&namedStubModel{
		name: "m",
		fn: func(ctx context.Context) (ai.Message, error) {
			n := probeCalls.Add(1)
			startOnce.Do(func() { close(started) })
			if n == 1 {
				<-release
			}
			return ai.Message{}, ctx.Err()
		},
	})

	probeCtx, cancelProbe := context.WithCancel(context.Background())
	probeDone := make(chan error, 1)
	go func() {
		_, err := blockingModel.Chat(probeCtx, question, nil)
		probeDone <- err
	}()
	<-started

	var wg sync.WaitGroup
	var rejectedCount atomic.Int32
	for range 8 {
		wg.Go(func() {
			_, err := blockingModel.Chat(context.Background(), question, nil)
			if errors.Is(err, ai.ErrCircuitOpen) {
				rejectedCount.Add(1)
			}
		})
	}
	wg.Wait()
	if probeCalls.Load() != 1 || rejectedCount.Load() != 8 {
		t.Fatalf("probeCalls=%d rejected=%d, want 1 and 8", probeCalls.Load(), rejectedCount.Load())
	}

	// 3. 探测被调用方取消（非上游故障）：释放 probeInFlight，保持 half_open，下一次请求仍可探测。
	cancelProbe()
	close(release)
	if err := <-probeDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled probe err = %v, want context.Canceled", err)
	}
	if snap := breaker.Snapshot(); snap.State != ai.CircuitHalfOpen || snap.ProbeInFlight {
		t.Fatalf("after canceled probe: snap = %+v, want half_open & ProbeInFlight=false", snap)
	}

	// 4. 探测发生 panic：同样必须释放 probeInFlight，不能死锁在 half_open。
	panicModel := breaker.Wrap(&namedStubModel{
		name: "m",
		fn:   func(context.Context) (ai.Message, error) { panic("boom") },
	})
	func() {
		defer func() { _ = recover() }()
		_, _ = panicModel.Chat(context.Background(), question, nil)
	}()
	if snap := breaker.Snapshot(); snap.State != ai.CircuitHalfOpen || snap.ProbeInFlight {
		t.Fatalf("after panic probe: snap = %+v, want half_open & ProbeInFlight=false", snap)
	}

	// 5. 下一次探测成功 -> 恢复 closed。
	okModel := breaker.Wrap(&namedStubModel{
		name: "m",
		fn:   func(context.Context) (ai.Message, error) { return ai.Message{Content: "ok"}, nil },
	})
	if msg, err := okModel.Chat(context.Background(), question, nil); err != nil || msg.Content != "ok" {
		t.Fatalf("final probe failed: msg=%+v err=%v", msg, err)
	}
	if breaker.State() != ai.CircuitClosed {
		t.Fatalf("state = %v, want closed", breaker.State())
	}
}

func TestCircuitOpenIntegratesWithLoopUsageAndCompactor(t *testing.T) {
	openErr := &ai.CircuitOpenError{RetryAt: time.Date(2026, 12, 28, 10, 0, 30, 0, time.UTC)}
	if got := ai.CallErrorText(openErr); got != "circuit_open" {
		t.Fatalf("CallErrorText = %q, want circuit_open", got)
	}

	// 1. ChatRecorded 不把熔断拦截记作一次失败的上游调用。
	var recorded []ai.ModelCall
	blocked := &aitest.Model{Handler: func(context.Context, int, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{}, openErr
	}}
	if _, err := ai.ChatRecorded(context.Background(), blocked, nil, nil, ai.ModelCall{}, func(_ context.Context, c ai.ModelCall) {
		recorded = append(recorded, c)
	}); !errors.Is(err, ai.ErrCircuitOpen) {
		t.Fatalf("ChatRecorded err = %v, want ErrCircuitOpen", err)
	}
	if len(recorded) != 0 {
		t.Fatalf("circuit-open call must not be recorded, got %+v", recorded)
	}

	// 2. Loop 遇到 ErrCircuitOpen 立即结束，不做 1+3 重试也不等待。
	var waits []time.Duration
	loopModel := &aitest.Model{Handler: func(context.Context, int, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{}, openErr
	}}
	loop := ai.Loop{
		Model:  loopModel,
		System: ai.Message{Role: ai.RoleSystem, Content: "系"},
		Sleep: func(_ context.Context, d time.Duration) error {
			waits = append(waits, d)
			return nil
		},
	}
	if _, err := loop.Run(context.Background(), question); !errors.Is(err, ai.ErrCircuitOpen) || loopModel.Calls() != 1 || len(waits) != 0 {
		t.Fatalf("err=%v calls=%d waits=%v, want ErrCircuitOpen after 1 call and 0 waits", err, loopModel.Calls(), waits)
	}

	// 3. Compactor 遇到 ErrCircuitOpen 原样透传，不包成 ErrCompactionFailed。
	cModel := &summaryModel{fail: openErr}
	messages := []ai.Message{userN(300), answerN(300), userN(301)}
	if _, _, err := newCompactor(cModel).Compact(context.Background(), messages, nil); !errors.Is(err, ai.ErrCircuitOpen) || errors.Is(err, ai.ErrCompactionFailed) {
		t.Fatalf("Compact err = %v, want ErrCircuitOpen and not ErrCompactionFailed", err)
	}
}

func TestCircuitBreakerConcurrentRaceSafety(t *testing.T) {
	clk := newFakeClock()
	var step atomic.Int64
	breaker := ai.NewCircuitBreaker(ai.CircuitBreakerConfig{
		FailureThreshold: 3,
		OpenTimeout:      2 * time.Second,
		MaxOpenTimeout:   10 * time.Second,
		Now:              clk.Now,
	})
	wrapped := breaker.Wrap(&namedStubModel{
		name: "race-model",
		fn: func(context.Context) (ai.Message, error) {
			n := step.Add(1)
			if n%4 == 0 {
				return ai.Message{Content: "ok"}, nil
			}
			return ai.Message{}, &ai.ModelError{Status: 502}
		},
	})

	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			for i := range 30 {
				_, _ = wrapped.Chat(context.Background(), question, nil)
				_ = breaker.Snapshot()
				if i%5 == 0 {
					clk.Advance(time.Second)
				}
			}
		})
	}
	wg.Wait()
}

func TestCircuitBreakerCountsOneFailurePerLogicalLoopCallAcrossRetries(t *testing.T) {
	clk := newFakeClock()
	var innerCalls atomic.Int32
	failMode := true
	inner := &namedStubModel{
		name: "deepseek-flash",
		fn: func(context.Context) (ai.Message, error) {
			innerCalls.Add(1)
			if failMode {
				return ai.Message{}, &ai.ModelError{Status: 503}
			}
			return ai.Message{Content: "好了"}, nil
		},
	}

	breaker := ai.NewCircuitBreaker(ai.CircuitBreakerConfig{
		FailureThreshold: 5,
		OpenTimeout:      30 * time.Second,
		MaxOpenTimeout:   2 * time.Minute,
		Now:              clk.Now,
	})
	wrapped := breaker.Wrap(inner)
	newLoop := func(waits *[]time.Duration) *ai.Loop {
		return &ai.Loop{
			Model:  wrapped,
			System: ai.Message{Role: ai.RoleSystem, Content: "s"},
			Sleep: func(_ context.Context, d time.Duration) error {
				*waits = append(*waits, d)
				return nil
			},
		}
	}

	// 前 4 次完整对话（每次内部 1+3=4 次尝试，累计 16 次 503）只能计 4 次失败，不能提前熔断。
	for call := 1; call <= 4; call++ {
		var waits []time.Duration
		_, err := newLoop(&waits).Run(context.Background(), question)
		if err == nil || errors.Is(err, ai.ErrCircuitOpen) {
			t.Fatalf("call %d: err = %v, want upstream 503 without circuit open", call, err)
		}
		if len(waits) != ai.MaxModelRetries {
			t.Fatalf("call %d: waits = %d, want %d", call, len(waits), ai.MaxModelRetries)
		}
		snap := breaker.Snapshot()
		if snap.State != ai.CircuitClosed || snap.ConsecutiveFailures != call {
			t.Fatalf("call %d: snap = %+v, want closed with %d consecutive failures", call, snap, call)
		}
	}
	if innerCalls.Load() != 16 {
		t.Fatalf("innerCalls = %d, want 16", innerCalls.Load())
	}

	// 若中途某次调用在第 2 次尝试恢复成功，连续失败清零。
	attemptInCall := 0
	flaky := breaker.Wrap(&namedStubModel{
		name: "deepseek-flash",
		fn: func(context.Context) (ai.Message, error) {
			attemptInCall++
			if attemptInCall == 1 {
				return ai.Message{}, &ai.ModelError{Status: 503}
			}
			return ai.Message{Content: "重试成功"}, nil
		},
	})
	var flakyWaits []time.Duration
	flakyLoop := &ai.Loop{
		Model:  flaky,
		System: ai.Message{Role: ai.RoleSystem, Content: "s"},
		Sleep: func(_ context.Context, d time.Duration) error {
			flakyWaits = append(flakyWaits, d)
			return nil
		},
	}
	if _, err := flakyLoop.Run(context.Background(), question); err != nil {
		t.Fatalf("flaky recovery failed: %v", err)
	}
	if snap := breaker.Snapshot(); snap.State != ai.CircuitClosed || snap.ConsecutiveFailures != 0 {
		t.Fatalf("after retry recovery: snap = %+v, want closed with 0 failures", snap)
	}

	// 重新连续失败 5 次完整逻辑调用 -> 第 5 次才触发熔断。
	for call := 1; call <= 5; call++ {
		var waits []time.Duration
		_, err := newLoop(&waits).Run(context.Background(), question)
		if err == nil || errors.Is(err, ai.ErrCircuitOpen) {
			t.Fatalf("round 2 call %d: err = %v", call, err)
		}
	}
	if breaker.State() != ai.CircuitOpen {
		t.Fatalf("state after 5th logical call = %v, want open", breaker.State())
	}

	// 第 6 次调用立即快速失败，0 上游尝试、0 退避等待。
	beforeCalls := innerCalls.Load()
	var openWaits []time.Duration
	if _, err := newLoop(&openWaits).Run(context.Background(), question); !errors.Is(err, ai.ErrCircuitOpen) {
		t.Fatalf("6th call err = %v, want ErrCircuitOpen", err)
	}
	if innerCalls.Load() != beforeCalls || len(openWaits) != 0 {
		t.Fatalf("open call hit upstream: calls=%d (before=%d) waits=%d", innerCalls.Load(), beforeCalls, len(openWaits))
	}

	// 冷却期满后半开探测在 Loop 内失败：立即重新打开且不再继续退避重试（仅 1 次探测、0 次等待、连续熔断计 2 次）。
	clk.Advance(30 * time.Second)
	beforeProbe := innerCalls.Load()
	var probeWaits []time.Duration
	_, err := newLoop(&probeWaits).Run(context.Background(), question)
	if err == nil || errors.Is(err, ai.ErrCircuitOpen) {
		t.Fatalf("half-open probe err = %v, want upstream 503", err)
	}
	if innerCalls.Load()-beforeProbe != 1 || len(probeWaits) != 0 {
		t.Fatalf("failed half-open probe retried: calls=%d waits=%d, want 1 and 0", innerCalls.Load()-beforeProbe, len(probeWaits))
	}
	if snap := breaker.Snapshot(); snap.State != ai.CircuitOpen || snap.ConsecutiveTrips != 2 {
		t.Fatalf("after failed half-open probe: snap = %+v, want open with trips=2", snap)
	}
}

func TestCircuitBreakerHalfOpenAllowsInteractiveChatDuringBackgroundProbe(t *testing.T) {
	clk := newFakeClock()
	var mu sync.Mutex
	var states []ai.CircuitState
	breaker := ai.NewCircuitBreaker(ai.CircuitBreakerConfig{
		FailureThreshold: 1,
		OpenTimeout:      10 * time.Second,
		MaxOpenTimeout:   time.Minute,
		Now:              clk.Now,
		OnStateChange: func(_, to ai.CircuitState, _ int, _ time.Duration) {
			mu.Lock()
			states = append(states, to)
			mu.Unlock()
		},
	})

	// 1. 先触发熔断：冷却期内连交互对话也必须快速失败。
	tripModel := breaker.Wrap(&namedStubModel{
		name: "m",
		fn:   func(context.Context) (ai.Message, error) { return ai.Message{}, &ai.ModelError{Status: 503} },
	})
	_, _ = tripModel.Chat(context.Background(), question, nil)
	if _, err := tripModel.Chat(ai.WithInteractiveCircuitPriority(context.Background()), question, nil); !errors.Is(err, ai.ErrCircuitOpen) {
		t.Fatalf("interactive call during open cooldown: err = %v, want ErrCircuitOpen", err)
	}

	// 2. 冷却到期进入半开态，后台慢探测先占住探测槽。
	clk.Advance(10 * time.Second)
	bgStarted := make(chan struct{})
	bgRelease := make(chan struct{})
	var bgDone sync.WaitGroup
	var bgCalls, interactiveCalls atomic.Int32

	sharedModel := breaker.Wrap(&namedStubModel{
		name: "m",
		fn: func(_ context.Context) (ai.Message, error) {
			// 第 1 次调用是后台慢探测（模拟在恢复前已发出的长耗时后台任务），后续是员工实时对话。
			if bgCalls.Add(1) == 1 {
				close(bgStarted)
				<-bgRelease
				// 模拟陈旧后台探测最终迟到返回 503。
				return ai.Message{}, &ai.ModelError{Status: 503}
			}
			interactiveCalls.Add(1)
			return ai.Message{Content: "员工对话已成功"}, nil
		},
	})

	bgDone.Go(func() {
		_, _ = sharedModel.Chat(context.Background(), question, nil)
	})
	<-bgStarted

	// 3. 后台探测在途期间：其他后台请求仍被 ErrCircuitOpen 挡回（防后台惊群）。
	if _, err := sharedModel.Chat(context.Background(), question, nil); !errors.Is(err, ai.ErrCircuitOpen) {
		t.Fatalf("second background call during bg probe: err = %v, want ErrCircuitOpen", err)
	}

	// 4. 后台探测在途期间，上游已恢复：员工实时对话（带交互优先级）必须放行并成功，且把熔断器收口为 closed。
	msg, err := sharedModel.Chat(ai.WithInteractiveCircuitPriority(context.Background()), question, nil)
	if err != nil || msg.Content != "员工对话已成功" {
		t.Fatalf("interactive call during bg probe: msg=%+v err=%v", msg, err)
	}
	if interactiveCalls.Load() != 1 {
		t.Fatalf("interactiveCalls = %d, want 1", interactiveCalls.Load())
	}
	if snap := breaker.Snapshot(); snap.State != ai.CircuitClosed || snap.ConsecutiveTrips != 0 || snap.ProbeInFlight {
		t.Fatalf("after interactive recovery: snap = %+v, want closed & clean", snap)
	}

	// 5. 陈旧后台探测稍后迟到并带回 503：绝不能把已恢复的熔断器重新打成 open，也不能污染状态机。
	close(bgRelease)
	bgDone.Wait()
	if snap := breaker.Snapshot(); snap.State != ai.CircuitClosed || snap.ConsecutiveTrips != 0 || snap.ProbeInFlight {
		t.Fatalf("after stale bg probe finished: snap = %+v, want still closed", snap)
	}
	mu.Lock()
	gotStates := append([]ai.CircuitState(nil), states...)
	mu.Unlock()
	// 状态序列严格为：open -> half_open -> closed（无重复切换）。
	if len(gotStates) != 3 || gotStates[0] != ai.CircuitOpen || gotStates[1] != ai.CircuitHalfOpen || gotStates[2] != ai.CircuitClosed {
		t.Fatalf("transitions = %v, want [open half_open closed]", gotStates)
	}

	// 6. 验证半开态下：后台探测 + 交互对话双双失败时，只记一次重开（不重复累加 consecutiveTrips），
	// 且交互探测在途时后台请求被挡回、交互探测 panic 后正确释放占位。
	_, _ = tripModel.Chat(context.Background(), question, nil)
	clk.Advance(10 * time.Second)
	bgStarted2 := make(chan struct{})
	bgRelease2 := make(chan struct{})
	var bgDone2 sync.WaitGroup
	var callIdx atomic.Int32
	failBoth := breaker.Wrap(&namedStubModel{
		name: "m",
		fn: func(context.Context) (ai.Message, error) {
			if callIdx.Add(1) == 1 {
				close(bgStarted2)
				<-bgRelease2
			}
			return ai.Message{}, &ai.ModelError{Status: 503}
		},
	})
	bgDone2.Go(func() {
		_, _ = failBoth.Chat(context.Background(), question, nil)
	})
	<-bgStarted2
	_, _ = failBoth.Chat(ai.WithInteractiveCircuitPriority(context.Background()), question, nil)
	close(bgRelease2)
	bgDone2.Wait()
	if snap := breaker.Snapshot(); snap.State != ai.CircuitOpen || snap.ConsecutiveTrips != 2 {
		t.Fatalf("after concurrent half-open failure: snap = %+v, want open with trips=2 (no double trip)", snap)
	}

	// 7. 交互探测在途时后台请求被挡回；交互探测 panic 后释放占位不死锁。
	clk.Advance(20 * time.Second)
	intStarted := make(chan struct{})
	intRelease := make(chan struct{})
	var intDone sync.WaitGroup
	intPanicModel := breaker.Wrap(&namedStubModel{
		name: "m",
		fn: func(context.Context) (ai.Message, error) {
			close(intStarted)
			<-intRelease
			panic("interactive boom")
		},
	})
	intDone.Go(func() {
		defer func() { _ = recover() }()
		_, _ = intPanicModel.Chat(ai.WithInteractiveCircuitPriority(context.Background()), question, nil)
	})
	<-intStarted
	if _, err := intPanicModel.Chat(context.Background(), question, nil); !errors.Is(err, ai.ErrCircuitOpen) {
		t.Fatalf("background call during interactive probe: err = %v, want ErrCircuitOpen", err)
	}
	close(intRelease)
	intDone.Wait()
	if snap := breaker.Snapshot(); snap.State != ai.CircuitHalfOpen || snap.ProbeInFlight {
		t.Fatalf("after interactive panic: snap = %+v, want half_open & ProbeInFlight=false", snap)
	}
}

func TestChatAskBypassesHalfOpenBackgroundProbe(t *testing.T) {
	clk := newFakeClock()
	breaker := ai.NewCircuitBreaker(ai.CircuitBreakerConfig{
		FailureThreshold: 1,
		OpenTimeout:      10 * time.Second,
		Now:              clk.Now,
	})

	bgStarted := make(chan struct{})
	bgRelease := make(chan struct{})
	var callNum atomic.Int32
	wrapped := breaker.Wrap(&namedStubModel{
		name: "deepseek-flash",
		fn: func(context.Context) (ai.Message, error) {
			switch callNum.Add(1) {
			case 1:
				return ai.Message{}, &ai.ModelError{Status: 503}
			case 2:
				close(bgStarted)
				<-bgRelease
				return ai.Message{Content: "bg ok"}, nil
			default:
				return ai.Message{Content: "你好，可以帮您查预约"}, nil
			}
		},
	})

	// 触发熔断并推进到半开，启动后台探测占槽。
	_, _ = wrapped.Chat(context.Background(), question, nil)
	clk.Advance(10 * time.Second)
	var bgWG sync.WaitGroup
	bgWG.Go(func() {
		_, _ = wrapped.Chat(context.Background(), question, nil)
	})
	<-bgStarted

	// 通过真实 ai.Chat.Ask 发起员工对话：自动带交互优先级，即使后台探测未返回也能直接成功。
	reg := ops.NewRegistry(nil, nil, clk.Now)
	chat := ai.NewChat(reg, func() ai.Model { return wrapped }, clk.Now, nil)
	ans, err := chat.Ask(context.Background(), ops.Caller{Name: "小王"}, nil, question)
	if err != nil || ans.Reply != "你好，可以帮您查预约" {
		t.Fatalf("Chat.Ask during half-open bg probe: ans=%+v err=%v", ans, err)
	}
	if breaker.State() != ai.CircuitClosed {
		t.Fatalf("state after Chat.Ask recovery = %v, want closed", breaker.State())
	}

	close(bgRelease)
	bgWG.Wait()
}
