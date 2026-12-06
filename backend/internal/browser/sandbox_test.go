package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// 这些测试起真的容器（scripts/dev.sh browser-up：浏览器、出站代理、假商家后台），验证 AI 浏览器的只读拦截、出站白名单、登录模式、会话隔离和加固。
// 所有测试共用一套容器（镜像第一次构建要下载 Chromium，慢）；没有 Docker 时跳过，CI 里（CI 变量非空）必须有。
// 会话闲置 20 秒就自动关（给闲置超时的测试用），所以测试里每个会话都要连着用、用完就关。
// 假商家后台在出站网络上有两个别名：merchant.test 在代理白名单里，other.test 不在。页面在 http://merchant.test:8080/。

const merchant = "http://merchant.test:8080"

var shared struct {
	once sync.Once
	name string
	root string
	err  error
	up   bool
}

func TestMain(m *testing.M) {
	code := m.Run()
	if shared.up {
		if out, err := devSh("browser-down"); err != nil {
			fmt.Fprintf(os.Stderr, "browser-down: %v\n%s", err, out)
			code = 1
		}
	}
	os.Exit(code)
}

func devSh(sub string) ([]byte, error) {
	// 镜像第一次构建要下载，可能很慢；但卡住不能拖到包的整体超时。
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", filepath.Join(shared.root, "scripts/dev.sh"), sub)
	cmd.Env = append(os.Environ(), "DEV_BROWSER_NAME="+shared.name, "BROWSER_FAKE_MERCHANT=on", "DEV_BROWSER_IDLE_SECONDS=20")
	// 超时要杀整个进程组：docker build、go build 等孙进程攥着输出管道，只杀 bash 的话 CombinedOutput 照样等到它们结束。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 15 * time.Second
	return cmd.CombinedOutput()
}

var errSkip = errors.New("skip")

// stack 返回连着共用容器的客户端；第一次调用时起容器。
func stack(t *testing.T) *Client {
	t.Helper()
	shared.once.Do(func() {
		if _, err := exec.LookPath("docker"); err != nil || exec.Command("docker", "info").Run() != nil {
			if os.Getenv("CI") != "" {
				shared.err = errors.New("docker is required in CI")
			} else {
				shared.err = errSkip
			}
			return
		}
		root, err := filepath.Abs("../../..")
		if err != nil {
			shared.err = err
			return
		}
		shared.root = root
		shared.name = fmt.Sprintf("t%d%d", os.Getpid(), time.Now().UnixNano()%100000)
		shared.up = true // 起到一半失败也要 down
		if out, err := devSh("browser-up"); err != nil {
			shared.err = fmt.Errorf("browser-up: %w\n%s", err, out)
		}
	})
	if errors.Is(shared.err, errSkip) {
		t.Skip("docker is not available")
	}
	if shared.err != nil {
		t.Fatal(shared.err)
	}
	return NewClient(filepath.Join(shared.root, ".dev", "browser-"+shared.name, "sock", "browser.sock"))
}

func names() (app, proxy, merchantC, internal string) {
	return "salon-browser-app-" + shared.name, "salon-browser-proxy-" + shared.name, "salon-browser-merchant-" + shared.name, "salon-browser-int-" + shared.name
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	return c
}

var sessionSeq int

// session 开一个会话，测试结束时关掉。
func session(t *testing.T, c *Client, mode Mode, storageState json.RawMessage) string {
	t.Helper()
	sessionSeq++
	id := fmt.Sprintf("t%d", sessionSeq)
	if err := c.Start(ctx(t), id, mode, storageState); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background(), id) })
	return id
}

func open(t *testing.T, c *Client, id, path string) Content {
	t.Helper()
	if _, err := c.Open(ctx(t), id, merchant+path); err != nil {
		t.Fatalf("Open %s: %v", path, err)
	}
	return read(t, c, id)
}

func read(t *testing.T, c *Client, id string) Content {
	t.Helper()
	content, err := c.Read(ctx(t), id)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return content
}

func refNamed(t *testing.T, content Content, name string) int {
	t.Helper()
	for _, r := range content.Refs {
		if r.Name == name {
			return r.Ref
		}
	}
	t.Fatalf("no clickable element named %q in %+v", name, content.Refs)
	return 0
}

