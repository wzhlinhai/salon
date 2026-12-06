package platformconn_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/browser"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
)

// 这个测试起真的浏览器容器（scripts/dev.sh browser-up，带假商家后台），走一遍店主远程登录：
// 开始连接 -> 截图 -> 点输入框、输短信验证码、回车 -> 完成连接 -> 运行时开只读会话看到登录后的页面 -> 断开。
// 没有 Docker 时跳过，CI 里（CI 变量非空）必须有。

var stack struct {
	once sync.Once
	name string
	root string
	err  error
	up   bool
}

var errSkip = errors.New("skip")

func TestMain(m *testing.M) {
	code := m.Run()
	if stack.up {
		if out, err := devSh("browser-down"); err != nil {
			fmt.Fprintf(os.Stderr, "browser-down: %v\n%s", err, out)
			code = 1
		}
	}
	os.Exit(code)
}

func devSh(sub string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", filepath.Join(stack.root, "scripts/dev.sh"), sub)
	cmd.Env = append(os.Environ(), "DEV_BROWSER_NAME="+stack.name, "BROWSER_FAKE_MERCHANT=on")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 15 * time.Second
	return cmd.CombinedOutput()
}

func realBrowser(t *testing.T) *browser.Client {
	t.Helper()
	stack.once.Do(func() {
		if _, err := exec.LookPath("docker"); err != nil || exec.Command("docker", "info").Run() != nil {
			if os.Getenv("CI") != "" {
				stack.err = errors.New("docker is required in CI")
			} else {
				stack.err = errSkip
			}
			return
		}
		root, err := filepath.Abs("../../..")
		if err != nil {
			stack.err = err
			return
		}
		stack.root = root
		stack.name = fmt.Sprintf("p%d%d", os.Getpid(), time.Now().UnixNano()%100000)
		stack.up = true // 起到一半失败也要 down
		if out, err := devSh("browser-up"); err != nil {
			stack.err = fmt.Errorf("browser-up: %w\n%s", err, out)
		}
	})
	if errors.Is(stack.err, errSkip) {
		t.Skip("docker is not available")
	}
	if stack.err != nil {
		t.Fatal(stack.err)
	}
	return browser.NewClient(filepath.Join(stack.root, ".dev", "browser-"+stack.name, "sock", "browser.sock"))
}

func TestConnectMerchantWithRealBrowser(t *testing.T) {
	client := realBrowser(t)
	s := optest.OpenShop(t)
	svc := platformconn.New(s.Pool, platformconn.Config{
		Browser: client, Cipher: cipher(t),
		LoginURLs: map[platformconn.Platform]string{platformconn.Meituan: "http://merchant.test:8080/login"},
	})
	s.SetPlatformConn(svc)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	start := s.Call(t, s.Owner, "start_platform_login", map[string]any{"platform": "meituan"}, 200).Body
	sid := start["session_id"].(string)
	t.Cleanup(func() { _ = client.Close(context.Background(), "login-"+sid) })
	if !strings.Contains(start["url"].(string), "/login") {
		t.Fatalf("start = %v", start)
	}
	shot := s.Call(t, s.Owner, "screenshot_platform_login", map[string]any{"session_id": sid}, 200).Body
	if len(shot["png"].(string)) < 100 {
		t.Fatalf("screenshot too small: %d", len(shot["png"].(string)))
	}
	s.Call(t, s.Owner, "click_platform_login", map[string]any{"session_id": sid, "x": 250, "y": 170}, 200)
	s.Call(t, s.Owner, "type_platform_login", map[string]any{"session_id": sid, "text": "246810"}, 200)
	s.Call(t, s.Owner, "press_platform_login", map[string]any{"session_id": sid, "key": "Enter"}, 200)
	done := s.Call(t, s.Owner, "finish_platform_login", map[string]any{"session_id": sid}, 200).Body
	if done["status"] != "connected" {
		t.Fatalf("finish = %v", done)
	}

	// 库里是密文。
	var state string
	if err := s.Pool.QueryRow(ctx, "SELECT storage_state FROM platform_connections WHERE store_id=$1 AND platform='meituan'", s.Res.StoreID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(state, "v1:") || strings.Contains(state, "ok-246810") {
		t.Fatalf("stored state is not ciphertext: %.40q", state)
	}

	// 运行时开只读会话，看到登录后的页面。
	rs, err := svc.OpenReadOnly(ctx, s.Res.TenantID, s.Res.StoreID, platformconn.Meituan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Browser.Open(ctx, rs.ID, "http://merchant.test:8080/me"); err != nil {
		t.Fatal(err)
	}
	page, err := rs.Browser.Read(ctx, rs.ID)
	if err != nil || !strings.Contains(page.Text, "已登录：ok-246810") {
		t.Fatalf("page = %q, %v", page.Text, err)
	}
	// 只读会话不能打字。
	if err := rs.Browser.Type(ctx, rs.ID, "x"); err == nil {
		t.Fatal("read-only session accepted typing")
	}
	if err := rs.End(ctx, s.Now(), false); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(ctx, rs.ID); err == nil {
		t.Fatal("End left the browser session open")
	}

	// 断开后清空，运行时拿不到登录态。
	s.Call(t, s.Owner, "disconnect_platform", map[string]any{"platform": "meituan"}, 200)
	if _, err := svc.OpenReadOnly(ctx, s.Res.TenantID, s.Res.StoreID, platformconn.Meituan); !errors.Is(err, platformconn.ErrNotConnected) {
		t.Fatalf("after disconnect: %v", err)
	}
}
