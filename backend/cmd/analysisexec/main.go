// analysisexec 是数据分析的隔离执行器（ADR-0016）：常驻容器里的一个静态二进制，
// 在命名卷里的 unix socket 上收「文件 + Python 代码」，每个任务在新子进程和新临时目录里跑，拿回输出和图。
// 只在 Docker 容器里用（见 Dockerfile 和 scripts/dev.sh 的 analysis-up），容器的隔离由 docker run 参数给。
//
//	analysisexec -listen unix:/sock/analysis.sock
//
// 应答和请求的格式见 internal/analysis。同一时间只跑一个任务，后来的排队（队列满了回 503）；
// 每个任务跑完，容器里除执行器外的进程全部杀掉，可写位置（工作区 /work、/dev/shm）全部清空并复查（任务写不了 socket 目录），
// 所以不同任务互相看不到对方留下的东西；杀不干净或清不干净，执行器退出，由容器的重启策略拉起。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/analysis"
)

func main() {
	listen := flag.String("listen", "unix:/sock/analysis.sock", "监听地址，unix:/路径")
	work := flag.String("work", "/work", "任务临时目录的上级目录（容器里是 tmpfs）")
	mpl := flag.String("mpl", "/opt/mpl", "matplotlib 配置目录的模板：每个任务复制一份")
	python := flag.String("python", "python3", "Python 解释器")
	wall := flag.Duration("wall", 60*time.Second, "单个任务的墙钟期限，超时杀整个进程组")
	cpu := flag.Int("cpu", 30, "单个任务的 CPU 秒数上限（rlimit）")
	memMB := flag.Int("mem-mb", 1024, "单个任务的内存上限，单位 MB（rlimit 地址空间）")
	fileMB := flag.Int("file-mb", 50, "单个任务写单个文件的上限，单位 MB（rlimit）")
	queue := flag.Int("queue", 16, "排队加在跑的任务总数上限，超出回 503")
	mode := flag.Uint("socket-mode", 0o600, "socket 文件权限")
	sockUID := flag.Int("socket-uid", 0, "socket 和它所在目录的属主 uid：只有它（和 root）连得上；任务用户（65534）连不上也改不了这个目录")
	sockGID := flag.Int("socket-gid", 0, "socket 和它所在目录的属主 gid")
	sweep := flag.Bool("sweep", true, "每个任务后杀光容器里其余进程；只有当容器的 1 号进程才行，不在容器里（本机调试）用 -sweep=false")
	flag.Parse()
	if *sweep && os.Getpid() != 1 {
		log.Fatal("analysisexec: -sweep 要求自己是 1 号进程（容器里的入口）；别处调试用 -sweep=false")
	}
	warmThreads(4)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r := &runner{
		work: *work, mpl: *mpl, python: *python, wall: *wall,
		cpuSeconds: *cpu, memKB: *memMB << 10, fileKB: *fileMB << 10,
		// 杀「除自己外的所有进程」只在容器里（1 号进程）才安全，所以上面不是 1 号就拒绝启动。
		sweep: *sweep, taskUID: 65534, taskGID: 65534,
		clean: []string{"/dev/shm"},
	}
	if err := serve(ctx, *listen, os.FileMode(*mode), *sockUID, *sockGID, newServer(r, *queue)); err != nil {
		log.Fatalf("analysisexec: %v", err)
	}
}

// warmThreads 预先占住几个操作系统线程：容器的进程数上限（--pids-limit）把线程也算进去，
// 任务把进程数用满时（fork 炸弹），Go 运行时要是这时才去建线程就会崩溃。锁定线程的 goroutine 永远停在那里，线程就一直留着。
func warmThreads(n int) {
	var ready sync.WaitGroup
	for range n {
		ready.Add(1)
		go func() {
			runtime.LockOSThread()
			ready.Done()
			select {}
		}()
	}
	ready.Wait()
}

// serve 在 unix socket 上起 HTTP 服务，直到 ctx 结束。
func serve(ctx context.Context, listen string, mode os.FileMode, uid, gid int, s *server) error {
	path, ok := strings.CutPrefix(listen, "unix:")
	if !ok {
		return errors.New("只支持 unix:/路径 的监听地址")
	}
	_ = os.Remove(path) // 上次异常退出留下的 socket
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	// 任务用户对 socket 所在目录没有写权限（属主 uid、0755）、对 socket 没有权限（属主 uid、0600），所以它既不能换掉 socket，也连不上。
	dir := filepath.Dir(path)
	for _, p := range []string{dir, path} {
		if err := os.Chown(p, uid, gid); err != nil {
			return err
		}
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(path, mode); err != nil {
		return err
	}
	defer func() { _ = os.Remove(path) }()
	original, err := os.Stat(path)
	if err != nil {
		return err
	}
	s.socketIntact = func() bool {
		now, err := os.Stat(path)
		return err == nil && os.SameFile(original, now)
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// server 把 /run 请求排成队，一次只交给 runner 一个。
type server struct {
	r     *runner
	slots chan struct{} // 排队加在跑的任务总数
	turn  chan struct{} // 容量 1：谁拿到谁跑
	// socketIntact 报告监听的 socket 文件还是启动时的那个；每个任务后检查，变了就退出（纵深防御，正常不会发生）。
	socketIntact func() bool
}

func newServer(r *runner, queue int) *server {
	return &server{r: r, slots: make(chan struct{}, queue), turn: make(chan struct{}, 1)}
}

func (s *server) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	switch {
	case req.Method == http.MethodGet && req.URL.Path == "/healthz":
		_, _ = w.Write([]byte("ok"))
	case req.Method == http.MethodPost && req.URL.Path == "/run":
		s.handleRun(w, req)
	default:
		http.NotFound(w, req)
	}
}

// maxRequestBytes 是请求体上限：文件合计 50 MB，base64 后约 67 MB，再加余量。
const maxRequestBytes = 80 << 20

// mustExit 报告这次 run 之后执行器是否必须退出：清场没清干净（errDirty），或者监听的 socket 不是启动时那个文件了。
func (s *server) mustExit(err error) bool {
	return errors.Is(err, errDirty) || (s.socketIntact != nil && !s.socketIntact())
}

func (s *server) handleRun(w http.ResponseWriter, req *http.Request) {
	var in analysis.Request
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxRequestBytes)).Decode(&in); err != nil {
		http.Error(w, "请求体不合法: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := analysis.ValidateInput(in.Files, in.Code); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		http.Error(w, "排队的任务太多", http.StatusServiceUnavailable)
		return
	}
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-req.Context().Done():
		return
	}
	result, err := s.r.run(req.Context(), in)
	if s.mustExit(err) {
		// 宁可不可用也不带着脏状态接下一个任务：退出，由容器的重启策略拉起。
		log.Fatalf("analysisexec: 状态不干净（%v），退出", err)
	}
	if err != nil {
		if req.Context().Err() == nil {
			log.Printf("run: %v", err)
			http.Error(w, "执行器内部错误", http.StatusInternalServerError)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
