package main

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/sandboxtest"
)

// 这些测试起真的隔离容器（scripts/dev.sh mcp-up），验证假 MCP 服务的沙箱：客户端能经转发端口用它、它没有网络（none）、连不上测试数据库、没有对外访问。
// 没有 Docker 时跳过，CI 里（CI 变量非空）必须有。

type sandbox struct {
	t        *testing.T
	root     string
	port     int
	app, fwd string
	sock     string
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

// startSandbox 用 dev.sh 起假服务，测试结束时用 dev.sh 拆掉。
func startSandbox(t *testing.T) *sandbox {
	t.Helper()
	sandboxtest.RequireDocker(t)
	s := &sandbox{t: t, root: sandboxtest.RepoRoot(t), port: freePort(t)}
	p := strconv.Itoa(s.port)
	s.app, s.fwd, s.sock = "salon-mcp-app-"+p, "salon-mcp-fwd-"+p, "salon-mcp-sock-"+p
	env := []string{"DEV_MCP_PORT=" + p}
	t.Cleanup(func() {
		if out, err := sandboxtest.DevSh(s.root, 5*time.Minute, env, "mcp-down"); err != nil {
			t.Errorf("mcp-down: %v\n%s", err, out)
		}
	})
	if out, err := sandboxtest.DevSh(s.root, 5*time.Minute, env, "mcp-up"); err != nil {
		t.Fatalf("mcp-up: %v\n%s", err, out)
	}
	return s
}

func (s *sandbox) url() string { return fmt.Sprintf("http://127.0.0.1:%d/mcp", s.port) }

// reaches 在容器里探测能不能连上 TCP 地址（容器里只有 fakemcp，没有 shell）。
func (s *sandbox) reaches(container, addr string) bool {
	s.t.Helper()
	err := exec.Command("docker", "exec", container, "/fakemcp", "-probe", addr).Run()
	if err == nil {
		return true
	}
	if _, ok := err.(*exec.ExitError); !ok {
		s.t.Fatalf("probe %s from %s: %v", addr, container, err)
	}
	return false
}

func TestSandboxClientListsAndCallsThroughTheForwardedPort(t *testing.T) {
	s := startSandbox(t)
	raw, err := exec.Command(filepath.Join(s.root, ".dev", "mcp-"+strconv.Itoa(s.port), "fakemcp"), "-print-config", s.url()).Output()
	if err != nil {
		t.Fatalf("print-config: %v", err)
	}
	m, err := ai.ParseMCP(string(raw))
	if err != nil || m == nil {
		t.Fatalf("ParseMCP: %v", err)
	}
	run := m.Open(context.Background(), ai.RunKindChat, func(context.Context, []string) error { return nil })
	if got := run.Names(); len(got) != 2 {
		t.Fatalf("names = %v, want the two fake tools", got)
	}
	name := "mcp__fake__hair_trends"
	model := aitest.NewScript(
		aitest.ToolCall("s", ai.ToolSearchName, fmt.Sprintf(`{"names":[%q]}`, name)),
		aitest.ToolCall("c", name, `{"topic":"烫发"}`),
		aitest.Assistant("完"),
	)
	loop := ai.Loop{Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"}, MCP: run, Tools: run.SearchTools()}
	history, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "查"}})
	if err != nil {
		t.Fatal(err)
	}
	var result string
	for _, msg := range history {
		if msg.ToolCallID == "c" {
			result = msg.Content
		}
	}
	if !strings.Contains(result, "【外部来源：fake。") || !strings.Contains(result, "假数据") {
		t.Fatalf("call result = %q", result)
	}
}

// 假服务容器是 --network none：这是隔离的根据。正向对照（经转发端口能用）在上一个测试里；
// 这里不做「转发容器能连上宿主机地址」之类的对照探测，那在 CI 的网络里不成立。
func TestSandboxFakeServerHasNoNetworkAtAll(t *testing.T) {
	s := startSandbox(t)
	if mode := sandboxtest.Docker(t, "inspect", s.app, "--format", "{{.HostConfig.NetworkMode}}"); mode != "none" {
		t.Errorf("fake server NetworkMode = %q, want none", mode)
	}
	if nets := sandboxtest.Docker(t, "inspect", s.app, "--format", "{{range $k, $v := .NetworkSettings.Networks}}{{println $k}}{{end}}"); nets != "none" {
		t.Errorf("fake server networks = %q, want only none", nets)
	}
	if out := sandboxtest.Docker(t, "exec", s.app, "/fakemcp", "-interfaces"); out != "" {
		t.Errorf("fake server has network interfaces besides lo: %q", out)
	}
}

func TestSandboxFakeServerCannotReachTheTestDatabase(t *testing.T) {
	s := startSandbox(t)
	ip, port := sandboxtest.StartTestPostgres(t)
	targets := append([]string{net.JoinHostPort(ip, "5432"), "host.docker.internal:" + port}, sandboxtest.HostTargets(t, port)...)
	for _, target := range targets {
		if s.reaches(s.app, target) {
			t.Errorf("the fake server reached the test database through %s", target)
		}
	}
}

func TestSandboxFakeServerHasNoOutboundAccess(t *testing.T) {
	s := startSandbox(t)
	// 本机上起一个监听 0.0.0.0 当「外面的服务」：普通 Docker 网络能经网桥地址连到它，假服务不能。
	port := sandboxtest.StartSinkListener(t)
	targets := append([]string{"1.1.1.1:443", "8.8.8.8:53", "host.docker.internal:" + port}, sandboxtest.HostTargets(t, port)...)
	for _, target := range targets {
		if s.reaches(s.app, target) {
			t.Errorf("the fake server has outbound access to %s", target)
		}
	}
}

func TestSandboxContainersAreLockedDown(t *testing.T) {
	s := startSandbox(t)
	if users := strings.Fields(sandboxtest.Docker(t, "ps", "-a", "--filter", "volume="+s.sock, "--format", "{{.Names}}")); len(users) != 2 || !slices.Contains(users, s.app) || !slices.Contains(users, s.fwd) {
		t.Errorf("volume %s is mounted by %v, want exactly the fake server and the forwarder", s.sock, users)
	}
	for _, name := range []string{s.app, s.fwd} {
		c := sandboxtest.InspectContainer(t, name)
		sandboxtest.AssertBaseLockdown(t, name, c)
		if c.Config.User != "65534:65534" {
			t.Errorf("%s user = %q, want 65534:65534", name, c.Config.User)
		}
		for _, binds := range c.NetworkSettings.Ports {
			for _, b := range binds {
				if b.HostIP != "127.0.0.1" {
					t.Errorf("%s publishes a port on %s, want 127.0.0.1 only", name, b.HostIP)
				}
			}
		}
		if env := sandboxtest.Docker(t, "inspect", name, "--format", "{{range .Config.Env}}{{println .}}{{end}}"); strings.Contains(env, "=") && strings.Count(strings.TrimSpace(env), "\n") > 0 {
			t.Errorf("%s carries env vars: %q", name, env)
		}
	}
}
