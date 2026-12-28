package ai

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// CircuitState 是上游模型熔断器的当前状态。
type CircuitState int

const (
	// CircuitClosed 表示链路正常，所有调用放行。
	CircuitClosed CircuitState = iota
	// CircuitHalfOpen 表示冷却期满，仅放行单个探测请求验证上游是否恢复。
	CircuitHalfOpen
	// CircuitOpen 表示上游连续故障，所有调用立即快速失败而不访问上游。
	CircuitOpen
)

// String 返回熔断状态的低基数英文标识，供日志和指标使用。
func (s CircuitState) String() string {
	switch s {
	case CircuitClosed:
		return "closed"
	case CircuitHalfOpen:
		return "half_open"
	case CircuitOpen:
		return "open"
	default:
		return "unknown"
	}
}

// 熔断器环境变量与默认参数。
const (
	CircuitBreakerThresholdEnv      = "AI_CIRCUIT_BREAKER_THRESHOLD"
	CircuitBreakerOpenTimeoutEnv    = "AI_CIRCUIT_BREAKER_OPEN_TIMEOUT"
	CircuitBreakerMaxOpenTimeoutEnv = "AI_CIRCUIT_BREAKER_MAX_OPEN_TIMEOUT"

	DefaultCircuitFailureThreshold = 5
	DefaultCircuitOpenTimeout      = 30 * time.Second
	DefaultCircuitMaxOpenTimeout   = 5 * time.Minute
)

// ErrCircuitOpen 表示上游模型熔断器处于开启或半开探测占用状态，本次调用未发出。
var ErrCircuitOpen = errors.New("AI 暂时不可用，请稍后再试")

// CircuitOpenError 是 ErrCircuitOpen 的具体说明，携带预计可探测时刻与剩余冷却时长。
type CircuitOpenError struct {
	RetryAt    time.Time
	RetryAfter time.Duration
}

func (e *CircuitOpenError) Error() string { return ErrCircuitOpen.Error() }

// Is 让调用方同时能用 errors.Is(err, ErrCircuitOpen) 识别熔断，也能兼容既有的 errors.Is(err, ErrUnavailable)。
func (e *CircuitOpenError) Is(target error) bool {
	return target == ErrCircuitOpen || target == ErrUnavailable
}

// CircuitBreakerConfig 是上游模型熔断器的配置。
type CircuitBreakerConfig struct {
	// FailureThreshold 是关闭状态下连续上游故障达到多少次后触发熔断；<= 0 表示禁用熔断器。
	FailureThreshold int
	// OpenTimeout 是首次熔断的初始冷却时长；<= 0 时使用 DefaultCircuitOpenTimeout。
	OpenTimeout time.Duration
	// MaxOpenTimeout 是连续探测失败指数退避后的冷却上限；<= 0 时取 max(DefaultCircuitMaxOpenTimeout, OpenTimeout)，< OpenTimeout 时回退到 OpenTimeout。
	MaxOpenTimeout time.Duration
	// Now 是熔断冷却用的单调/实时时钟（不是业务时刻）；nil 时使用 time.Now。
	Now func() time.Time
	// OnStateChange 在熔断状态发生转换时于锁外回调；trips 为连续熔断次数，openFor 仅在切入 open 时非零。
	OnStateChange func(from, to CircuitState, trips int, openFor time.Duration)
	// OnReject 在请求被熔断器直接拒绝时于锁外回调。
	OnReject func(state CircuitState)
}

