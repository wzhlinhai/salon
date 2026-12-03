package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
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

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	return dir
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

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// startSandbox 用 dev.sh 起假服务，测试结束时用 dev.sh 拆掉。
func startSandbox(t *testing.T) *sandbox {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil || exec.Command("docker", "info").Run() != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("docker is required in CI")
		}
		t.Skip("docker is not available")
	}
	s := &sandbox{t: t, root: repoRoot(t), port: freePort(t)}
	s.app = "salon-mcp-app-" + strconv.Itoa(s.port)
	s.fwd = "salon-mcp-fwd-" + strconv.Itoa(s.port)
	s.sock = "salon-mcp-sock-" + strconv.Itoa(s.port)
	run := func(sub string) ([]byte, error) {
		cmd := exec.Command("bash", filepath.Join(s.root, "scripts/dev.sh"), sub)
		cmd.Env = append(os.Environ(), "DEV_MCP_PORT="+strconv.Itoa(s.port))
		return cmd.CombinedOutput()
	}
	t.Cleanup(func() {
		if out, err := run("mcp-down"); err != nil {
			t.Errorf("mcp-down: %v\n%s", err, out)
		}
	})
	if out, err := run("mcp-up"); err != nil {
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

// hostAddrs 是本机的非回环 IPv4 地址：容器要是能连上它们，就等于能连上宿主机上发布出来的端口。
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
	call := 0
	model := modelFunc(func(messages []ai.Message) ai.Message {
		call++
		switch call {
		case 1:
			return ai.Message{ToolCalls: []ai.ToolCall{{ID: "s", Name: ai.ToolSearchName, Arguments: fmt.Sprintf(`{"names":[%q]}`, name)}}}
		case 2:
			return ai.Message{ToolCalls: []ai.ToolCall{{ID: "c", Name: name, Arguments: `{"topic":"烫发"}`}}}
		}
		return ai.Message{Content: "完"}
	})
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

type modelFunc func(messages []ai.Message) ai.Message

func (f modelFunc) Chat(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	return f(messages), nil
}

// 假服务容器是 --network none：这是隔离的根据。正向对照（经转发端口能用）在上一个测试里；
// 这里不做「转发容器能连上宿主机地址」之类的对照探测，那在 CI 的网络里不成立。
func TestSandboxFakeServerHasNoNetworkAtAll(t *testing.T) {
	s := startSandbox(t)
	if mode := docker(t, "inspect", s.app, "--format", "{{.HostConfig.NetworkMode}}"); mode != "none" {
		t.Errorf("fake server NetworkMode = %q, want none", mode)
	}
	if nets := docker(t, "inspect", s.app, "--format", "{{range $k, $v := .NetworkSettings.Networks}}{{println $k}}{{end}}"); nets != "none" {
		t.Errorf("fake server networks = %q, want only none", nets)
	}
	if out := docker(t, "exec", s.app, "/fakemcp", "-interfaces"); out != "" {
		t.Errorf("fake server has network interfaces besides lo: %q", out)
	}
}

func TestSandboxFakeServerCannotReachTheTestDatabase(t *testing.T) {
	s := startSandbox(t)
	ctx := context.Background()
	pg, err := postgres.Run(ctx, "postgres:18-alpine", postgres.WithPassword("x"), testcontainers.WithTmpfs(map[string]string{"/var/lib/postgresql": ""}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(pg) })
	ip, err := pg.ContainerIP(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := pg.MappedPort(ctx, "5432/tcp")
	if err != nil {
		t.Fatal(err)
	}
	targets := []string{net.JoinHostPort(ip, "5432"), "host.docker.internal:" + port.Port()}
	targets = append(targets, prefixJoin(hostAddrs(t), port.Port())...)
	if gateway := docker(t, "network", "inspect", "bridge", "--format", "{{range .IPAM.Config}}{{.Gateway}}{{end}}"); gateway != "" {
		targets = append(targets, net.JoinHostPort(gateway, port.Port()))
	}
	for _, target := range targets {
		if s.reaches(s.app, target) {
			t.Errorf("the fake server reached the test database through %s", target)
		}
	}
}

func TestSandboxFakeServerHasNoOutboundAccess(t *testing.T) {
	s := startSandbox(t)
	// 本机上起一个监听 0.0.0.0 当「外面的服务」：普通 Docker 网络能经网桥地址连到它，假服务不能。
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	targets := []string{"1.1.1.1:443", "8.8.8.8:53", "host.docker.internal:" + port}
	targets = append(targets, prefixJoin(hostAddrs(t), port)...)
	if gateway := docker(t, "network", "inspect", "bridge", "--format", "{{range .IPAM.Config}}{{.Gateway}}{{end}}"); gateway != "" {
		targets = append(targets, net.JoinHostPort(gateway, port))
	}
	for _, target := range targets {
		if s.reaches(s.app, target) {
			t.Errorf("the fake server has outbound access to %s", target)
		}
	}
}

func prefixJoin(addrs []string, port string) []string {
	out := make([]string, len(addrs))
	for i, a := range addrs {
		out[i] = net.JoinHostPort(a, port)
	}
	return out
}

func TestSandboxContainersAreLockedDown(t *testing.T) {
	s := startSandbox(t)
	if users := strings.Fields(docker(t, "ps", "-a", "--filter", "volume="+s.sock, "--format", "{{.Names}}")); len(users) != 2 || !slices.Contains(users, s.app) || !slices.Contains(users, s.fwd) {
		t.Errorf("volume %s is mounted by %v, want exactly the fake server and the forwarder", s.sock, users)
	}
	for _, name := range []string{s.app, s.fwd} {
		raw := docker(t, "inspect", name)
		var infos []struct {
			Config     struct{ User string }
			HostConfig struct {
				ReadonlyRootfs bool
				CapDrop        []string
				SecurityOpt    []string
				Memory         int64
				NanoCpus       int64
				PidsLimit      *int64
			}
			NetworkSettings struct {
				Ports map[string][]struct{ HostIP, HostPort string }
			}
		}
		if err := json.Unmarshal([]byte(raw), &infos); err != nil || len(infos) != 1 {
			t.Fatalf("inspect %s: %v", name, err)
		}
		c := infos[0]
		hc := c.HostConfig
		if !hc.ReadonlyRootfs || c.Config.User != "65534:65534" || len(hc.CapDrop) != 1 || hc.CapDrop[0] != "ALL" ||
			!strings.Contains(strings.Join(hc.SecurityOpt, ","), "no-new-privileges") || hc.Memory == 0 || hc.NanoCpus == 0 || hc.PidsLimit == nil || *hc.PidsLimit == 0 {
			t.Errorf("%s is not locked down: user=%q %+v", name, c.Config.User, hc)
		}
		for _, binds := range c.NetworkSettings.Ports {
			for _, b := range binds {
				if b.HostIP != "127.0.0.1" {
					t.Errorf("%s publishes a port on %s, want 127.0.0.1 only", name, b.HostIP)
				}
			}
		}
		if env := docker(t, "inspect", name, "--format", "{{range .Config.Env}}{{println .}}{{end}}"); strings.Contains(env, "=") && strings.Count(strings.TrimSpace(env), "\n") > 0 {
			t.Errorf("%s carries env vars: %q", name, env)
		}
	}
}
