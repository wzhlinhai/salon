package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/analysis"
)

// 这些测试起真的执行器容器（scripts/dev.sh analysis-up，墙钟期限 5 秒），验证它的隔离和资源上限。
// 所有测试共用一个容器（镜像第一次构建要下载 Python 包，慢）；没有 Docker 时跳过，CI 里（CI 变量非空）必须有。

const testWall = 5 * time.Second

var shared struct {
	once sync.Once
	name string
	root string
	sock string
	err  error
	up   bool
}

func TestMain(m *testing.M) {
	code := m.Run()
	if shared.up {
		out, err := devSh("analysis-down")
		if err != nil {
			fmt.Fprintf(os.Stderr, "analysis-down: %v\n%s", err, out)
			code = 1
		}
	}
	os.Exit(code)
}

func devSh(sub string) ([]byte, error) {
	// 镜像第一次构建要下载，可能很慢；但卡住不能拖到包的整体超时。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", filepath.Join(shared.root, "scripts/dev.sh"), sub)
	cmd.Env = append(os.Environ(), "DEV_ANALYSIS_NAME="+shared.name, "DEV_ANALYSIS_WALL="+testWall.String())
	// 超时要杀整个进程组：docker build、go build 等孙进程攥着输出管道，只杀 bash 的话 CombinedOutput 照样等到它们结束。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 15 * time.Second
	return cmd.CombinedOutput()
}

// executor 返回连着共用容器的客户端；第一次调用时起容器。
func executor(t *testing.T) *analysis.Client {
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
		shared.sock = filepath.Join(root, ".dev", "analysis-"+shared.name, "sock", "analysis.sock")
		shared.up = true // 起到一半失败也要 down
		if out, err := devSh("analysis-up"); err != nil {
			shared.err = fmt.Errorf("analysis-up: %w\n%s", err, out)
		}
	})
	if errors.Is(shared.err, errSkip) {
		t.Skip("docker is not available")
	}
	if shared.err != nil {
		t.Fatal(shared.err)
	}
	return analysis.NewClient(shared.sock)
}

var errSkip = errors.New("skip")

func container() string { return "salon-analysis-app-" + shared.name }

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func runPy(t *testing.T, c *analysis.Client, files map[string][]byte, code string) analysis.Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := c.Run(ctx, files, code)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

func TestAnalysisHasNoNetwork(t *testing.T) {
	c := executor(t)
	if mode := docker(t, "inspect", container(), "--format", "{{.HostConfig.NetworkMode}}"); mode != "none" {
		t.Errorf("NetworkMode = %q, want none", mode)
	}
	res := runPy(t, c, nil, `
import socket
for target in [("1.1.1.1", 443), ("8.8.8.8", 53), ("172.17.0.1", 22)]:
    try:
        socket.create_connection(target, timeout=2)
        print("connected", target)
    except OSError as e:
        print("blocked", target)
try:
    socket.getaddrinfo("example.com", 80)
    print("resolved")
except OSError:
    print("no dns")
`)
	if strings.Contains(res.Output, "connected") || strings.Contains(res.Output, "resolved") || strings.Count(res.Output, "blocked") != 3 || !strings.Contains(res.Output, "no dns") {
		t.Fatalf("task reached the network: %q", res.Output)
	}
}

func TestAnalysisCannotWriteTheRootFilesystem(t *testing.T) {
	c := executor(t)
	res := runPy(t, c, nil, `
for path in ["/etc/x", "/usr/x", "/opt/mpl/x", "/analysisexec", "/root-file"]:
    try:
        open(path, "w").write("x")
        print("wrote", path)
    except OSError as e:
        print("blocked", path, e.errno)
open("scratch.txt", "w").write("ok")
print("scratch ok")
`)
	if strings.Contains(res.Output, "wrote") || strings.Count(res.Output, "blocked") != 5 || !strings.Contains(res.Output, "scratch ok") {
		t.Fatalf("root filesystem is writable: %q", res.Output)
	}
}

