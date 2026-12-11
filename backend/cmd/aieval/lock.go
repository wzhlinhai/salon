package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// lockEnv 可改评测锁文件的位置。锁文件不是 heavy.lock，只管评测之间别并行（并行会被接口限流，出一堆 model_error）。
const lockEnv = "AIEVAL_LOCK"

// evalLockPath 是评测锁文件：AIEVAL_LOCK，没设就是临时目录下的 salon-aieval.lock。
func evalLockPath() string {
	if path := os.Getenv(lockEnv); path != "" {
		return path
	}
	return filepath.Join(os.TempDir(), "salon-aieval.lock")
}

// acquireEvalLock 拿评测的独占文件锁（flock）；被别的评测占着就打印一行提示、排队等到释放。
// 返回的 release 关掉文件即放锁；进程退出锁也自动放，锁文件不删。
func acquireEvalLock(path string, out io.Writer) (release func(), err error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("打开评测锁文件 %s：%w", path, err)
	}
	err = flock(file, syscall.LOCK_EX|syscall.LOCK_NB)
	switch {
	case err == nil:
	case errors.Is(err, syscall.EWOULDBLOCK):
		_, _ = fmt.Fprintf(out, "另一路评测在跑（锁文件 %s），排队等待\n", path)
		if err := flock(file, syscall.LOCK_EX); err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("等待评测锁 %s：%w", path, err)
		}
		_, _ = fmt.Fprintln(out, "拿到评测锁，开始")
	default:
		_ = file.Close()
		return nil, fmt.Errorf("评测锁 %s：%w", path, err)
	}
	return func() { _ = file.Close() }, nil
}

// flock 对文件加锁，被信号打断时重试。
func flock(file *os.File, how int) error {
	for {
		err := syscall.Flock(int(file.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// lockLiveRun 是真调模型的评测在开跑前拿的锁：--replay 不调模型，不拿。
func lockLiveRun() (release func(), err error) {
	return acquireEvalLock(evalLockPath(), os.Stdout)
}
