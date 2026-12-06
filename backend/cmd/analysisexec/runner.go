package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/analysis"
)

// runner 在新子进程和新临时目录里跑一个任务；调用方保证同一时间只调一个 run。
type runner struct {
	work, mpl, python string
	wall              time.Duration
	cpuSeconds        int
	memKB, fileKB     int
	sweep             bool
	clean             []string // 每个任务跑完要清空的可写位置（工作区之外，如 /dev/shm）
	taskUID, taskGID  uint32   // 任务子进程切到的用户；执行器自己是 root，任务没有任何能力
}

// errDirty 表示清场后容器里仍有残留进程或文件：执行器必须退出，让容器重启，不能带着残留接下一个任务。
var errDirty = errors.New("清场后仍有残留")

// limitScript 先设资源上限再换成 Python：-t CPU 秒、-v 地址空间 KB、-f 单文件 KB、-c 0 不写 core、-q 0 不能建 POSIX 消息队列
// （队列在进程被杀后还留在内核里，会成为任务之间的通道；SysV 共享内存、消息队列、信号量由容器的 sysctl 关掉，见 dev.sh）。
// 参数是 shell 位置参数，不拼进字符串；-I 隔离模式，-B 不写 .pyc。
const limitScript = `ulimit -c 0 -q 0 -t "$1" -v "$2" -f "$3" && exec "$4" -I -B .task.py`

// capWriter 只留前 limit 字节，多的丢掉但照样报告写成功（不让子进程卡在管道上）。
type capWriter struct {
	buf   bytes.Buffer
	limit int
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.limit - w.buf.Len(); room > 0 {
		w.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// run 跑一个任务。脚本失败、超时、被杀都体现在返回的 Result 里；只有执行器自己出问题（建目录、写文件、起不来进程）才返回 error。
func (r *runner) run(ctx context.Context, in analysis.Request) (result analysis.Result, err error) {
	// 先删任务目录，再清其余可写位置并复查；清不干净按 errDirty 处理（执行器退出重启）。
	defer func() {
		if cleanErr := r.cleanUp(); cleanErr != nil {
			result, err = analysis.Result{}, fmt.Errorf("%w：%v", errDirty, cleanErr)
		}
	}()
	dir, err := os.MkdirTemp(r.work, "task-")
	if err != nil {
		return analysis.Result{}, err
	}
	for name, data := range in.Files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return analysis.Result{}, err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".task.py"), []byte(in.Code), 0o600); err != nil {
		return analysis.Result{}, err
	}
	if err := os.CopyFS(filepath.Join(dir, ".mpl"), os.DirFS(r.mpl)); err != nil {
		return analysis.Result{}, err
	}
	// 目录和里面的东西交给任务用户；执行器（root）靠 CAP_DAC_OVERRIDE 之后照样能读和删。
	if err := chownTree(dir, int(r.taskUID), int(r.taskGID)); err != nil {
		return analysis.Result{}, err
	}

	wallCtx, cancel := context.WithTimeout(ctx, r.wall)
	defer cancel()
	cmd := exec.CommandContext(wallCtx, "bash", "-c", limitScript, "bash",
		strconv.Itoa(r.cpuSeconds), strconv.Itoa(r.memKB), strconv.Itoa(r.fileKB), r.python)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "LANG=C.UTF-8",
		"PYTHONIOENCODING=utf-8", "MPLCONFIGDIR=" + filepath.Join(dir, ".mpl"), "MPLBACKEND=Agg",
		"OPENBLAS_NUM_THREADS=1", "OMP_NUM_THREADS=1", "MKL_NUM_THREADS=1",
	}
	out := &capWriter{limit: analysis.MaxOutputBytes + 1}
	cmd.Stdout, cmd.Stderr = out, out
	// 任务以 65534 的身份跑：Credential 先 setgroups 清空附加组、再 setgid、setuid，之后子进程没有任何能力（no-new-privileges 也在）。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: &syscall.Credential{Uid: r.taskUID, Gid: r.taskGID, Groups: []uint32{}}}
	// 超时或调用方走了：杀整个进程组，不只是 bash。WaitDelay 防止逃出进程组的后代攥着管道让 Wait 不返回。
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	waitErr := cmd.Run() // 脚本非零退出、被信号杀掉、超时都不是执行器的错，看 ProcessState
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // 正常退出后组里残留的后代
	}
	// 先杀光残留进程再碰任务目录里的任何文件：逃出进程组的后代否则能在读图时把文件换成 FIFO 之类。
	if r.sweep && !killOthers() {
		return analysis.Result{}, errDirty
	}
	if ctx.Err() != nil {
		return analysis.Result{}, ctx.Err()
	}
	if cmd.ProcessState == nil { // 没起来
		return analysis.Result{}, waitErr
	}

	result = analysis.Result{ExitCode: cmd.ProcessState.ExitCode(), Output: out.buf.String(), TimedOut: wallCtx.Err() != nil}
	var notes []string
	if result.TimedOut {
		notes = append(notes, fmt.Sprintf("运行超过 %d 秒的期限，已终止", int(r.wall/time.Second)))
	} else if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		notes = append(notes, "进程被信号终止："+ws.Signal().String())
	}
	images, imageNotes, err := collectImages(dir, in.Files)
	if err != nil {
		return analysis.Result{}, err
	}
	result.Images = images
	return analysis.Clamp(result, append(notes, imageNotes...)), nil
}