func TestAnalysisTaskCannotSeeWhatAnEarlierTaskLeft(t *testing.T) {
	c := executor(t)
	first := runPy(t, c, map[string][]byte{"secret.csv": []byte("a\n1\n")}, `
import os, subprocess
open("leftover.txt", "w").write("x")
open("/dev/shm/leak.txt", "w").write("x")
# 任务自己在 /dev/shm 里建带粘滞位的目录（里面的文件执行器既不是文件也不是目录的属主，删它要 CAP_FOWNER）和权限为 0 的目录（要 CAP_DAC_OVERRIDE）。
os.makedirs("/dev/shm/sticky")
os.chmod("/dev/shm/sticky", 0o1777)
open("/dev/shm/sticky/f", "w").write("x")
os.makedirs("/dev/shm/closed")
open("/dev/shm/closed/f", "w").write("x")
os.chmod("/dev/shm/closed", 0)
for path in ["/work/leak.txt", "/sock/leak.txt"]:
    try:
        open(path, "w").write("x")
        print("wrote", path)
    except OSError:
        print("denied", path)
# 逃出进程组的后台进程
p = subprocess.Popen(["sleep", "600"], start_new_session=True)
print("pid", p.pid)
`)
	_, pid, ok := strings.Cut(first.Output, "pid ")
	pid = strings.TrimSpace(pid)
	if first.ExitCode != 0 || !ok || strings.Contains(first.Output, "wrote") || strings.Count(first.Output, "denied") != 2 {
		t.Fatalf("first task: %+v", first)
	}
	second := runPy(t, c, nil, fmt.Sprintf(`
import glob, os
found = [p for pattern in ["/work/*", "/work/.*", "/dev/shm/*", "/sock/*", "/proc/%s"] for p in glob.glob(pattern)]
print("found", sorted(found))
print("cwd", sorted(os.listdir(".")))
`, pid))
	if !strings.Contains(second.Output, "found ['/sock/analysis.sock', '/work/task-") {
		t.Errorf("unexpected visible paths: %q", second.Output)
	}
	// 只剩 socket 和这个任务自己的目录：没有前一个任务写下的文件、没有它留下的进程。
	for _, leaked := range []string{"leak.txt", "/proc/" + pid, "secret.csv", "leftover.txt"} {
		if strings.Contains(second.Output, leaked) {
			t.Errorf("second task sees %q: %q", leaked, second.Output)
		}
	}
}

func TestAnalysisInfiniteLoopIsKilledByTheDeadline(t *testing.T) {
	c := executor(t)
	start := time.Now()
	res := runPy(t, c, nil, "while True:\n    pass\n")
	if !res.TimedOut || res.ExitCode != -1 || !strings.Contains(res.Output, "已终止") {
		t.Fatalf("loop was not killed by the deadline: %+v", res)
	}
	if elapsed := time.Since(start); elapsed > testWall+10*time.Second {
		t.Errorf("took %v, deadline is %v", elapsed, testWall)
	}
	// 执行器还活着，也没有留着死循环占 CPU。
	if again := runPy(t, c, nil, "print('alive')"); strings.TrimSpace(again.Output) != "alive" {
		t.Errorf("executor is not usable after a timeout: %+v", again)
	}
}

func TestAnalysisMemoryLimit(t *testing.T) {
	c := executor(t)
	res := runPy(t, c, nil, `
data = bytearray(1536 * 1024 * 1024)
print("allocated")
`)
	if res.ExitCode == 0 || strings.Contains(res.Output, "allocated") || !strings.Contains(res.Output, "MemoryError") {
		t.Fatalf("task exceeded the memory limit: %+v", res)
	}
	if ok := runPy(t, c, nil, "x = bytearray(100 * 1024 * 1024)\nprint('fine')"); strings.TrimSpace(ok.Output) != "fine" {
		t.Errorf("a 100 MB allocation should be fine: %+v", ok)
	}
}