// CircuitBreakerConfigFromEnv 从环境变量解析上游模型熔断器配置；未设置时使用安全默认值，非法值返回错误。
func CircuitBreakerConfigFromEnv(getenv func(string) string) (CircuitBreakerConfig, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	cfg := CircuitBreakerConfig{
		FailureThreshold: DefaultCircuitFailureThreshold,
		OpenTimeout:      DefaultCircuitOpenTimeout,
		MaxOpenTimeout:   DefaultCircuitMaxOpenTimeout,
	}
	if raw := strings.TrimSpace(getenv(CircuitBreakerThresholdEnv)); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return CircuitBreakerConfig{}, fmt.Errorf("%s must be a non-negative integer (got %q)", CircuitBreakerThresholdEnv, raw)
		}
		cfg.FailureThreshold = n
	}
	openSet := false
	if raw := strings.TrimSpace(getenv(CircuitBreakerOpenTimeoutEnv)); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return CircuitBreakerConfig{}, fmt.Errorf("%s must be a positive duration (got %q)", CircuitBreakerOpenTimeoutEnv, raw)
		}
		cfg.OpenTimeout = d
		openSet = true
	}
	maxSet := false
	if raw := strings.TrimSpace(getenv(CircuitBreakerMaxOpenTimeoutEnv)); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return CircuitBreakerConfig{}, fmt.Errorf("%s must be a positive duration (got %q)", CircuitBreakerMaxOpenTimeoutEnv, raw)
		}
		cfg.MaxOpenTimeout = d
		maxSet = true
	}
	if openSet && !maxSet && cfg.OpenTimeout > cfg.MaxOpenTimeout {
		cfg.MaxOpenTimeout = cfg.OpenTimeout
	}
	if cfg.MaxOpenTimeout < cfg.OpenTimeout {
		return CircuitBreakerConfig{}, fmt.Errorf("%s (%v) must be >= %s (%v)",
			CircuitBreakerMaxOpenTimeoutEnv, cfg.MaxOpenTimeout, CircuitBreakerOpenTimeoutEnv, cfg.OpenTimeout)
	}
	return cfg, nil
}

// CircuitSnapshot 是熔断器某一时刻的只读状态快照。
type CircuitSnapshot struct {
	State               CircuitState
	ConsecutiveFailures int
	ConsecutiveTrips    int
	OpenUntil           time.Time
	ProbeInFlight       bool
}

// CircuitBreaker 是并发安全的上游模型三态自适应熔断器（closed → open → half_open → closed）。
// 上游持续 429/5xx/断连/超时时快速失败以防重试风暴，冷却后仅放行单个探测请求防惊群恢复。
type CircuitBreaker struct {
	mu                  sync.Mutex
	cfg                 CircuitBreakerConfig
	state               CircuitState
	consecutiveFailures int
	consecutiveTrips    int
	openUntil           time.Time
	probeInFlight       bool
}

// NewCircuitBreaker 构造一个上游模型熔断器；FailureThreshold <= 0 时返回 nil（禁用）。
func NewCircuitBreaker(cfg CircuitBreakerConfig) *CircuitBreaker {
	if cfg.FailureThreshold <= 0 {
		return nil
	}
	if cfg.OpenTimeout <= 0 {
		cfg.OpenTimeout = DefaultCircuitOpenTimeout
	}
	if cfg.MaxOpenTimeout <= 0 {
		cfg.MaxOpenTimeout = max(DefaultCircuitMaxOpenTimeout, cfg.OpenTimeout)
	} else if cfg.MaxOpenTimeout < cfg.OpenTimeout {
		cfg.MaxOpenTimeout = cfg.OpenTimeout
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time {
			return time.Now() //nolint:forbidigo // 熔断冷却用真实时钟，不是业务时刻。
		}
	}
	return &CircuitBreaker{
		cfg:   cfg,
		state: CircuitClosed,
	}
}

type circuitCallKey struct{}

// circuitCallScope 归并一次逻辑模型调用的多次重试：
// 重试循环内的失败不在每次尝试时累加熔断计数，仅在整个逻辑调用最终仍失败时计 1 次；
// 若中途某次重试成功则立即清零连续失败计数；半开探测仍立即结算以防占锁跨退避等待。
type circuitCallScope struct {
	mu            sync.Mutex
	breaker       *CircuitBreaker
	probeHandled  bool
	probeReopened bool
	finished      bool
}

func circuitCallFrom(ctx context.Context) *circuitCallScope {
	scope, _ := ctx.Value(circuitCallKey{}).(*circuitCallScope)
	return scope
}

func (s *circuitCallScope) recordDeferred(b *CircuitBreaker) {
	s.mu.Lock()
	s.breaker = b
	s.mu.Unlock()
}

func (s *circuitCallScope) clearDeferred() {
	s.mu.Lock()
	s.breaker = nil
	s.mu.Unlock()
}

func (s *circuitCallScope) markProbeOutcome(b *CircuitBreaker, reopened bool) {
	s.mu.Lock()
	s.breaker = b
	s.probeHandled = true
	if reopened {
		s.probeReopened = true
	}
	s.mu.Unlock()
}

func circuitProbeReopened(ctx context.Context) bool {
	scope := circuitCallFrom(ctx)
	if scope == nil {
		return false
	}
	scope.mu.Lock()
	defer scope.mu.Unlock()
	return scope.probeReopened
}

