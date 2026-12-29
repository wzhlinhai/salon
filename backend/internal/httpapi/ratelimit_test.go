package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/httpapi"
	"github.com/wzhlinhai/salon/backend/internal/miniprogram"
)

func postJSON(handler http.Handler, path, body, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertRateLimited(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("got status %d, want 429 (body: %s)", rec.Code, rec.Body.String())
	}
	var body struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode 429 body: %v (%s)", err, rec.Body.String())
	}
	if body.Detail != "请求过于频繁，请稍后再试" {
		t.Fatalf("got detail %q, want %q", body.Detail, "请求过于频繁，请稍后再试")
	}
}

func TestStaffLoginRateLimitByIPAndWindow(t *testing.T) {
	var now atomic.Int64
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	now.Store(base.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()) }

	var calls atomic.Int32
	e, _ := httpapi.New(nil, httpapi.Config{
		Now: clock,
		Login: func(ctx context.Context, account, password string) (string, error) {
			calls.Add(1)
			return "tok", nil
		},
		LoginRateLimit: &httpapi.LoginRateLimitConfig{
			Max:    2,
			Window: time.Minute,
		},
	})

	payload := `{"account":"boss","password":"secret"}`
	// 同一 IP 不同源端口应共享额度。
	if rec := postJSON(e, "/api/auth/login", payload, "10.0.0.1:1111"); rec.Code != http.StatusOK {
		t.Fatalf("1st request: got %d %s", rec.Code, rec.Body.String())
	}
	if rec := postJSON(e, "/api/auth/login", payload, "10.0.0.1:2222"); rec.Code != http.StatusOK {
		t.Fatalf("2nd request: got %d %s", rec.Code, rec.Body.String())
	}
	assertRateLimited(t, postJSON(e, "/api/auth/login", payload, "10.0.0.1:3333"))
	if got := calls.Load(); got != 2 {
		t.Fatalf("login handler called %d times, want 2 (must stop before argon2/DB)", got)
	}

	// 另一 IP 不受影响。
	if rec := postJSON(e, "/api/auth/login", payload, "10.0.0.2:4444"); rec.Code != http.StatusOK {
		t.Fatalf("other IP request: got %d %s", rec.Code, rec.Body.String())
	}

	// 窗口过期后恢复。
	now.Store(base.Add(time.Minute).UnixNano())
	if rec := postJSON(e, "/api/auth/login", payload, "10.0.0.1:5555"); rec.Code != http.StatusOK {
		t.Fatalf("after window reset: got %d %s", rec.Code, rec.Body.String())
	}
}

func TestCustomerLoginRateLimitIsolatedAndIPv6(t *testing.T) {
	var now atomic.Int64
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	now.Store(base.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()) }

	var customerCalls atomic.Int32
	e, _ := httpapi.New(nil, httpapi.Config{
		Now: clock,
		Login: func(ctx context.Context, account, password string) (string, error) {
			return "tok", nil
		},
		CustomerLogin: func(ctx context.Context, storeID uuid.UUID, code, phoneCode string) (miniprogram.LoginResult, error) {
			customerCalls.Add(1)
			return miniprogram.LoginResult{NeedPhone: true}, nil
		},
		LoginRateLimit: &httpapi.LoginRateLimitConfig{
			Max:    2,
			Window: time.Minute,
		},
	})

	storeID := uuid.NewString()
	custPayload := `{"store_id":"` + storeID + `","code":"wx-code"}`
	// IPv6 同一地址不同端口应共享额度。
	if rec := postJSON(e, "/api/customer/login", custPayload, "[2001:db8::1]:1001"); rec.Code != http.StatusOK {
		t.Fatalf("1st customer request: got %d %s", rec.Code, rec.Body.String())
	}
	if rec := postJSON(e, "/api/customer/login", custPayload, "[2001:db8::1]:1002"); rec.Code != http.StatusOK {
		t.Fatalf("2nd customer request: got %d %s", rec.Code, rec.Body.String())
	}
	assertRateLimited(t, postJSON(e, "/api/customer/login", custPayload, "[2001:db8::1]:1003"))
	if got := customerCalls.Load(); got != 2 {
		t.Fatalf("customer login handler called %d times, want 2 (must stop before WeChat)", got)
	}

	// 同一 IP 下员工登录不受顾客登录限流影响。
	if rec := postJSON(e, "/api/auth/login", `{"account":"boss","password":"secret"}`, "[2001:db8::1]:1004"); rec.Code != http.StatusOK {
		t.Fatalf("staff login from same IP: got %d %s", rec.Code, rec.Body.String())
	}

	// 窗口过期后恢复。
	now.Store(base.Add(time.Minute).UnixNano())
	if rec := postJSON(e, "/api/customer/login", custPayload, "[2001:db8::1]:1005"); rec.Code != http.StatusOK {
		t.Fatalf("customer login after window: got %d %s", rec.Code, rec.Body.String())
	}
}

func TestLoginRateLimitDefaultsAreLenient(t *testing.T) {
	e, _ := httpapi.New(nil, httpapi.Config{
		Login: func(ctx context.Context, account, password string) (string, error) {
			return "tok", nil
		},
	})

	payload := `{"account":"boss","password":"secret"}`
	for i := range 30 {
		if rec := postJSON(e, "/api/auth/login", payload, "192.168.1.10:5000"); rec.Code != http.StatusOK {
			t.Fatalf("default limit blocked normal store login #%d: %d %s", i+1, rec.Code, rec.Body.String())
		}
	}
}

