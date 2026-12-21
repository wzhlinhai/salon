package httpapi

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/labstack/echo/v5"
)

const (
	// DefaultLoginRateLimitMax 是单 IP 在单个限流窗口内默认允许的最大登录请求数（宽松值，避免误伤同一收银机多人轮流登录）。
	DefaultLoginRateLimitMax = 60
	// DefaultLoginRateLimitWindow 是登录按 IP 限流的默认时间窗口。
	DefaultLoginRateLimitWindow = time.Minute
	// loginRateLimitSweepThreshold 是触发惰性清理过期桶的最小键数量。
	loginRateLimitSweepThreshold = 1024
	// loginRateLimitDetail 是超过 IP 限流阈值时返回的 429 提示文字。
	loginRateLimitDetail = "请求过于频繁，请稍后再试"
)

// LoginRateLimitConfig 配置登录接口（员工登录与顾客登录）按 IP 限流的阈值与窗口。
type LoginRateLimitConfig struct {
	// Max 是单 IP 在窗口内允许的最大请求数；小于等于 0 时使用 DefaultLoginRateLimitMax。
	Max int
	// Window 是限流窗口时长；小于等于 0 时使用 DefaultLoginRateLimitWindow。
	Window time.Duration
	// Now 提供当前时刻；nil 时使用 httpapi.Config.Now（再回退到 time.Now）。
	Now func() time.Time
}

type rateWindow struct {
	count   int
	resetAt time.Time
}

type ipRateLimiter struct {
	max       int
	window    time.Duration
	now       func() time.Time
	mu        sync.Mutex
	buckets   map[string]rateWindow
	lastSweep time.Time
}

func newIPRateLimiter(maxReqs int, window time.Duration, now func() time.Time) *ipRateLimiter {
	if maxReqs <= 0 {
		maxReqs = DefaultLoginRateLimitMax
	}
	if window <= 0 {
		window = DefaultLoginRateLimitWindow
	}
	if now == nil {
		now = time.Now
	}
	return &ipRateLimiter{
		max:     maxReqs,
		window:  window,
		now:     now,
		buckets: make(map[string]rateWindow),
	}
}

func (l *ipRateLimiter) allow(ip string) bool {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.buckets) >= loginRateLimitSweepThreshold && now.Sub(l.lastSweep) >= l.window {
		for k, b := range l.buckets {
			if !now.Before(b.resetAt) {
				delete(l.buckets, k)
			}
		}
		l.lastSweep = now
	}

	b, ok := l.buckets[ip]
	if !ok || !now.Before(b.resetAt) {
		l.buckets[ip] = rateWindow{count: 1, resetAt: now.Add(l.window)}
		return true
	}
	if b.count >= l.max {
		return false
	}
	b.count++
	l.buckets[ip] = b
	return true
}

func clientIP(r *http.Request) string {
	addr := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

type tooManyRequestsBody struct {
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func loginRateLimitMiddleware(staffLimiter, customerLimiter *ipRateLimiter) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			req := c.Request()
			if req.Method != http.MethodPost {
				return next(c)
			}
			var limiter *ipRateLimiter
			switch req.URL.Path {
			case "/api/auth/login":
				limiter = staffLimiter
			case "/api/customer/login":
				limiter = customerLimiter
			default:
				return next(c)
			}
			if !limiter.allow(clientIP(req)) {
				return c.JSON(http.StatusTooManyRequests, tooManyRequestsBody{
					Title:  http.StatusText(http.StatusTooManyRequests),
					Status: http.StatusTooManyRequests,
					Detail: loginRateLimitDetail,
				})
			}
			return next(c)
		}
	}
}