// BeginCircuitCall 为包含重试循环的一次逻辑模型调用开启熔断归并作用域：
// 循环内的多次上游失败不会叠加熔断计数，调用返回的 finish(ctx, finalErr) 在逻辑调用结束时最多计 1 次失败。
func BeginCircuitCall(ctx context.Context) (context.Context, func(ctx context.Context, finalErr error)) {
	scope := &circuitCallScope{}
	callCtx := context.WithValue(ctx, circuitCallKey{}, scope)
	finish := func(finishCtx context.Context, finalErr error) {
		scope.mu.Lock()
		if scope.finished {
			scope.mu.Unlock()
			return
		}
		scope.finished = true
		b := scope.breaker
		probeHandled := scope.probeHandled
		scope.mu.Unlock()

		if b == nil || probeHandled || finalErr == nil || errors.Is(finalErr, ErrCircuitOpen) {
			return
		}
		b.record(finishCtx, false, finalErr)
	}
	return callCtx, finish
}

// Wrap 用当前熔断器包装底层模型；熔断器为 nil 或底层模型为 nil 时原样返回。
func (b *CircuitBreaker) Wrap(inner Model) Model {
	if b == nil || inner == nil {
		return inner
	}
	return &circuitBreakerModel{breaker: b, inner: inner}
}

// State 返回熔断器当前有效状态（冷却期满时返回 CircuitHalfOpen）。
func (b *CircuitBreaker) State() CircuitState {
	return b.Snapshot().State
}

// Snapshot 返回熔断器当前的只读状态快照。
func (b *CircuitBreaker) Snapshot() CircuitSnapshot {
	if b == nil {
		return CircuitSnapshot{State: CircuitClosed}
	}
	now := b.cfg.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	state := b.state
	if state == CircuitOpen && !now.Before(b.openUntil) {
		state = CircuitHalfOpen
	}
	return CircuitSnapshot{
		State:               state,
		ConsecutiveFailures: b.consecutiveFailures,
		ConsecutiveTrips:    b.consecutiveTrips,
		OpenUntil:           b.openUntil,
		ProbeInFlight:       b.probeInFlight,
	}
}

func (b *CircuitBreaker) allow() (isProbe bool, err error) {
	now := b.cfg.Now()
	var (
		rejected   bool
		rejectFrom CircuitState
		changed    bool
		from, to   CircuitState
		trips      int
		retryAt    time.Time
		retryAfter time.Duration
	)

	b.mu.Lock()
	switch b.state {
	case CircuitClosed:
		// 正常放行。
	case CircuitOpen:
		if now.Before(b.openUntil) {
			rejected = true
			rejectFrom = CircuitOpen
			retryAt = b.openUntil
			retryAfter = b.openUntil.Sub(now)
		} else {
			from = CircuitOpen
			to = CircuitHalfOpen
			b.state = CircuitHalfOpen
			b.probeInFlight = true
			trips = b.consecutiveTrips
			changed = true
			isProbe = true
		}
	case CircuitHalfOpen:
		if b.probeInFlight {
			rejected = true
			rejectFrom = CircuitHalfOpen
			retryAt = now
		} else {
			b.probeInFlight = true
			isProbe = true
		}
	}
	b.mu.Unlock()

	if changed && b.cfg.OnStateChange != nil {
		b.cfg.OnStateChange(from, to, trips, 0)
	}
	if rejected {
		if b.cfg.OnReject != nil {
			b.cfg.OnReject(rejectFrom)
		}
		return false, &CircuitOpenError{RetryAt: retryAt, RetryAfter: retryAfter}
	}
	return isProbe, nil
}

// abortProbe 在底层调用发生 panic 时释放半开探测占位，避免熔断器卡死在 half_open。
func (b *CircuitBreaker) abortProbe(isProbe bool) {
	if !isProbe {
		return
	}
	b.mu.Lock()
	b.probeInFlight = false
	b.mu.Unlock()
}