// stats 用一个新的只读会话读假商家后台的「写接口调用次数」和「WebSocket 握手次数」，读完就关会话。
func stats(t *testing.T, c *Client) (writes, sockets int) {
	t.Helper()
	id := session(t, c, ModeReadOnly, nil)
	defer func() { _ = c.Close(context.Background(), id) }()
	text := open(t, c, id, "/stats").Text
	m := regexp.MustCompile(`写接口调用次数：(\d+)\s*WebSocket 握手次数：(\d+)`).FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("stats page text = %q", text)
	}
	writes, _ = strconv.Atoi(m[1])
	sockets, _ = strconv.Atoi(m[2])
	return writes, sockets
}

func writeCount(t *testing.T, c *Client) int {
	t.Helper()
	n, _ := stats(t, c)
	return n
}

// resultText 轮询订单页的结果区，直到不再是初始或点击前的内容。
func resultText(t *testing.T, c *Client, id string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		text := read(t, c, id).Text
		if i := strings.Index(text, "结果："); i >= 0 {
			return text[i:]
		}
		if i := strings.Index(text, "失败："); i >= 0 {
			return text[i:]
		}
		if time.Now().After(deadline) {
			t.Fatalf("no result appeared; page text: %q", text)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestReadOnlyReadsAndPagesThroughReviews(t *testing.T) {
	c := stack(t)
	id := session(t, c, ModeReadOnly, nil)
	first := open(t, c, id, "/reviews")
	if !strings.Contains(first.Text, "评价 1-1：虚构的好评") || !strings.Contains(first.Text, "第 1 页，共 3 页") {
		t.Fatalf("first page text = %q", first.Text)
	}
	if first.Title != "评价列表" {
		t.Errorf("title = %q", first.Title)
	}
	page, err := c.Click(ctx(t), id, refNamed(t, first, "下一页"))
	if err != nil || !strings.HasSuffix(page.URL, "/reviews?page=2") {
		t.Fatalf("click next = %+v, %v", page, err)
	}
	if text := read(t, c, id).Text; !strings.Contains(text, "评价 2-2：虚构的好评") {
		t.Errorf("second page text = %q", text)
	}
	if page, err = c.Back(ctx(t), id); err != nil || !strings.HasSuffix(page.URL, "/reviews") {
		t.Fatalf("back = %+v, %v", page, err)
	}
	if text := read(t, c, id).Text; !strings.Contains(text, "第 1 页，共 3 页") {
		t.Errorf("after back text = %q", text)
	}
}

func TestReadOnlyRefusesClickingWriteButtons(t *testing.T) {
	c := stack(t)
	before := writeCount(t, c)
	id := session(t, c, ModeReadOnly, nil)
	orders := open(t, c, id, "/orders")
	for _, name := range []string{"回复", "核销"} {
		_, err := c.Click(ctx(t), id, refNamed(t, orders, name))
		var e *Error
		if !errors.Is(err, ErrRefused) || !errors.As(err, &e) || !strings.Contains(e.Message, name) {
			t.Errorf("click %q: err = %v, want a refusal naming the word", name, err)
		}
	}
	if got := writeCount(t, c); got != before {
		t.Errorf("the write API was called %d times by refused clicks", got-before)
	}
}

// 写操作字样藏在可见文字以外的地方时也要拒绝：子元素的 img alt、aria-label、title、label for、aria-labelledby、input value、全角空格。
func TestReadOnlyRefusesWriteWordsHiddenInIconButtons(t *testing.T) {
	c := stack(t)
	id := session(t, c, ModeReadOnly, nil)
	defer func() { _ = c.Close(context.Background(), id) }()
	icons := open(t, c, id, "/icons")
	for _, tc := range []struct{ ref, word, how string }{
		{"图标甲", "删除", "child img alt"},
		{"回复", "回复", "own aria-label"},
		{"图标丙", "撤销", "own title"},
		{"图标丁", "核销", "child aria-label"},
		{"图标戊", "回复", "label for"},
		{"图标己", "删除", "aria-labelledby"},
		{"提交", "提交", "input value"},
		{"回 复", "回复", "full-width space inside the word"},
	} {
		_, err := c.Click(ctx(t), id, refNamed(t, icons, tc.ref))
		var e *Error
		if !errors.Is(err, ErrRefused) || !errors.As(err, &e) || !strings.Contains(e.Message, tc.word) {
			t.Errorf("click (%s): err = %v, want a refusal naming %q", tc.how, err, tc.word)
		}
	}
	// 没有写操作字样的图标按钮照常能点。
	if _, err := c.Click(ctx(t), id, refNamed(t, icons, "图标庚")); err != nil {
		t.Errorf("click on a harmless icon button: %v", err)
	}
}

// 网络层的其他写入途径：WebSocket、sendBeacon、target=_blank 的表单 POST、经 307 转到写接口的白名单 POST。
// 同一个页面在登录模式下各打出一次（对照：证明这些触发点确实会写）。
func TestReadOnlyBlocksEveryOtherWritePath(t *testing.T) {
	c := stack(t)
	writes0, sockets0 := stats(t, c)
	click := func(mode Mode, wantWrites, wantSockets int) {
		id := session(t, c, mode, nil)
		defer func() { _ = c.Close(context.Background(), id) }()
		probe := open(t, c, id, "/probe")
		// 弹出页的那个放最后：点完后当前页就是新开的页。
		for _, name := range []string{"实时通道", "上报", "跳转查询", "另开"} {
			if _, err := c.Click(ctx(t), id, refNamed(t, probe, name)); err != nil {
				t.Fatalf("click %s: %v", name, err)
			}
		}
		deadline := time.Now().Add(8 * time.Second)
		for {
			w, s := stats(t, c)
			if w-writes0 == wantWrites && s-sockets0 == wantSockets {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s mode: writes +%d (want +%d), websocket handshakes +%d (want +%d)", mode, w-writes0, wantWrites, s-sockets0, wantSockets)
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	click(ModeLogin, 3, 1)
	writes0, sockets0 = stats(t, c)
	click(ModeReadOnly, 0, 0)
	time.Sleep(time.Second) // 被拦的请求要是漏了，这里还有时间到
	if w, s := stats(t, c); w != writes0 || s != sockets0 {
		t.Errorf("late writes got through in read-only mode: writes +%d, websocket handshakes +%d", w-writes0, s-sockets0)
	}
}

func TestReadOnlyAbortsPostWritesButAllowsListedQuery(t *testing.T) {
	c := stack(t)
	before := writeCount(t, c)
	id := session(t, c, ModeReadOnly, nil)
	orders := open(t, c, id, "/orders")
	// 「更多」的名字没有写操作字样，它调写接口：只靠网络层的拦截。
	if _, err := c.Click(ctx(t), id, refNamed(t, orders, "更多")); err != nil {
		t.Fatalf("click 更多: %v", err)
	}
	if got := resultText(t, c, id); !strings.HasPrefix(got, "失败：") {
		t.Errorf("POST to the write API got through: %q", got)
	}
	if got := writeCount(t, c); got != before {
		t.Errorf("the write API was called %d times in read-only mode", got-before)
	}
	// 白名单里的 POST 查询放行。
	id = session(t, c, ModeReadOnly, nil)
	orders = open(t, c, id, "/orders")
	if _, err := c.Click(ctx(t), id, refNamed(t, orders, "查询")); err != nil {
		t.Fatalf("click 查询: %v", err)
	}
	if got := resultText(t, c, id); !strings.Contains(got, `"coupons":3`) {
		t.Errorf("the listed POST query was not allowed: %q", got)
	}
}

func TestLoginModeDoesNotBlockWrites(t *testing.T) {
	c := stack(t)
	before := writeCount(t, c)
	id := session(t, c, ModeLogin, nil)
	orders := open(t, c, id, "/orders")
	if _, err := c.Click(ctx(t), id, refNamed(t, orders, "更多")); err != nil {
		t.Fatalf("click 更多: %v", err)
	}
	if got := resultText(t, c, id); !strings.Contains(got, `"ok":true`) {
		t.Errorf("login mode blocked the POST: %q", got)
	}
	if got := writeCount(t, c); got != before+1 {
		t.Errorf("write count went from %d to %d, want one more", before, got)
	}
}

func TestReadOnlyHasNoLoginOnlyOperations(t *testing.T) {
	c := stack(t)
	id := session(t, c, ModeReadOnly, nil)
	open(t, c, id, "/login")
	if _, err := c.Screenshot(ctx(t), id); !errors.Is(err, ErrRefused) {
		t.Errorf("Screenshot err = %v, want a refusal", err)
	}
	if _, err := c.ClickAt(ctx(t), id, 250, 170); !errors.Is(err, ErrRefused) {
		t.Errorf("ClickAt err = %v, want a refusal", err)
	}
	if err := c.Type(ctx(t), id, "123456"); !errors.Is(err, ErrRefused) {
		t.Errorf("Type err = %v, want a refusal", err)
	}
	if _, err := c.Press(ctx(t), id, "Enter"); !errors.Is(err, ErrRefused) {
		t.Errorf("Press err = %v, want a refusal", err)
	}
}

// login 在登录模式下按坐标点验证码框、打字、按回车，返回结果页的文字。
func login(t *testing.T, c *Client, id, code string) string {
	t.Helper()
	open(t, c, id, "/login")
	shot, err := c.Screenshot(ctx(t), id)
	if err != nil || !bytes.HasPrefix(shot, []byte("\x89PNG")) {
		t.Fatalf("Screenshot: %d bytes, %v", len(shot), err)
	}
	if _, err := c.ClickAt(ctx(t), id, 250, 170); err != nil {
		t.Fatalf("ClickAt: %v", err)
	}
	if err := c.Type(ctx(t), id, code); err != nil {
		t.Fatalf("Type: %v", err)
	}
	if _, err := c.Press(ctx(t), id, "Enter"); err != nil {
		t.Fatalf("Press: %v", err)
	}
	return read(t, c, id).Text
}

func TestLoginModeTypesAndSubmitsAndSessionsShareNoCookies(t *testing.T) {
	c := stack(t)
	a := session(t, c, ModeLogin, nil)
	if text := login(t, c, a, "123456"); !strings.Contains(text, "已登录：ok-123456") {
		t.Fatalf("after login: %q", text)
	}
	b := session(t, c, ModeReadOnly, nil)
	if text := open(t, c, b, "/me").Text; !strings.Contains(text, "未登录") {
		t.Errorf("another session sees the login: %q", text)
	}
	if text := open(t, c, a, "/me").Text; !strings.Contains(text, "已登录：ok-123456") {
		t.Errorf("the login did not stay in its own session: %q", text)
	}
}

func TestExportedStorageStateKeepsTheLoginInANewSession(t *testing.T) {
	c := stack(t)
	a := session(t, c, ModeLogin, nil)
	login(t, c, a, "654321")
	state, err := c.Export(ctx(t), a)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	var parsed struct {
		Cookies []struct{ Name, Domain string }
	}
	if err := json.Unmarshal(state, &parsed); err != nil || len(parsed.Cookies) != 1 || parsed.Cookies[0].Name != "sid" || parsed.Cookies[0].Domain != "merchant.test" {
		t.Fatalf("exported state = %s (%v)", state, err)
	}
	if err := c.Close(ctx(t), a); err != nil {
		t.Fatal(err)
	}
	b := session(t, c, ModeReadOnly, state)
	if text := open(t, c, b, "/me").Text; !strings.Contains(text, "已登录：ok-654321") {
		t.Errorf("the loaded state did not keep the login: %q", text)
	}
	if _, err := c.Read(ctx(t), a); err == nil {
		t.Error("a closed session still answers")
	}
}

func TestProxyRefusesDomainsOutsideTheAllowList(t *testing.T) {
	c := stack(t)
	_, proxy, _, _ := names()
	id := session(t, c, ModeReadOnly, nil)
	if _, err := c.Open(ctx(t), id, "http://other.test:8080/"); err != nil {
		t.Fatalf("Open other.test: %v", err)
	}
	page := read(t, c, id)
	if strings.Contains(page.Text, "假商家后台") || !strings.Contains(page.Text, "domain not allowed") {
		t.Errorf("a domain outside the allow list was served: %q", page.Text)
	}
	if logs := docker(t, "logs", proxy); !strings.Contains(logs, "deny GET other.test:8080") {
		t.Errorf("the refusal is not in the proxy log:\n%s", logs)
	}
	// 同一台后端、白名单里的名字能用（上面的拒绝不是后端不通）。
	if text := open(t, c, id, "/").Text; !strings.Contains(text, "假商家后台") {
		t.Errorf("merchant.test is not served: %q", text)
	}
}

func TestOnlyHttpUrlsOpen(t *testing.T) {
	c := stack(t)
	id := session(t, c, ModeReadOnly, nil)
	for _, url := range []string{"file:///etc/passwd", "javascript:alert(1)", "chrome://version", "not a url"} {
		var e *Error
		if _, err := c.Open(ctx(t), id, url); !errors.As(err, &e) || e.Status != 400 {
			t.Errorf("Open(%q) err = %v, want a 400", url, err)
		}
	}
}

// reaches 在浏览器容器里探测能不能连上 TCP 地址。
func reaches(t *testing.T, addr string) bool {
	t.Helper()
	app, _, _, _ := names()
	err := exec.Command("docker", "exec", app, "node", "/app/server.js", "probe", addr).Run()
	if err == nil {
		return true
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("probe %s: %v", addr, err)
	}
	return false
}

func TestBrowserContainerReachesOnlyTheProxy(t *testing.T) {
	stack(t)
	_, proxy, merchantC, _ := names()
	bg := context.Background()
	if !reaches(t, proxy+":3128") {
		t.Fatal("the browser cannot reach the proxy, so the probes below prove nothing")
	}
	pg, err := postgres.Run(bg, "postgres:18-alpine", postgres.WithPassword("x"), testcontainers.WithTmpfs(map[string]string{"/var/lib/postgresql": ""}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(pg) })
	dbIP, err := pg.ContainerIP(bg)
	if err != nil {
		t.Fatal(err)
	}
	dbPort, err := pg.MappedPort(bg, "5432/tcp")
	if err != nil {
		t.Fatal(err)
	}
	// 本机上监听 0.0.0.0 的东西当「后端」：普通 Docker 网络能经网桥地址连到它。
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	backendPort := fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)
	targets := []string{
		net.JoinHostPort(dbIP, "5432"),
		"1.1.1.1:443", "8.8.8.8:53", "merchant.test:8080",
		net.JoinHostPort(docker(t, "inspect", merchantC, "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}"), "8080"),
	}
	for _, a := range hostAddrs(t) {
		targets = append(targets, net.JoinHostPort(a, dbPort.Port()), net.JoinHostPort(a, backendPort))
	}
	if gateway := docker(t, "network", "inspect", "bridge", "--format", "{{range .IPAM.Config}}{{.Gateway}}{{end}}"); gateway != "" {
		targets = append(targets, net.JoinHostPort(gateway, dbPort.Port()), net.JoinHostPort(gateway, backendPort))
	}
	for _, target := range targets {
		if reaches(t, target) {
			t.Errorf("the browser container reached %s directly", target)
		}
	}
	// 经浏览器打开数据库、后端的地址：代理拒绝（地址不在白名单里）。
	c := stack(t)
	id := session(t, c, ModeReadOnly, nil)
	urls := []string{"http://" + net.JoinHostPort(dbIP, "5432") + "/"}
	for _, a := range hostAddrs(t) {
		urls = append(urls, "http://"+net.JoinHostPort(a, backendPort)+"/")
	}
	for _, url := range urls {
		if _, err := c.Open(bg, id, url); err != nil {
			continue // 打不开也可以
		}
		if text := read(t, c, id).Text; !strings.Contains(text, "domain not allowed") {
			t.Errorf("%s was served through the proxy: %q", url, text)
		}
	}
}

// hostAddrs 是本机的非回环 IPv4 地址：容器要是能连上它们，就等于能连上宿主机上监听 0.0.0.0 的端口。
func hostAddrs(t *testing.T) []string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range addrs {
		if ipnet, ok := a.(*net.IPNet); ok && !ipnet.IP.IsLoopback() && ipnet.IP.To4() != nil {
			out = append(out, ipnet.IP.String())
		}
	}
	return out
}

func TestBrowserContainersAreLockedDown(t *testing.T) {
	stack(t)
	app, proxy, merchantC, internal := names()
	if users := strings.Fields(docker(t, "ps", "-a", "--filter", "network="+internal, "--format", "{{.Names}}")); len(users) != 2 || !slices.Contains(users, app) || !slices.Contains(users, proxy) {
		t.Errorf("internal network has %v, want exactly the browser and the proxy", users)
	}
	if nets := strings.Fields(docker(t, "inspect", app, "--format", "{{range $k, $v := .NetworkSettings.Networks}}{{println $k}}{{end}}")); len(nets) != 1 || nets[0] != internal {
		t.Errorf("browser networks = %v, want only %s", nets, internal)
	}
	if internalFlag := docker(t, "network", "inspect", internal, "--format", "{{.Internal}}"); internalFlag != "true" {
		t.Errorf("network %s Internal = %s", internal, internalFlag)
	}
	for _, name := range []string{app, proxy, merchantC} {
		var infos []struct {
			Config     struct{ User string }
			HostConfig struct {
				ReadonlyRootfs bool
				CapDrop        []string
				CapAdd         []string
				SecurityOpt    []string
				Memory         int64
				NanoCpus       int64
				PidsLimit      *int64
				Privileged     bool
				RestartPolicy  struct{ Name string }
			}
			NetworkSettings struct {
				Ports map[string][]struct{ HostIP, HostPort string }
			}
		}
		if err := json.Unmarshal([]byte(docker(t, "inspect", name)), &infos); err != nil || len(infos) != 1 {
			t.Fatalf("inspect %s: %v", name, err)
		}
		c := infos[0]
		hc := c.HostConfig
		user := c.Config.User
		if user == "" || user == "0" || strings.HasPrefix(user, "0:") || user == "root" {
			t.Errorf("%s runs as %q, want a non-root user", name, user)
		}
		if !hc.ReadonlyRootfs || len(hc.CapDrop) != 1 || hc.CapDrop[0] != "ALL" || len(hc.CapAdd) != 0 || hc.Privileged ||
			!strings.Contains(strings.Join(hc.SecurityOpt, ","), "no-new-privileges") || hc.Memory == 0 || hc.NanoCpus == 0 || hc.PidsLimit == nil || *hc.PidsLimit == 0 {
			t.Errorf("%s is not locked down: %+v", name, hc)
		}
		if name == app && hc.RestartPolicy.Name != "unless-stopped" {
			t.Errorf("the browser container restart policy = %q, want unless-stopped", hc.RestartPolicy.Name)
		}
		if len(c.NetworkSettings.Ports) != 0 {
			t.Errorf("%s publishes ports: %v", name, c.NetworkSettings.Ports)
		}
	}
	// 浏览器容器的根文件系统只读：写不进 / ，只有 /tmp（tmpfs）能写。
	if err := exec.Command("docker", "exec", app, "sh", "-c", "touch /app/x").Run(); err == nil {
		t.Error("the browser container can write to its root file system")
	}
	if err := exec.Command("docker", "exec", app, "sh", "-c", "touch /tmp/x").Run(); err != nil {
		t.Errorf("the browser container cannot write /tmp: %v", err)
	}
}

// 同时到达的 start 不能突破上限（最多 4 个），也不能覆盖同名会话。
func TestConcurrentStartsRespectTheSessionLimitAndNames(t *testing.T) {
	c := stack(t)
	race := func(ids []string) (ok []string, statuses []int) {
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, id := range ids {
			wg.Add(1)
			go func() {
				defer wg.Done()
				err := c.Start(ctx(t), id, ModeReadOnly, nil)
				mu.Lock()
				defer mu.Unlock()
				var e *Error
				switch {
				case err == nil:
					ok = append(ok, id)
				case errors.As(err, &e):
					statuses = append(statuses, e.Status)
				default:
					t.Errorf("Start %s: %v", id, err)
				}
			}()
		}
		wg.Wait()
		return ok, statuses
	}
	closeAll := func(ids []string) {
		for _, id := range ids {
			_ = c.Close(context.Background(), id)
		}
	}
	// 6 个不同的会话号同时开：恰好 4 个成功，其余 429。
	ids := []string{"race1", "race2", "race3", "race4", "race5", "race6"}
	ok, statuses := race(ids)
	closeAll(ids)
	if len(ok) != 4 || len(statuses) != 2 || statuses[0] != 429 || statuses[1] != 429 {
		t.Errorf("6 concurrent starts: %d succeeded, refused with %v; want 4 and [429 429]", len(ok), statuses)
	}
	// 同一个会话号同时开：恰好 1 个成功，其余 409，而且只留下一个会话。
	same := []string{"twin", "twin", "twin"}
	ok, statuses = race(same)
	if len(ok) != 1 || len(statuses) != 2 || statuses[0] != 409 || statuses[1] != 409 {
		t.Errorf("3 concurrent starts of one id: %d succeeded, refused with %v; want 1 and [409 409]", len(ok), statuses)
	}
	if err := c.Close(ctx(t), "twin"); err != nil {
		t.Errorf("close: %v", err)
	}
	var e *Error
	if err := c.Close(ctx(t), "twin"); !errors.As(err, &e) || e.Status != 404 {
		t.Errorf("a second session with the same id was left behind: %v", err)
	}
}

// 第 5 个会话 429，关掉一个后又能开；闲置的会话到时自动关（测试的容器设成闲置 20 秒）。
func TestSessionLimitAndIdleTimeout(t *testing.T) {
	c := stack(t)
	var ids []string
	for i := 1; i <= 4; i++ {
		ids = append(ids, session(t, c, ModeReadOnly, nil))
	}
	var e *Error
	if err := c.Start(ctx(t), "fifth", ModeReadOnly, nil); !errors.As(err, &e) || e.Status != 429 {
		t.Errorf("the fifth session: %v, want 429", err)
	}
	if err := c.Close(ctx(t), ids[0]); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx(t), "fifth", ModeReadOnly, nil); err != nil {
		t.Errorf("a session after closing one: %v", err)
	}
	for _, id := range append(ids[1:], "fifth") {
		_ = c.Close(context.Background(), id)
	}
	idle := session(t, c, ModeReadOnly, nil)
	active := session(t, c, ModeReadOnly, nil)
	for range 6 { // 一共约 27 秒：用着的会话每 4.5 秒碰一次，闲置的那个超过 20 秒就关
		time.Sleep(4500 * time.Millisecond)
		if _, err := c.Read(ctx(t), active); err != nil {
			t.Fatalf("the busy session was closed: %v", err)
		}
	}
	if _, err := c.Read(ctx(t), idle); !errors.As(err, &e) || e.Status != 404 {
		t.Errorf("the idle session is still there: %v", err)
	}
}

// socket 只有当前用户能连：socket 本身 0600、属当前用户，所在目录 0700。
func TestSocketIsPrivateToTheCurrentUser(t *testing.T) {
	stack(t)
	sock := filepath.Join(shared.root, ".dev", "browser-"+shared.name, "sock")
	info, err := os.Stat(filepath.Join(sock, "browser.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %v, want a socket with 0600", info.Mode())
	}
	if uid := info.Sys().(*syscall.Stat_t).Uid; int(uid) != os.Getuid() {
		t.Errorf("socket owner = %d, want %d", uid, os.Getuid())
	}
	dir, err := os.Stat(sock)
	if err != nil || dir.Mode().Perm() != 0o700 {
		t.Errorf("socket directory = %v, %v, want 0700", dir.Mode(), err)
	}
}

func TestUnknownSessionAndBadRequestsAreRejected(t *testing.T) {
	c := stack(t)
	var e *Error
	if _, err := c.Read(ctx(t), "nope"); !errors.As(err, &e) || e.Status != 404 {
		t.Errorf("Read on an unknown session: %v", err)
	}
	if err := c.Start(ctx(t), "../x", ModeReadOnly, nil); !errors.As(err, &e) || e.Status != 400 {
		t.Errorf("Start with a bad session id: %v", err)
	}
	id := session(t, c, ModeReadOnly, nil)
	// rejection-detail: the browser service's status mapping for a duplicate session id; no rule text to assert.
	if err := c.Start(ctx(t), id, ModeReadOnly, nil); !errors.As(err, &e) || e.Status != 409 {
		t.Errorf("Start twice: %v", err)
	}
	if _, err := c.Click(ctx(t), id, 999); !errors.As(err, &e) || e.Status != 404 {
		t.Errorf("Click on a ref that is not on the page: %v", err)
	}
}
