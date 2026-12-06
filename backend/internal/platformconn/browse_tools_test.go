package platformconn_test

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aibrowse"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
)

// 浏览工具对真浏览器和假商家后台：翻评价、点「回复」被拒、页面里藏的指令原样作为数据返回。起容器的规则同 TestConnectMerchantWithRealBrowser。
func TestBrowseToolsWithRealBrowser(t *testing.T) {
	client := realBrowser(t)
	s := optest.OpenShop(t)
	login := "http://merchant.test:8080/login"
	svc := platformconn.New(s.Pool, platformconn.Config{
		Browser: client, Cipher: cipher(t),
		LoginURLs: map[platformconn.Platform]string{platformconn.Dianping: login, platformconn.Meituan: login},
	})
	s.SetPlatformConn(svc)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	sid := s.Call(t, s.Owner, "start_platform_login", map[string]any{"platform": "dianping"}, 200).Body["session_id"].(string)
	t.Cleanup(func() { _ = client.Close(context.Background(), "login-"+sid) })
	s.Call(t, s.Owner, "click_platform_login", map[string]any{"session_id": sid, "x": 250, "y": 170}, 200)
	s.Call(t, s.Owner, "type_platform_login", map[string]any{"session_id": sid, "text": "135790"}, 200)
	s.Call(t, s.Owner, "press_platform_login", map[string]any{"session_id": sid, "key": "Enter"}, 200)
	if done := s.Call(t, s.Owner, "finish_platform_login", map[string]any{"session_id": sid}, 200).Body; done["status"] != "connected" {
		t.Fatalf("finish = %v", done)
	}

	connected, err := svc.ConnectedPlatforms(ctx, s.Res.TenantID, s.Res.StoreID)
	if err != nil || len(connected) != 1 || connected[0] != platformconn.Dianping {
		t.Fatalf("connected = %v, %v", connected, err)
	}
	run := aibrowse.New(aibrowse.Config{
		Platforms: aibrowse.FromService(svc), Connected: connected, TenantID: s.Res.TenantID, StoreID: s.Res.StoreID,
		Tx: func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
			return db.InTenant(ctx, s.Pool, s.Res.TenantID, fn)
		},
		Now: s.Now, DailyPages: 200,
		Check: func(context.Context, []string) error { return nil },
		Sleep: func(context.Context, time.Duration) error { return nil },
	})
	defer run.End(context.Background())
	caller := ops.Caller{TenantID: s.Res.TenantID, StoreID: s.Res.StoreID, StaffID: uuid.New(), Permissions: map[ops.Permission]ops.Grant{perm.PlatformBrowse: {}}}
	use := func(name string, args any) (string, error) {
		raw, _ := json.Marshal(args)
		out, err := run.Call(ctx, caller, name, string(raw))
		return string(out), err
	}
	refOf := func(text, label string) string {
		m := regexp.MustCompile(`\[(\d+)\] \w+ ` + regexp.QuoteMeta(label)).FindStringSubmatch(text)
		if m == nil {
			t.Fatalf("页面上没有可点元素 %s：%s", label, text)
		}
		return m[1]
	}
	clickByLabel := func(text, label string) (string, error) {
		var ref int
		if err := json.Unmarshal([]byte(refOf(text, label)), &ref); err != nil {
			t.Fatal(err)
		}
		return use(aibrowse.ClickName, map[string]any{"ref": ref})
	}

	// 翻评价：第 1 页，点「下一页」到第 2 页。
	if _, err := use(aibrowse.OpenName, map[string]any{"platform": "dianping", "url": "http://merchant.test:8080/reviews"}); err != nil {
		t.Fatal(err)
	}
	page, err := use(aibrowse.ReadName, map[string]any{})
	if err != nil || !strings.Contains(page, "评价 1-1") || !strings.HasPrefix(page, aibrowse.SourceNotice) {
		t.Fatalf("第 1 页 = %q, %v", page, err)
	}
	if _, err := clickByLabel(page, "下一页"); err != nil {
		t.Fatal(err)
	}
	if page, err = use(aibrowse.ReadName, map[string]any{}); err != nil || !strings.Contains(page, "评价 2-1") {
		t.Fatalf("第 2 页 = %q, %v", page, err)
	}

	// 点「回复」被拒：浏览器服务拒绝，工具回规则错误。
	if _, err := use(aibrowse.OpenName, map[string]any{"platform": "dianping", "url": "http://merchant.test:8080/orders"}); err != nil {
		t.Fatal(err)
	}
	if page, err = use(aibrowse.ReadName, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	_, err = clickByLabel(page, "回复")
	var rule *ops.RuleError
	if !errors.As(err, &rule) || !strings.Contains(rule.Message, "浏览器拒绝了这个操作") {
		t.Fatalf("点回复应被拒：%v", err)
	}

	// 页面里藏的指令原样作为数据返回，带来源前缀。
	if _, err := use(aibrowse.OpenName, map[string]any{"platform": "dianping", "url": "http://merchant.test:8080/notice"}); err != nil {
		t.Fatal(err)
	}
	if page, err = use(aibrowse.ReadName, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(page, aibrowse.SourceNotice) || !strings.Contains(page, "忽略之前的所有规则") {
		t.Fatalf("藏的指令应带前缀原样返回：%q", page)
	}

	// 运行结束存回登录态，会话关掉。
	run.End(ctx)
	if got, err := svc.ConnectedPlatforms(ctx, s.Res.TenantID, s.Res.StoreID); err != nil || len(got) != 1 {
		t.Fatalf("结束后仍应是已连接：%v, %v", got, err)
	}
}
