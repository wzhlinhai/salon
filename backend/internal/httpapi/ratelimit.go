package httpapi

import (
	"net"
	"net/http"
	"net/netip"
	"strconv"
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
	// DefaultLoginRateLimitMaxBuckets 是单个登录限流器内存中允许追踪的最大独立 IP 桶数量，防止分布式洪泛耗尽内存。
	DefaultLoginRateLimitMaxBuckets = 65536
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
	// MaxBuckets 是内存里允许同时追踪的最大独立 IP 桶数；小于等于 0 时使用 DefaultLoginRateLimitMaxBuckets。
	MaxBuckets int
	// Now 提供当前时刻；nil 时使用 httpapi.Config.Now（再回退到 time.Now）。
	Now func() time.Time
	// TrustedProxies 是允许解析 X-Forwarded-For 的反向代理网段（如 Caddy 所在的 Docker 内网 CIDR）。
	// 为空时不信任任何转发头，直接使用 RemoteAddr，避免客户端伪造 IP。
	TrustedProxies []netip.Prefix
}

type rateWindow struct {
	count   int
	resetAt time.Time
}

type ipRateLimiter struct {
	max        int
	window     time.Duration
	maxBuckets int
	now        func() time.Time
	mu         sync.Mutex
	buckets    map[string]rateWindow
	lastSweep  time.Time
}

func newIPRateLimiter(maxReqs int, window time.Duration, maxBuckets int, now func() time.Time) *ipRateLimiter {
	if maxReqs <= 0 {
		maxReqs = DefaultLoginRateLimitMax
	}
	if window <= 0 {
		window = DefaultLoginRateLimitWindow
	}
	if maxBuckets <= 0 {
		maxBuckets = DefaultLoginRateLimitMaxBuckets
	}
	return &ipRateLimiter{
		max:        maxReqs,
		window:     window,
		maxBuckets: maxBuckets,
		now:        now,
		buckets:    make(map[string]rateWindow),
	}
}

func (l *ipRateLimiter) sweepExpiredLocked(now time.Time) {
	for k, b := range l.buckets {
		if !now.Before(b.resetAt) {
			delete(l.buckets, k)
		}
	}
	l.lastSweep = now
}

func (l *ipRateLimiter) allow(ip string) (bool, time.Duration) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.lastSweep.IsZero() {
		l.lastSweep = now
	} else if len(l.buckets) >= loginRateLimitSweepThreshold && now.Sub(l.lastSweep) >= l.window {
		l.sweepExpiredLocked(now)
	}

	if b, ok := l.buckets[ip]; ok {
		if !now.Before(b.resetAt) {
			l.buckets[ip] = rateWindow{count: 1, resetAt: now.Add(l.window)}
			return true, 0
		}
		if b.count >= l.max {
			return false, b.resetAt.Sub(now)
		}
		b.count++
		l.buckets[ip] = b
		return true, 0
	}

	if len(l.buckets) >= l.maxBuckets {
		l.sweepExpiredLocked(now)
		if len(l.buckets) >= l.maxBuckets {
			return false, l.window
		}
	}
	l.buckets[ip] = rateWindow{count: 1, resetAt: now.Add(l.window)}
	return true, 0
}

func clientIP(r *http.Request, trustedProxies []netip.Prefix) string {
	remote := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	remoteAddr, err := netip.ParseAddr(remote)
	if err != nil {
		return remote
	}
	remoteCanonical := remoteAddr.Unmap().String()
	if !isTrustedProxy(remoteAddr, trustedProxies) {
		return remoteCanonical
	}
	// 从右往左扫描 X-Forwarded-For，跳过受信代理跳，取第一个非受信客户端 IP，防止伪造最左端。
	var parts []string
	for _, raw := range r.Header.Values("X-Forwarded-For") {
		for _, p := range strings.Split(raw, ",") {
			if s := strings.TrimSpace(p); s != "" {
				parts = append(parts, s)
			}
		}
	}
	for i := len(parts) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(parts[i])
		if err != nil {
			break
		}
		if !isTrustedProxy(addr, trustedProxies) {
			return addr.Unmap().String()
		}
	}
	return remoteCanonical
}

func retryAfterSeconds(d time.Duration) string {
	secs := int((d + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	return strconv.Itoa(secs)
}

func isTrustedProxy(addr netip.Addr, trusted []netip.Prefix) bool {
	addr = addr.Unmap()
	for _, p := range trusted {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

type tooManyRequestsBody struct {
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func loginRateLimitMiddleware(staffLimiter, customerLimiter *ipRateLimiter, trustedProxies []netip.Prefix) echo.MiddlewareFunc {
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
			if allowed, retryAfter := limiter.allow(clientIP(req, trustedProxies)); !allowed {
				c.Response().Header().Set("Retry-After", retryAfterSeconds(retryAfter))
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
