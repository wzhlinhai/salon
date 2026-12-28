package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func portOf(rawURL string) string {
	u, _ := url.Parse(rawURL)
	return u.Port()
}

// connect 对代理发一个 CONNECT，返回状态码和已建立的连接（状态码不是 200 时连接已无用）。
func connect(t *testing.T, proxyURL, target string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(proxyURL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_, _ = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, conn, r
}

func resolveTo(ips ...string) func(context.Context, string) ([]net.IPAddr, error) {
	return func(context.Context, string) ([]net.IPAddr, error) {
		var out []net.IPAddr
		for _, ip := range ips {
			out = append(out, net.IPAddr{IP: net.ParseIP(ip)})
		}
		return out, nil
	}
}

func TestAllowsMatchesDomainAndSubdomainsOnly(t *testing.T) {
	p := newProxy([]string{"Merchant.Test.", " ", "other.example"})
	for host, want := range map[string]bool{
		"merchant.test":          true,
		"MERCHANT.test:8080":     true,
		"www.merchant.test":      true,
		"merchant.test.":         true,
		"evilmerchant.test":      false,
		"merchant.test.evil.com": false,
		"other.example:443":      true,
		"example":                false,
		"":                       false,
		"10.0.0.1":               false,
	} {
		if got := p.allows(host); got != want {
			t.Errorf("allows(%q) = %v, want %v", host, got, want)
		}
	}
	if newProxy(nil).allows("merchant.test") {
		t.Error("an empty allow list must allow nothing")
	}
}

// 白名单里的名字解析到回环地址也不转发：免得它被用来碰代理自己或宿主机上的服务。
func TestProxyRefusesAllowedNamesThatResolveToLoopback(t *testing.T) {
	hit := false
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer backend.Close()
	p := newProxy([]string{"127.0.0.1"})
	p.httpPorts = []string{portOf(backend.URL)}
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, backend.URL+"/", nil))
	if hit || rec.Code != http.StatusBadGateway {
		t.Errorf("status = %d, backend hit = %v, want 502 and no request to the loopback server", rec.Code, hit)
	}
}

func TestProxyRefusesDomainsOutsideTheAllowList(t *testing.T) {
	hit := false
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer backend.Close()
	rec := httptest.NewRecorder()
	newProxy([]string{"merchant.test"}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, backend.URL+"/", nil))
	// rejection-detail: the proxy's refusal text is the response body, compared on this line.
	if hit || rec.Code != http.StatusForbidden || rec.Body.String() != "domain not allowed\n" {
		t.Errorf("status = %d body = %q hit = %v, want 403 domain not allowed", rec.Code, rec.Body.String(), hit)
	}
}

// CONNECT（HTTPS 的通路）：白名单内的域名建起隧道并转发字节，白名单外的 403。
func TestConnectTunnelsAllowedDomainsAndRefusesOthers(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = echo.Close() }()
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(conn, conn); _ = conn.Close() }()
		}
	}()
	p := newProxy([]string{"merchant.test"})
	p.lookup = resolveTo("127.0.0.1")
	p.ipBlocked = func(net.IP) bool { return false } // 回环只在这个测试里放开，好让隧道有地方可连
	p.connectPorts = []string{portOf("http://" + echo.Addr().String())}
	srv := httptest.NewServer(p)
	defer srv.Close()

	status, conn, r := connect(t, srv.URL, "merchant.test:"+portOf("http://"+echo.Addr().String()))
	if status != http.StatusOK {
		t.Fatalf("CONNECT to an allowed domain = %d, want 200", status)
	}
	_, _ = conn.Write([]byte("ping\n"))
	if line, err := r.ReadString('\n'); err != nil || line != "ping\n" {
		t.Errorf("tunnel echoed %q, %v", line, err)
	}
	if status, _, _ := connect(t, srv.URL, "other.test:"+portOf("http://"+echo.Addr().String())); status != http.StatusForbidden {
		t.Errorf("CONNECT to a domain outside the allow list = %d, want 403", status)
	}
}