func TestAnalysisForkBombIsStoppedByThePidLimit(t *testing.T) {
	c := executor(t)
	res := runPy(t, c, nil, `
import os, time
n = 0
try:
    while True:
        pid = os.fork()
        if pid == 0:
            time.sleep(30)
            os._exit(0)
        n += 1
except OSError:
    print("blocked after", n)
`)
	var n int
	if _, err := fmt.Sscanf(res.Output, "blocked after %d", &n); err != nil || n == 0 || n >= 128 {
		t.Fatalf("fork bomb output = %+v", res)
	}
	if again := runPy(t, c, nil, "print('alive')"); strings.TrimSpace(again.Output) != "alive" {
		t.Errorf("executor is not usable after a fork bomb: %+v", again)
	}
}

func TestAnalysisDrawsChineseCharts(t *testing.T) {
	c := executor(t)
	csv := "项目,人数\n染发,12\n烫发,8\n剪发,20\n"
	res := runPy(t, c, map[string][]byte{"project_counts.csv": []byte(csv)}, `
import warnings
import matplotlib
import matplotlib.pyplot as plt
import matplotlib.font_manager as fm
import pandas as pd
caught = warnings.catch_warnings(record=True)
log = caught.__enter__()
warnings.simplefilter("always")
df = pd.read_csv("project_counts.csv")
print(df.sum(numeric_only=True).to_dict())
print(fm.findfont(matplotlib.rcParams["font.sans-serif"][0]))
fig, ax = plt.subplots()
ax.bar(df["项目"], df["人数"])
ax.set_title("各项目人数")
ax.set_ylabel("人数 -1")
fig.savefig("chart.png")
# 缺字形或找不到默认字体时 matplotlib 只发警告，画出来是方框
print("bad", [str(w.message) for w in log if "Glyph" in str(w.message) or "findfont" in str(w.message)])
`)
	if res.ExitCode != 0 || !strings.Contains(res.Output, "wqy") || !strings.Contains(res.Output, "'人数': 40") || !strings.Contains(res.Output, "bad []") {
		t.Fatalf("chart task failed: %+v", res)
	}
	if len(res.Images) != 1 || res.Images[0].Name != "chart.png" || !bytes.HasPrefix(res.Images[0].PNG, []byte("\x89PNG")) {
		t.Fatalf("images = %d, want one PNG named chart.png", len(res.Images))
	}
}

func TestAnalysisLimitsOutputAndImages(t *testing.T) {
	c := executor(t)
	res := runPy(t, c, nil, `
import numpy as np
import matplotlib
import matplotlib.pyplot as plt
for name in "abcdef":
    fig = plt.figure(figsize=(1, 1))
    fig.savefig(name + ".png")
    plt.close(fig)
plt.imsave("z_big.png", np.random.default_rng(1).integers(0, 255, (1000, 1000, 3), dtype=np.uint8))
print("x" * 100000)
`)
	var names []string
	for _, img := range res.Images {
		names = append(names, img.Name)
	}
	if strings.Join(names, ",") != "a.png,b.png,c.png,d.png" {
		t.Errorf("images = %v, want the first four by name", names)
	}
	if !res.Truncated || len(res.Output) > analysis.MaxOutputBytes {
		t.Errorf("output truncated=%v len=%d", res.Truncated, len(res.Output))
	}
	for _, want := range []string{"z_big.png 超过", "超出最多 4 张"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("output lacks the note %q: %q", want, res.Output[max(0, len(res.Output)-400):])
		}
	}
}

func TestAnalysisRunsOneTaskAtATime(t *testing.T) {
	c := executor(t)
	start := time.Now()
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runPy(t, c, nil, "import time\ntime.sleep(2)\n")
		}()
	}
	wg.Wait()
	if elapsed := time.Since(start); elapsed < 3800*time.Millisecond {
		t.Errorf("two 2-second tasks finished in %v: they ran at the same time", elapsed)
	}
}

func TestAnalysisTaskDoesNotInheritTheEnvironment(t *testing.T) {
	c := executor(t)
	res := runPy(t, c, nil, "import os, json\nprint(json.dumps(sorted(os.environ)))")
	var keys []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.Output)), &keys); err != nil {
		t.Fatalf("output = %q: %v", res.Output, err)
	}
	for _, k := range keys {
		if k == "GPG_KEY" || k == "PYTHON_VERSION" || k == "PYTHON_SHA256" {
			t.Errorf("task inherited %s from the image environment: %v", k, keys)
		}
	}
}