func (b *CircuitBreaker) record(ctx context.Context, isProbe bool, err error) (reopened bool) {
	now := b.cfg.Now()
	var (
		changed  bool
		from, to CircuitState
		trips    int
		openFor  time.Duration
	)

	b.mu.Lock()
	switch {
	case err == nil:
		b.consecutiveFailures = 0
		if b.state != CircuitClosed {
			from = b.state
			to = CircuitClosed
			b.state = CircuitClosed
			b.consecutiveTrips = 0
			b.openUntil = time.Time{}
			b.probeInFlight = false
			changed = true
		} else if isProbe {
			b.probeInFlight = false
		}

	case !isCircuitFailure(ctx, err):
		// 调用方取消、业务额度用完、上下文超长或普通 4xx 参数错误不是上游故障，不计入熔断。
		if isProbe {
			b.probeInFlight = false
		}

	default:
		retryAfter := circuitRetryAfter(err)
		if isProbe || b.state == CircuitHalfOpen {
			b.probeInFlight = false
			b.consecutiveTrips++
			openFor = b.cooldownLocked(b.consecutiveTrips, retryAfter)
			from = b.state
			to = CircuitOpen
			b.state = CircuitOpen
			b.openUntil = now.Add(openFor)
			b.consecutiveFailures = 0
			trips = b.consecutiveTrips
			changed = true
			reopened = true
		} else if b.state == CircuitClosed {
			b.consecutiveFailures++
			if b.consecutiveFailures >= b.cfg.FailureThreshold {
				b.consecutiveTrips++
				openFor = b.cooldownLocked(b.consecutiveTrips, retryAfter)
				from = CircuitClosed
				to = CircuitOpen
				b.state = CircuitOpen
				b.openUntil = now.Add(openFor)
				b.consecutiveFailures = 0
				trips = b.consecutiveTrips
				changed = true
			}
		}
	}
	b.mu.Unlock()

	if changed && b.cfg.OnStateChange != nil {
		b.cfg.OnStateChange(from, to, trips, openFor)
	}
	return reopened
}

func (b *CircuitBreaker) cooldownLocked(trips int, retryAfter time.Duration) time.Duration {
	cooldown := b.cfg.OpenTimeout
	for i := 1; i < trips; i++ {
		if cooldown >= b.cfg.MaxOpenTimeout/2 {
			cooldown = b.cfg.MaxOpenTimeout
			break
		}
		cooldown *= 2
	}
	if cooldown > b.cfg.MaxOpenTimeout {
		cooldown = b.cfg.MaxOpenTimeout
	}
	if retryAfter > cooldown {
		cooldown = min(retryAfter, b.cfg.MaxOpenTimeout)
	}
	return cooldown
}

func circuitRetryAfter(err error) time.Duration {
	var modelErr *ModelError
	if errors.As(err, &modelErr) && modelErr.RetryAfter > 0 {
		return modelErr.RetryAfter
	}
	return 0
}

// isCircuitFailure 区分上游服务故障（429、5xx、断连/上游超时、响应畸形）与调用方/业务错误（调用方取消、额度用完、上下文超长、4xx 请求错误）。
func isCircuitFailure(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if errors.Is(err, ErrDailyLimit) || errors.Is(err, ErrNotConfigured) || errors.Is(err, ErrCircuitOpen) || errors.Is(err, context.Canceled) {
		return false
	}
	var modelErr *ModelError
	if errors.As(err, &modelErr) {
		if modelErr.ContextTooLong {
			return false
		}
		if modelErr.Status != 0 {
			return modelErr.Status == 429 || (modelErr.Status >= 500 && modelErr.Status <= 599)
		}
		return true
	}
	return errors.Is(err, ErrMalformedResponse) || errors.Is(err, ErrUnavailable) || errors.Is(err, ErrTimeout) || errors.Is(err, context.DeadlineExceeded)
}

type circuitBreakerModel struct {
	breaker *CircuitBreaker
	inner   Model
}

func (m *circuitBreakerModel) ModelName() string { return ModelName(m.inner) }

func (m *circuitBreakerModel) Chat(ctx context.Context, messages []Message, tools []ops.Tool) (Message, error) {
	isProbe, err := m.breaker.allow()
	if err != nil {
		return Message{}, err
	}
	completed := false
	defer func() {
		if !completed {
			m.breaker.abortProbe(isProbe)
		}
	}()
	msg, err := m.inner.Chat(ctx, messages, tools)
	completed = true
	scope := circuitCallFrom(ctx)
	if scope == nil {
		m.breaker.record(ctx, isProbe, err)
		return msg, err
	}
	if isProbe {
		reopened := m.breaker.record(ctx, true, err)
		scope.markProbeOutcome(m.breaker, reopened)
		return msg, err
	}
	if err == nil {
		scope.clearDeferred()
		m.breaker.record(ctx, false, nil)
		return msg, err
	}
	if isCircuitFailure(ctx, err) {
		scope.recordDeferred(m.breaker)
	}
	return msg, err
}