// CONNECT 只放行 443；普通 HTTP 只放行 80 和 443（-http-ports 可改）。
func TestOnlyListedPortsAreAllowed(t *testing.T) {
	srv := httptest.NewServer(newProxy([]string{"merchant.test"}))
	defer srv.Close()
	for _, target := range []string{"merchant.test:22", "merchant.test:6379", "merchant.test:8443"} {
		if status, _, _ := connect(t, srv.URL, target); status != http.StatusForbidden {
			t.Errorf("CONNECT %s = %d, want 403", target, status)
		}
	}
	rec := httptest.NewRecorder()
	newProxy([]string{"merchant.test"}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://merchant.test:8080/", nil))
	// rejection-detail: the proxy's refusal text is the response body, compared on this line.
	if rec.Code != http.StatusForbidden || rec.Body.String() != "port not allowed\n" {
		t.Errorf("HTTP to port 8080 = %d %q, want 403 port not allowed", rec.Code, rec.Body.String())
	}
}

// 白名单域名解析到私网、回环、链路本地、ULA、未指定地址：拒绝，不连。
func TestProxyRefusesAddressesInPrivateRanges(t *testing.T) {
	for _, ip := range []string{"10.0.0.5", "172.16.3.4", "192.168.1.1", "100.64.0.9", "127.0.0.1", "169.254.169.254", "fc00::1", "fd12:3456::1", "::1", "fe80::1", "0.0.0.0", "::"} {
		p := newProxy([]string{"merchant.test"})
		p.lookup = resolveTo(ip)
		if conn, err := p.dial(context.Background(), "tcp", "merchant.test:443"); err == nil || !strings.Contains(err.Error(), "not allowed") {
			if conn != nil {
				_ = conn.Close()
			}
			t.Errorf("a name resolving to %s was not refused: %v", ip, err)
		}
	}
	// 解析结果里只要混着一个被拒的地址就拒绝；公网地址不被拒。
	for ips, blocked := range map[string]bool{"93.184.216.34": false, "2606:2800:220:1::1": false} {
		if got := blockedIP(net.ParseIP(ips), false); got != blocked {
			t.Errorf("blockedIP(%s) = %v", ips, got)
		}
	}
	p := newProxy([]string{"merchant.test"})
	p.lookup = resolveTo("93.184.216.34", "10.0.0.5")
	if _, err := p.dial(context.Background(), "tcp", "merchant.test:443"); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("a mixed answer was not refused: %v", err)
	}
	// -allow-private 只放开私网，回环照拒。
	if blockedIP(net.ParseIP("10.0.0.5"), true) || !blockedIP(net.ParseIP("127.0.0.1"), true) || !blockedIP(net.ParseIP("169.254.169.254"), true) {
		t.Error("allow-private must open private ranges only")
	}
}

// 转发普通 HTTP 请求时不带逐跳头。
func TestHopByHopHeadersAreNotForwarded(t *testing.T) {
	var got http.Header
	backend := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
	defer backend.Close()
	p := newProxy([]string{"127.0.0.1"})
	p.httpPorts = []string{portOf(backend.URL)}
	p.ipBlocked = func(net.IP) bool { return false }
	req := httptest.NewRequest(http.MethodGet, backend.URL+"/", nil)
	req.Header.Set("Proxy-Authorization", "Basic eA==")
	req.Header.Set("Connection", "X-Hop")
	req.Header.Set("X-Hop", "1")
	req.Header.Set("X-Keep", "1")
	p.ServeHTTP(httptest.NewRecorder(), req)
	if got == nil || got.Get("Proxy-Authorization") != "" || got.Get("X-Hop") != "" || got.Get("X-Keep") != "1" {
		t.Errorf("forwarded headers = %v", got)
	}
}