func TestAnalysisContainerIsLockedDown(t *testing.T) {
	executor(t)
	name := container()
	var infos []struct {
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
			Tmpfs          map[string]string
		}
		NetworkSettings struct {
			Ports map[string][]struct{ HostIP, HostPort string }
		}
	}
	if err := json.Unmarshal([]byte(docker(t, "inspect", name)), &infos); err != nil || len(infos) != 1 {
		t.Fatalf("inspect: %v", err)
	}
	c := infos[0]
	hc := c.HostConfig
	wantCaps := []string{"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_FOWNER", "CAP_KILL", "CAP_SETGID", "CAP_SETUID"}
	gotCaps := slices.Sorted(slices.Values(hc.CapAdd))
	if !slices.Equal(gotCaps, wantCaps) || hc.RestartPolicy.Name != "unless-stopped" {
		t.Errorf("CapAdd = %v, restart = %q; want %v and unless-stopped", gotCaps, hc.RestartPolicy.Name, wantCaps)
	}
	if !hc.ReadonlyRootfs || c.Config.User != "0:0" || len(hc.CapDrop) != 1 || hc.CapDrop[0] != "ALL" ||
		!strings.Contains(strings.Join(hc.SecurityOpt, ","), "no-new-privileges") || hc.Memory == 0 || hc.NanoCpus == 0 || hc.PidsLimit == nil || *hc.PidsLimit == 0 {
		t.Errorf("not locked down: user=%q %+v", c.Config.User, hc)
	}
	if len(c.NetworkSettings.Ports) != 0 {
		t.Errorf("container publishes ports: %v", c.NetworkSettings.Ports)
	}
	if work := hc.Tmpfs["/work"]; !strings.Contains(work, "noexec") {
		t.Errorf("/work tmpfs = %q, want noexec", work)
	}
	if users := strings.Fields(docker(t, "ps", "-a", "--filter", "volume=salon-analysis-sock-"+shared.name, "--format", "{{.Names}}")); len(users) != 1 || users[0] != name {
		t.Errorf("the socket volume is mounted by %v, want only the executor", users)
	}
}

func TestAnalysisTaskRunsAsAnUnprivilegedUser(t *testing.T) {
	c := executor(t)
	res := runPy(t, c, nil, `
import os
print("ids", os.getuid(), os.geteuid(), os.getgid(), os.getegid(), os.getgroups())
caps = [l.split()[1] for l in open("/proc/self/status") if l.startswith(("CapEff", "CapPrm", "CapInh", "CapAmb"))]
print("caps", caps)
print("nnp", [l.split()[1] for l in open("/proc/self/status") if l.startswith("NoNewPrivs")])
`)
	zero := "0000000000000000"
	want := "ids 65534 65534 65534 65534 []\ncaps ['" + zero + "', '" + zero + "', '" + zero + "', '" + zero + "']\nnnp ['1']\n"
	if res.Output != want {
		t.Fatalf("task identity:\n%s\nwant:\n%s", res.Output, want)
	}
}

func TestAnalysisTaskCannotReplaceTheSocket(t *testing.T) {
	c := executor(t)
	res := runPy(t, c, nil, `
import os, socket
def attempt(name, fn):
    try:
        fn()
        print("succeeded", name)
    except OSError:
        print("denied", name)
attempt("remove", lambda: os.remove("/sock/analysis.sock"))
attempt("rename", lambda: os.rename("/sock/analysis.sock", "/sock/old.sock"))
attempt("write", lambda: open("/sock/junk", "w"))
attempt("chmod dir", lambda: os.chmod("/sock", 0o777))
def bind():
    s = socket.socket(socket.AF_UNIX)
    s.bind("/sock/analysis.sock")
attempt("bind", bind)
def connect():
    s = socket.socket(socket.AF_UNIX)
    s.connect("/sock/analysis.sock")
attempt("connect", connect)
`)
	if strings.Contains(res.Output, "succeeded") || strings.Count(res.Output, "denied") != 6 {
		t.Fatalf("task touched the socket directory: %q", res.Output)
	}
	// 后面的任务照常经原来的 socket 跑。
	if again := runPy(t, c, nil, "print('alive')"); strings.TrimSpace(again.Output) != "alive" {
		t.Errorf("executor is not usable after the attempts: %+v", again)
	}
}

