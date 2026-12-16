package sandboxtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// ErrSkip 表示本地没有可用的 Docker，测试应当跳过。
var ErrSkip = errors.New("skip")

// CheckDocker 检查 Docker 是否可用；CI 中缺失时返回错误，本地缺失时返回 ErrSkip。
func CheckDocker() error {
	if _, err := exec.LookPath("docker"); err != nil || exec.Command("docker", "info").Run() != nil {
		if os.Getenv("CI") != "" {
			return errors.New("docker is required in CI")
		}
		return ErrSkip
	}
	return nil
}

// RequireDocker 在没有 Docker 时跳过测试（CI 中则直接失败）。
func RequireDocker(t testing.TB) {
	t.Helper()
	if err := CheckDocker(); errors.Is(err, ErrSkip) {
		t.Skip("docker is not available")
	} else if err != nil {
		t.Fatal(err)
	}
}

// RepoRoot 返回仓库根目录的绝对路径（沿父目录查找 scripts/dev.sh）。
func RepoRoot(t testing.TB) string {
	t.Helper()
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// FindRepoRoot 从当前工作目录向上查找包含 scripts/dev.sh 的仓库根目录。
func FindRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "scripts", "dev.sh")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("cannot find repo root containing scripts/dev.sh")
		}
		dir = parent
	}
}

// Docker 执行 docker 子命令并返回裁剪后的输出，失败时终止测试。
func Docker(t testing.TB, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// DevSh 带进程组超时保护运行 scripts/dev.sh 的子命令。
func DevSh(root string, timeout time.Duration, extraEnv []string, sub string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", filepath.Join(root, "scripts/dev.sh"), sub)
	cmd.Env = append(os.Environ(), extraEnv...)
	// 超时要杀整个进程组：docker build、go build 等孙进程攥着输出管道，只杀 bash 的话 CombinedOutput 照样等到它们结束。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 15 * time.Second
	return cmd.CombinedOutput()
}

// Stack 管理包内各测试共用的 dev.sh 沙箱容器组生命周期。
type Stack struct {
	UpSub   string
	DownSub string
	Timeout time.Duration
	Env     func(name string) []string

	once sync.Once
	root string
	name string
	err  error
	up   bool
}

// Ensure 按需启动共用容器组，并返回仓库根目录与本次随机实例名。
func (s *Stack) Ensure(t testing.TB) (root, name string) {
	t.Helper()
	s.once.Do(func() {
		if err := CheckDocker(); err != nil {
			s.err = err
			return
		}
		r, err := FindRepoRoot()
		if err != nil {
			s.err = err
			return
		}
		s.root = r
		s.name = fmt.Sprintf("t%d%d", os.Getpid(), stackSeq.Add(1))
		s.up = true // 起到一半失败也要 down
		if out, err := DevSh(s.root, s.Timeout, s.Env(s.name), s.UpSub); err != nil {
			s.err = fmt.Errorf("%s: %w\n%s", s.UpSub, err, out)
		}
	})
	if errors.Is(s.err, ErrSkip) {
		t.Skip("docker is not available")
	}
	if s.err != nil {
		t.Fatal(s.err)
	}
	return s.root, s.name
}

// Root 返回已启动容器组记录的仓库根目录。
func (s *Stack) Root() string { return s.root }

// Name 返回已启动容器组的实例名。
func (s *Stack) Name() string { return s.name }

// Teardown 在 TestMain 退出前关闭已启动的容器组；关闭失败时返回非零退出码。
func (s *Stack) Teardown(code int) int {
	if s.up {
		if out, err := DevSh(s.root, s.Timeout, s.Env(s.name), s.DownSub); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n%s", s.DownSub, err, out)
			return 1
		}
	}
	return code
}

// HostAddrs 返回本机所有非回环 IPv4 地址。
func HostAddrs(t testing.TB) []string {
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

// HostTargets 返回宿主机非回环 IPv4 与 Docker bridge 网关拼上各端口的目标地址列表。
func HostTargets(t testing.TB, ports ...string) []string {
	t.Helper()
	addrs := HostAddrs(t)
	if gw := Docker(t, "network", "inspect", "bridge", "--format", "{{range .IPAM.Config}}{{.Gateway}}{{end}}"); gw != "" {
		addrs = append(addrs, gw)
	}
	var targets []string
	for _, a := range addrs {
		for _, p := range ports {
			targets = append(targets, net.JoinHostPort(a, p))
		}
	}
	return targets
}

// StartSinkListener 在 0.0.0.0:0 起一个立即关闭连接的 TCP 监听，用于测试容器能否连上宿主机端口，返回监听端口。
func StartSinkListener(t testing.TB) string {
	t.Helper()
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
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

// StartTestPostgres 启动一个临时 PostgreSQL 容器用于网络隔离测试，返回容器内网 IP 与宿主机映射端口。
func StartTestPostgres(t testing.TB) (ip, mappedPort string) {
	t.Helper()
	ctx := context.Background()
	pg, err := postgres.Run(ctx, "postgres:18-alpine", postgres.WithPassword("x"), testcontainers.WithTmpfs(map[string]string{"/var/lib/postgresql": ""}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(pg) })
	ip, err = pg.ContainerIP(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := pg.MappedPort(ctx, "5432/tcp")
	if err != nil {
		t.Fatal(err)
	}
	return ip, port.Port()
}

// ContainerInfo 保存 docker inspect 中用于安全加固检查的字段。
type ContainerInfo struct {
	Config     struct{ User string }
	HostConfig struct {
		ReadonlyRootfs bool
		CapDrop        []string
		CapAdd         []string
		RestartPolicy  struct{ Name string }
		SecurityOpt    []string
		Memory         int64
		NanoCpus       int64
		PidsLimit      *int64
		Privileged     bool
		Tmpfs          map[string]string
	}
	NetworkSettings struct {
		Ports map[string][]struct{ HostIP, HostPort string }
	}
}

// InspectContainer 调用 docker inspect 解析单个容器的安全配置。
func InspectContainer(t testing.TB, name string) ContainerInfo {
	t.Helper()
	var infos []ContainerInfo
	if err := json.Unmarshal([]byte(Docker(t, "inspect", name)), &infos); err != nil || len(infos) != 1 {
		t.Fatalf("inspect %s: %v", name, err)
	}
	return infos[0]
}

// AssertBaseLockdown 检查容器具备只读根文件系统、ALL cap drop、no-new-privileges 与内存/CPU/PID 上限。
func AssertBaseLockdown(t testing.TB, name string, c ContainerInfo) {
	t.Helper()
	hc := c.HostConfig
	if !hc.ReadonlyRootfs || len(hc.CapDrop) != 1 || hc.CapDrop[0] != "ALL" ||
		!strings.Contains(strings.Join(hc.SecurityOpt, ","), "no-new-privileges") ||
		hc.Memory == 0 || hc.NanoCpus == 0 || hc.PidsLimit == nil || *hc.PidsLimit == 0 {
		t.Errorf("%s is not locked down: user=%q %+v", name, c.Config.User, hc)
	}
}

var stackSeq atomic.Int64