func TestLoginRateLimitTrustedProxiesXFF(t *testing.T) {
	proxyPrefix := netip.MustParsePrefix("172.20.0.0/16")
	e, _ := httpapi.New(nil, httpapi.Config{
		Login: func(ctx context.Context, account, password string) (string, error) {
			return "tok", nil
		},
		LoginRateLimit: &httpapi.LoginRateLimitConfig{
			Max:            1,
			Window:         time.Minute,
			TrustedProxies: []netip.Prefix{proxyPrefix},
		},
	})
	postXFF := func(remoteAddr, xff string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"account":"boss","password":"secret"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}

	// 来自 Caddy（受信代理）的两位不同客户各自拥有独立额度，即使攻击者伪造最左端 IP。
	if rec := postXFF("172.20.0.5:4321", "9.9.9.9, 203.0.113.10"); rec.Code != http.StatusOK {
		t.Fatalf("client A behind proxy: %d %s", rec.Code, rec.Body.String())
	}
	assertRateLimited(t, postXFF("172.20.0.5:4322", "8.8.8.8, 203.0.113.10"))
	if rec := postXFF("172.20.0.5:4323", "203.0.113.20"); rec.Code != http.StatusOK {
		t.Fatalf("client B behind proxy should not be blocked by client A: %d %s", rec.Code, rec.Body.String())
	}

	// 非受信直连来源忽略 X-Forwarded-For，防止伪造头绕过限流。
	if rec := postXFF("198.51.100.7:5000", "203.0.113.30"); rec.Code != http.StatusOK {
		t.Fatalf("untrusted 1st request: %d %s", rec.Code, rec.Body.String())
	}
	assertRateLimited(t, postXFF("198.51.100.7:5001", "203.0.113.31"))
}

func TestLoginRateLimitCapsBucketsAndSetsRetryAfter(t *testing.T) {
	var now atomic.Int64
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	now.Store(base.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()) }

	e, _ := httpapi.New(nil, httpapi.Config{
		Now: clock,
		Login: func(ctx context.Context, account, password string) (string, error) {
			return "tok", nil
		},
		LoginRateLimit: &httpapi.LoginRateLimitConfig{
			Max:        1,
			Window:     time.Minute,
			MaxBuckets: 2,
		},
	})

	payload := `{"account":"boss","password":"secret"}`
	if rec := postJSON(e, "/api/auth/login", payload, "10.0.1.1:1001"); rec.Code != http.StatusOK {
		t.Fatalf("ip1: got %d", rec.Code)
	}
	if rec := postJSON(e, "/api/auth/login", payload, "10.0.1.2:1002"); rec.Code != http.StatusOK {
		t.Fatalf("ip2: got %d", rec.Code)
	}
	// 桶数达到上限后，新的未知 IP 被拒绝，防止洪泛耗尽内存；返回 Retry-After。
	capped := postJSON(e, "/api/auth/login", payload, "10.0.1.3:1003")
	assertRateLimited(t, capped)
	if got := capped.Header().Get("Retry-After"); got != "60" {
		t.Fatalf("capped Retry-After = %q, want 60", got)
	}

	// 推进 20 秒后，已追踪的 IP 超限时 Retry-After 反映剩余窗口秒数。
	now.Store(base.Add(20 * time.Second).UnixNano())
	limited := postJSON(e, "/api/auth/login", payload, "10.0.1.1:1004")
	assertRateLimited(t, limited)
	if got := limited.Header().Get("Retry-After"); got != "40" {
		t.Fatalf("existing IP Retry-After = %q, want 40", got)
	}

	// 窗口过期后触发清理，新 IP 重新获得额度。
	now.Store(base.Add(time.Minute).UnixNano())
	if rec := postJSON(e, "/api/auth/login", payload, "10.0.1.3:1005"); rec.Code != http.StatusOK {
		t.Fatalf("ip3 after window expiry: got %d %s", rec.Code, rec.Body.String())
	}
}

func TestLoginRateLimitCanonicalizesIPv4MappedIPv6(t *testing.T) {
	proxyPrefix := netip.MustParsePrefix("172.20.0.0/16")
	e, _ := httpapi.New(nil, httpapi.Config{
		Login: func(ctx context.Context, account, password string) (string, error) {
			return "tok", nil
		},
		LoginRateLimit: &httpapi.LoginRateLimitConfig{
			Max:            1,
			Window:         time.Minute,
			TrustedProxies: []netip.Prefix{proxyPrefix},
		},
	})
	payload := `{"account":"boss","password":"secret"}`
	// 直连时 IPv4 与 IPv4-mapped IPv6 归一化到同一桶。
	if rec := postJSON(e, "/api/auth/login", payload, "[::ffff:192.0.2.10]:1001"); rec.Code != http.StatusOK {
		t.Fatalf("mapped direct: got %d", rec.Code)
	}
	assertRateLimited(t, postJSON(e, "/api/auth/login", payload, "192.0.2.10:1002"))

	// 经受信代理的 X-Forwarded-For 同样归一化。
	postXFF := func(xff string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "172.20.0.9:4321"
		req.Header.Set("X-Forwarded-For", xff)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	if rec := postXFF("::ffff:203.0.113.55"); rec.Code != http.StatusOK {
		t.Fatalf("mapped XFF: got %d", rec.Code)
	}
	assertRateLimited(t, postXFF("203.0.113.55"))
}