func TestAnalysisTaskCannotReadOrTraceTheExecutor(t *testing.T) {
	c := executor(t)
	res := runPy(t, c, nil, `
import ctypes, os
def attempt(name, fn):
    try:
        fn()
        print("succeeded", name)
    except OSError:
        print("denied", name)
attempt("mem", lambda: open("/proc/1/mem", "rb").read(1))
attempt("environ", lambda: open("/proc/1/environ", "rb").read(1))
attempt("maps", lambda: open("/proc/1/maps", "rb").read(1))
libc = ctypes.CDLL(None, use_errno=True)
# PTRACE_ATTACH = 16
if libc.ptrace(16, 1, 0, 0) == -1:
    print("denied ptrace", os.strerror(ctypes.get_errno()))
else:
    print("succeeded ptrace")
# process_vm_readv 读 1 号进程
buf = ctypes.create_string_buffer(8)
class IOV(ctypes.Structure):
    _fields_ = [("base", ctypes.c_void_p), ("len", ctypes.c_size_t)]
local, remote = IOV(ctypes.addressof(buf), 8), IOV(0x400000, 8)
if libc.process_vm_readv(1, ctypes.byref(local), 1, ctypes.byref(remote), 1, 0) == -1:
    print("denied process_vm_readv errno", ctypes.get_errno())
else:
    print("succeeded process_vm_readv")
`)
	// process_vm_readv 要的是权限被拒（EPERM=1），不是远端地址无效（EFAULT=14）之类别的错。
	if strings.Contains(res.Output, "succeeded") || strings.Count(res.Output, "denied") != 5 || !strings.Contains(res.Output, "denied process_vm_readv errno 1\n") {
		t.Fatalf("task reached the executor process: %q", res.Output)
	}
}

func TestAnalysisSkipsImagesThatAreNotRegularFilesOrAreInputs(t *testing.T) {
	c := executor(t)
	pngBytes := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("x", 20))
	// 去掉 O_NONBLOCK，读 fifo.png 的 open 会永远阻塞：期限短一点，卡住就重启容器（不拖累后面的测试）再报失败。
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := c.Run(ctx, map[string][]byte{"input.png": pngBytes}, `
import os
os.mkfifo("fifo.png")
os.symlink("/etc/passwd", "link.png")
os.symlink("input.png", "link2.png")
data = open("input.png", "rb").read()
open("long" + "n" * 70 + ".png", "wb").write(data)
open("input.png", "wb").write(data)
open("real.png", "wb").write(data)
print("done")
`)
	if err != nil {
		docker(t, "restart", "-t", "1", container())
		t.Fatalf("Run: %v (executor hung on a FIFO?)", err)
	}
	var names []string
	for _, img := range res.Images {
		names = append(names, img.Name)
	}
	if res.ExitCode != 0 || strings.Join(names, ",") != "real.png" {
		t.Fatalf("exit=%d images=%v output=%q, want only real.png", res.ExitCode, names, res.Output)
	}
	if strings.Contains(res.Output, "不是 PNG") {
		t.Errorf("a FIFO or symlink was read as an image: %q", res.Output)
	}
	if !strings.Contains(res.Output, "名字不合规") {
		t.Errorf("no note for the over-long name: %q", res.Output)
	}
}

func TestAnalysisFifoSwappedInByAStragglerCannotHangTheExecutor(t *testing.T) {
	c := executor(t)
	// 逃出进程组的后代不停把 chart.png 在 FIFO 和普通文件之间换：执行器先杀光再读，不会卡在 open 上。
	res := runPy(t, c, nil, `
import os, subprocess, sys
code = """
import os
while True:
    try:
        os.remove('chart.png')
        os.mkfifo('chart.png')
        os.remove('chart.png')
        open('chart.png', 'wb').write(b'\\x89PNG\\r\\n\\x1a\\n')
    except OSError:
        pass
"""
subprocess.Popen([sys.executable, "-c", code], start_new_session=True)
import time
time.sleep(0.3)
print("done")
`)
	if res.ExitCode != 0 || !strings.Contains(res.Output, "done") {
		t.Fatalf("task: %+v", res)
	}
	if again := runPy(t, c, nil, "print('alive')"); strings.TrimSpace(again.Output) != "alive" {
		t.Errorf("executor is not usable after a straggler: %+v", again)
	}
}

