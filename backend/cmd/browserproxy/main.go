// browserproxy 是 AI 浏览器的出站代理（ADR-0017）：浏览器容器只连得到它，它只放行白名单里的域名，拒绝的请求记一行日志。
//
//	browserproxy -listen :3128 -allow a.example,b.example   起代理；域名本身和它的子域名放行，白名单为空则全部拒绝
//	browserproxy -probe 地址                                 探测能否连上这个 TCP 地址：能连退出码 0，连不上 1（容器里没有 shell）
//
// 端口：CONNECT（HTTPS）只放行 -connect-ports（默认 443）；普通 HTTP 只放行 -http-ports（默认 80,443）。
// 解析出的地址是回环、私网（RFC1918、IPv6 ULA）、100.64/10、链路本地（含云元数据地址）或未指定地址的一律拒绝并记日志，免得白名单域名被用来碰代理自己、宿主机或内网的服务；
// 先解析、检查，再按解析出的 IP 连接，不会在检查和连接之间重新解析（防 DNS 重绑定）。-allow-private 只放开私网和 100.64/10（开发时假商家后台在私网里），其余照拒。
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

func main() {
	listen := flag.String("listen", "", "代理的监听地址")
	allow := flag.String("allow", "", "放行的域名，逗号分隔")
	probe := flag.String("probe", "", "探测能否连上这个 TCP 地址")
	httpPorts := flag.String("http-ports", "80,443", "普通 HTTP 请求放行的端口，逗号分隔")
	connectPorts := flag.String("connect-ports", "443", "CONNECT（HTTPS、WebSocket）放行的端口，逗号分隔")
	allowPrivate := flag.Bool("allow-private", false, "放行解析到私网地址的域名（只用于开发）")
	flag.Parse()
	if *probe != "" {
		conn, err := (&net.Dialer{Timeout: 3 * time.Second}).Dial("tcp", *probe)
		if err != nil {
			os.Exit(1)
		}
		_ = conn.Close()
		return
	}
	if *listen == "" {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p := newProxy(parseList(*allow))
	p.httpPorts = parseList(*httpPorts)
	p.connectPorts = parseList(*connectPorts)
	if *allowPrivate {
		p.ipBlocked = func(ip net.IP) bool { return blockedIP(ip, true) }
	}
	srv := &http.Server{Addr: *listen, Handler: p, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	log.Printf("proxy listening on %s, allowed domains: %q, http ports: %q, allow private: %v", *listen, *allow, *httpPorts, *allowPrivate)
	if err := srv.ListenAndServe(); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

type proxy struct {
	allowed      []string
	httpPorts    []string // 普通 HTTP 放行的端口
	connectPorts []string // CONNECT 放行的端口
	ipBlocked    func(net.IP) bool
	lookup       func(ctx context.Context, host string) ([]net.IPAddr, error) // 测试里换掉域名解析
	transport    *http.Transport
	dialer       net.Dialer
}

func newProxy(domains []string) *proxy {
	p := &proxy{
		dialer:       net.Dialer{Timeout: 10 * time.Second},
		httpPorts:    []string{"80", "443"},
		connectPorts: []string{"443"},
		ipBlocked:    func(ip net.IP) bool { return blockedIP(ip, false) },
		lookup:       net.DefaultResolver.LookupIPAddr,
	}
	for _, d := range domains {
		if d = strings.ToLower(strings.Trim(strings.TrimSpace(d), ".")); d != "" {
			p.allowed = append(p.allowed, d)
		}
	}
	p.transport = &http.Transport{DialContext: p.dial, ResponseHeaderTimeout: 30 * time.Second}
	return p
}

// allows 判断主机名（可带端口）是不是白名单里的域名或它的子域名。
func (p *proxy) allows(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, d := range p.allowed {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// parseList 拆分逗号分隔的配置项，去掉首尾空白和空项。
func parseList(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// thisNet 是 RFC 1122 本机网络 0.0.0.0/8（Linux 上 0.x.x.x 会路由到本机）。
var thisNet = netip.MustParsePrefix("0.0.0.0/8")

// cgnatPrefix 是共享地址空间 100.64.0.0/10。
var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// limitedBroadcast 是 IPv4 受限广播地址 255.255.255.255。
var limitedBroadcast = netip.MustParseAddr("255.255.255.255")

// blockedIP 判断解析出的地址能不能连：非法地址、回环、0.0.0.0/8、链路本地、组播、广播、未指定地址一律不行；
// 私网（含 IPv6 ULA）和 100.64/10 除非 allowPrivate 也不行。IPv4 映射的 IPv6 地址先解映射再判断。
func blockedIP(ip net.IP, allowPrivate bool) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
		thisNet.Contains(addr) || addr == limitedBroadcast {
		return true
	}
	return !allowPrivate && (addr.IsPrivate() || cgnatPrefix.Contains(addr))
}

// dial 先解析再连：解析出的地址只要有一个被拒就拒绝，不依赖域名的检查；连接逐个尝试已验证的 IP，不再解析第二次。
func (p *proxy) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := p.lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no address for %s", host)
	}
	for _, ip := range ips {
		if p.ipBlocked(ip.IP) {
			log.Printf("deny %s %s: address %s is not allowed", network, addr, ip.IP)
			return nil, fmt.Errorf("address %s of %s is not allowed", ip.IP, host)
		}
	}
	var lastErr error
	for _, ip := range ips {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := p.dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// portOK 判断主机后面的端口在不在放行列表里；没写端口按 defaultPort。
func portOK(hostport, defaultPort string, ports []string) bool {
	_, port, err := net.SplitHostPort(hostport)
	if err != nil {
		port = defaultPort
	}
	return slices.Contains(ports, port)
}

// hopByHop 是不转发给上游的逐跳头。
var hopByHop = []string{"Connection", "Proxy-Connection", "Proxy-Authorization", "Proxy-Authenticate", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func stripHopByHop(h http.Header) {
	for _, token := range strings.Split(strings.Join(h.Values("Connection"), ","), ",") {
		h.Del(strings.TrimSpace(token))
	}
	for _, k := range hopByHop {
		h.Del(k)
	}
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if r.Method != http.MethodConnect && r.URL.Host != "" {
		host = r.URL.Host
	}
	if !p.allows(host) {
		log.Printf("deny %s %s", r.Method, host)
		http.Error(w, "domain not allowed", http.StatusForbidden)
		return
	}
	ports, defaultPort := p.httpPorts, "80"
	if r.Method == http.MethodConnect {
		ports, defaultPort = p.connectPorts, "443"
	} else if r.URL.Scheme == "https" {
		defaultPort = "443"
	}
	if !portOK(host, defaultPort, ports) {
		log.Printf("deny %s %s: port not allowed", r.Method, host)
		http.Error(w, "port not allowed", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" {
		http.Error(w, "unsupported request", http.StatusBadRequest)
		return
	}
	r.RequestURI = ""
	stripHopByHop(r.Header)
	resp, err := p.transport.RoundTrip(r)
	if err != nil {
		log.Printf("fail %s %s: %v", r.Method, host, err)
		http.Error(w, "upstream error", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	stripHopByHop(resp.Header)
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// closeWrite 在支持半关闭的连接上只关写端，否则关闭整条连接。
func closeWrite(conn net.Conn) {
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = conn.Close()
}

// tunnel 处理 HTTPS 的 CONNECT：连上白名单里的主机后原样转发字节，保留 Hijack 前已缓冲的客户端字节并在两端退出前收尾。
func (p *proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	upstream, err := p.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		log.Printf("fail CONNECT %s: %v", r.Host, err)
		http.Error(w, "upstream error", http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "cannot hijack", http.StatusInternalServerError)
		return
	}
	client, rw, err := hj.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	defer func() {
		_ = client.Close()
		_ = upstream.Close()
	}()
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}
	var clientReader io.Reader = client
	if rw != nil && rw.Reader != nil && rw.Reader.Buffered() > 0 {
		clientReader = io.MultiReader(io.LimitReader(rw.Reader, int64(rw.Reader.Buffered())), client)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(upstream, clientReader)
		closeWrite(upstream)
	}()
	_, _ = io.Copy(client, upstream)
	_ = client.Close()
	_ = upstream.Close()
	<-done
}