// 额外拦截 0.0.0.0/8、组播、广播、IPv4 映射的 IPv6 地址以及非法空地址。
func TestProxyRefusesExtraReservedAndMappedAddresses(t *testing.T) {
	alwaysBlocked := []string{
		"0.0.0.1", "0.255.255.254",
		"224.0.0.1", "239.255.255.250", "255.255.255.255",
		"ff02::1", "ff05::1",
		"::ffff:127.0.0.1", "::ffff:0.1.2.3", "::ffff:169.254.169.254", "::ffff:224.0.0.1", "::ffff:255.255.255.255",
	}
	for _, raw := range alwaysBlocked {
		ip := net.ParseIP(raw)
		if !blockedIP(ip, false) || !blockedIP(ip, true) {
			t.Errorf("blockedIP(%s) must be true regardless of allowPrivate", raw)
		}
	}
	for _, raw := range []string{"::ffff:10.0.0.5", "::ffff:100.64.0.9"} {
		ip := net.ParseIP(raw)
		if !blockedIP(ip, false) {
			t.Errorf("blockedIP(%s, false) = false, want true", raw)
		}
		if blockedIP(ip, true) {
			t.Errorf("blockedIP(%s, true) = true, want false", raw)
		}
	}
	if !blockedIP(nil, true) || !blockedIP(net.IP{1, 2, 3}, true) {
		t.Error("invalid or nil IP must be blocked")
	}
}

// 解析返回多个已放行地址时，首个地址连不上会按顺序回退到下一个，不再重新做 DNS 解析。
func TestProxyDialFallsBackAcrossResolvedIPs(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		if conn, err := ln.Accept(); err == nil {
			_ = conn.Close()
		}
	}()
	// 先给不可达的 IPv6 回环（::1 上没有监听该端口），再给可达的 127.0.0.1。
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	lookups := 0
	p := newProxy([]string{"merchant.test"})
	p.ipBlocked = func(net.IP) bool { return false }
	p.lookup = func(context.Context, string) ([]net.IPAddr, error) {
		lookups++
		return []net.IPAddr{{IP: net.ParseIP("::1")}, {IP: net.ParseIP("127.0.0.1")}}, nil
	}
	conn, err := p.dial(context.Background(), "tcp", "merchant.test:"+port)
	if err != nil {
		t.Fatalf("dial fallback failed: %v", err)
	}
	_ = conn.Close()
	if lookups != 1 {
		t.Fatalf("lookups = %d, want 1 (must not re-resolve DNS on fallback)", lookups)
	}
}

// 客户端把 CONNECT 请求头与后续隧道首包合并发出时，Hijack 缓冲里的字节不会丢失，且半关闭后仍能读完上游响应。
func TestConnectPreservesPipelinedClientBytesAndHalfClose(t *testing.T) {
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upstream.Close() }()
	go func() {
		conn, err := upstream.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		got, _ := io.ReadAll(conn)
		_, _ = conn.Write([]byte("echo:" + string(got)))
	}()

	port := portOf("http://" + upstream.Addr().String())
	p := newProxy([]string{"merchant.test"})
	p.lookup = resolveTo("127.0.0.1")
	p.ipBlocked = func(net.IP) bool { return false }
	p.connectPorts = []string{port}
	srv := httptest.NewServer(p)
	defer srv.Close()

	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// 一次性写入 CONNECT 请求头与紧随其后的首包，让 net/http 在 Hijack 前把首包读进缓冲。
	target := "merchant.test:" + port
	_, err = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\npipelined-client-hello", target, target)
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	// 隧道建立后客户端半关闭写端，验证上游完整收到首包且回传响应不被截断。
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
	body, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "echo:pipelined-client-hello" {
		t.Fatalf("tunnel body = %q, want %q", string(body), "echo:pipelined-client-hello")
	}
}

func TestParseListTrimsWhitespace(t *testing.T) {
	got := parseList(" 80, , 443 , ")
	if len(got) != 2 || got[0] != "80" || got[1] != "443" {
		t.Fatalf("parseList = %q, want [80 443]", got)
	}
}