func TestAnalysisTaskCannotLeaveIPCObjectsForTheNextTask(t *testing.T) {
	c := executor(t)
	// SysV 共享内存、消息队列、信号量和 POSIX 消息队列在进程被杀后还留在内核里，是任务之间的通道；容器的 sysctl 和 ulimit -q 0 让它们建不出来。
	const probe = `
import ctypes, os
libc = ctypes.CDLL(None, use_errno=True)
IPC_CREAT, IPC_EXCL = 0o1000, 0o2000
KEY = 0x5a11
def attempt(name, fn):
    ctypes.set_errno(0)
    r = fn()
    print(name, "created" if r not in (-1, None) and r != ctypes.c_void_p(-1).value else "refused", ctypes.get_errno())
attempt("shm", lambda: libc.shmget(KEY, 4096, IPC_CREAT | 0o666))
attempt("msg", lambda: libc.msgget(KEY, IPC_CREAT | 0o666))
attempt("sem", lambda: libc.semget(KEY, 1, IPC_CREAT | 0o666))
libc.mq_open.restype = ctypes.c_int
attempt("mq", lambda: libc.mq_open(b"/leak", os.O_CREAT | os.O_RDWR, 0o666, None))
`
	for i := range 2 { // 第二个任务也建不出来、也看不到前一个任务的（什么都没留下）
		res := runPy(t, c, nil, probe)
		if res.ExitCode != 0 || strings.Count(res.Output, "refused") != 4 || strings.Contains(res.Output, "created") {
			t.Fatalf("task %d created an IPC object that outlives it: %q", i+1, res.Output)
		}
	}
	// 以不带 IPC_CREAT 的方式找前一个任务可能留下的对象：不存在。
	res := runPy(t, c, nil, `
import ctypes
libc = ctypes.CDLL(None, use_errno=True)
print("shm", libc.shmget(0x5a11, 0, 0), "msg", libc.msgget(0x5a11, 0), "sem", libc.semget(0x5a11, 0, 0))
`)
	if strings.TrimSpace(res.Output) != "shm -1 msg -1 sem -1" {
		t.Errorf("an earlier task left an IPC object: %q", res.Output)
	}
}

func TestAnalysisExitsAndRestartsWhenItsSocketIsReplaced(t *testing.T) {
	c := executor(t)
	restarts := func() int {
		n, err := strconv.Atoi(docker(t, "inspect", "--format", "{{.RestartCount}}", container()))
		if err != nil {
			t.Fatalf("RestartCount: %v", err)
		}
		return n
	}
	before := restarts()
	// 任务还在跑时，从容器外（docker exec 默认 root，任务做不到）把 socket 文件删掉：任务结束后执行器发现 socket 不是启动时的文件，退出。
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		_, err := c.Run(ctx, nil, "import time\ntime.sleep(2)\nprint('x')")
		done <- err
	}()
	time.Sleep(time.Second)
	docker(t, "exec", container(), "rm", "/sock/analysis.sock")
	if err := <-done; !errors.Is(err, analysis.ErrUnavailable) {
		t.Fatalf("Run = %v, want ErrUnavailable (the executor must exit instead of answering)", err)
	}
	// Docker 拉起它，socket 在宿主机上的同一个路径重新出现，新任务能跑。
	deadline := time.Now().Add(60 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		res, err := c.Run(ctx, nil, "print('alive')")
		cancel()
		if err == nil && strings.TrimSpace(res.Output) == "alive" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("executor did not come back: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if got := restarts(); got != before+1 {
		t.Errorf("RestartCount = %d, want %d", got, before+1)
	}
}