// collectImages 读工作目录下的 *.png，按名字排序（任务已经被杀光，不会再改目录）：和输入文件同名的不算输出；
// 用 O_NOFOLLOW|O_NONBLOCK 打开并 fstat 确认是普通文件才读（符号链接、FIFO 之类忽略）；超过 1 MB 的不读，只留说明；
// 最多读 5 张（多一张让 Clamp 算出「超出」），其余只计数。
func collectImages(dir string, inputs map[string][]byte) ([]analysis.Image, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var images []analysis.Image
	var notes []string
	skipped := 0
	for _, e := range entries {
		if !strings.HasSuffix(strings.ToLower(e.Name()), ".png") {
			continue
		}
		if _, isInput := inputs[e.Name()]; isInput {
			continue
		}
		if !analysis.ValidImageName(e.Name()) {
			notes = append(notes, "有一张图的名字不合规，已丢弃")
			continue
		}
		f, err := os.OpenFile(filepath.Join(dir, e.Name()), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			continue // 符号链接（ELOOP）或已经没了
		}
		info, err := f.Stat()
		switch {
		case err != nil || !info.Mode().IsRegular():
		case info.Size() > analysis.MaxImageBytes:
			notes = append(notes, fmt.Sprintf("图 %s 超过 %d 字节，已丢弃", e.Name(), analysis.MaxImageBytes))
		case len(images) > analysis.MaxImages:
			skipped++
		default:
			data, err := io.ReadAll(io.LimitReader(f, analysis.MaxImageBytes+1))
			if err != nil {
				_ = f.Close()
				return nil, nil, err
			}
			images = append(images, analysis.Image{Name: e.Name(), PNG: data})
		}
		_ = f.Close()
	}
	if skipped > 0 {
		notes = append(notes, fmt.Sprintf("另有 %d 张图超出最多 %d 张，已丢弃", skipped, analysis.MaxImages))
	}
	return images, notes, nil
}

// chownTree 把 dir 和里面所有东西（含符号链接本身）的属主改成 uid:gid。
func chownTree(dir string, uid, gid int) error {
	return filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, uid, gid)
	})
}

// cleanUp 在每个任务之后清空工作区（任务目录本身也在这里）和其余可写位置（进程已在 run 里杀光），清完再读一遍：
// 删不掉、或读不了目录，都返回错误，因为留下的东西会被下一个任务看到。
func (r *runner) cleanUp() error {
	var errs []error
	for _, dir := range append([]string{r.work}, r.clean...) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, e := range entries {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				errs = append(errs, err)
			}
		}
		if left, err := os.ReadDir(dir); err != nil {
			errs = append(errs, err)
		} else if len(left) > 0 {
			errs = append(errs, fmt.Errorf("%s 清完还剩 %d 项", dir, len(left)))
		}
	}
	return errors.Join(errs...)
}

// killOthers 杀掉容器里除自己外的所有进程并回收僵尸，最多试 2 秒；返回是否清干净了。只在容器里当 1 号进程时调用。
// kill(-1) 由 1 号进程发出：内核一次性杀掉命名空间里其余所有进程，不会漏掉正在 fork 的；之后循环收尸直到 /proc 里只剩自己。
func killOthers() bool {
	self := os.Getpid()
	deadline := time.Now().Add(2 * time.Second)
	for {
		_ = syscall.Kill(-1, syscall.SIGKILL)
		for {
			var ws syscall.WaitStatus
			if pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil); pid <= 0 || err != nil {
				break
			}
		}
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return false
		}
		found := false
		for _, e := range entries {
			if pid, err := strconv.Atoi(e.Name()); err == nil && pid != self {
				found = true
			}
		}
		if !found {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}
