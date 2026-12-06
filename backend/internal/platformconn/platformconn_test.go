package platformconn_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/browser"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// testKey 是测试专用的固定密钥（32 字节）。
var testKey = base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))

const loginURL = "http://merchant.test:8080/login"

type fixture struct {
	*optest.Shop
	fake *fakeBrowser
	svc  *platformconn.Service
}

func cipher(t *testing.T) *platformconn.Cipher {
	t.Helper()
	c, err := platformconn.CipherFromEnv(func(string) string { return testKey })
	if err != nil || c == nil {
		t.Fatalf("cipher: %v", err)
	}
	return c
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{Shop: optest.OpenShop(t), fake: newFakeBrowser()}
	f.svc = platformconn.New(f.Pool, platformconn.Config{
		Browser: f.fake, Cipher: cipher(t),
		LoginURLs: map[platformconn.Platform]string{platformconn.Meituan: loginURL, platformconn.Dianping: loginURL},
	})
	f.SetPlatformConn(f.svc)
	return f
}

func (f *fixture) call(t *testing.T, token, op string, args any) optest.Result {
	t.Helper()
	return f.Call(t, token, op, args, 0)
}

func (f *fixture) ok(t *testing.T, token, op string, args any) map[string]any {
	t.Helper()
	return f.Call(t, token, op, args, http.StatusOK).Body
}

// reject 断言调用被拒，状态码和提示文字都对。
func reject(t *testing.T, r optest.Result, status int, detail string) {
	t.Helper()
	if r.Status != status || r.Detail() != detail {
		t.Fatalf("got %d %q, want %d %q", r.Status, r.Detail(), status, detail)
	}
}

// login 走完 开始 -> 点击 -> 输入 -> Enter，返回会话号。
func (f *fixture) login(t *testing.T, token, platform, code string) string {
	t.Helper()
	sid := f.ok(t, token, "start_platform_login", map[string]any{"platform": platform})["session_id"].(string)
	f.ok(t, token, "click_platform_login", map[string]any{"session_id": sid, "x": 250, "y": 170})
	f.ok(t, token, "type_platform_login", map[string]any{"session_id": sid, "text": code})
	f.ok(t, token, "press_platform_login", map[string]any{"session_id": sid, "key": "Enter"})
	return sid
}

func (f *fixture) connect(t *testing.T, platform, code string) {
	t.Helper()
	sid := f.login(t, f.Owner, platform, code)
	f.ok(t, f.Owner, "finish_platform_login", map[string]any{"session_id": sid})
}

func (f *fixture) status(t *testing.T, token, platform string) map[string]any {
	t.Helper()
	for _, p := range f.ok(t, token, "list_platform_connections", map[string]any{})["platforms"].([]any) {
		if m := p.(map[string]any); m["platform"] == platform {
			return m
		}
	}
	t.Fatalf("platform %s not listed", platform)
	return nil
}

func (f *fixture) stored(t *testing.T, storeID uuid.UUID, platform string) (state *string, status string, found bool) {
	t.Helper()
	rows, err := f.Pool.Query(context.Background(), "SELECT storage_state, status FROM platform_connections WHERE store_id=$1 AND platform=$2", storeID, platform)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		found = true
		if err := rows.Scan(&state, &status); err != nil {
			t.Fatal(err)
		}
	}
	return
}

func (f *fixture) sessionRows(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.Pool.QueryRow(context.Background(), "SELECT count(*) FROM platform_login_sessions WHERE store_id=$1", f.Res.StoreID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOperationsRequirePlatformBrowse(t *testing.T) {
	f := newFixture(t)
	names := map[string]bool{}
	for _, op := range f.Registry.Operations() {
		if op.Permission == perm.PlatformBrowse {
			names[op.Name] = true
			if op.AI != ops.AINone {
				t.Errorf("%s must not be available to AI", op.Name)
			}
		}
	}
	for _, name := range []string{"list_platform_connections", "start_platform_login", "screenshot_platform_login", "click_platform_login", "type_platform_login", "press_platform_login", "finish_platform_login", "disconnect_platform"} {
		if !names[name] {
			t.Errorf("%s is not guarded by platform.browse", name)
		}
	}
}

func TestPermissionDeniedWithoutPlatformBrowse(t *testing.T) {
	f := newFixture(t)
	_, stylist := f.Hire("发型师甲", "101", "stylist-a", f.Role("发型师"))
	_, manager := f.Hire("店长甲", "102", "manager-a", f.Role("店长"))
	args := map[string]map[string]any{
		"list_platform_connections": {},
		"start_platform_login":      {"platform": "meituan"},
		"screenshot_platform_login": {"session_id": uuid.New()},
		"click_platform_login":      {"session_id": uuid.New(), "x": 1, "y": 1},
		"type_platform_login":       {"session_id": uuid.New(), "text": "1"},
		"press_platform_login":      {"session_id": uuid.New(), "key": "Enter"},
		"finish_platform_login":     {"session_id": uuid.New()},
		"disconnect_platform":       {"platform": "meituan"},
	}
	for op, a := range args {
		for _, token := range []string{stylist, manager} {
			reject(t, f.call(t, token, op, a), http.StatusForbidden, "permission denied")
		}
	}
	if len(f.fake.started) != 0 {
		t.Fatalf("denied calls reached the browser: %v", f.fake.started)
	}

	// 老板把权限授给店长角色之后，店长就能用。
	roles := f.ok(t, f.Owner, "list_roles", map[string]any{})
	var role map[string]any
	for _, r := range roles["roles"].([]any) {
		if r.(map[string]any)["name"] == "店长" {
			role = r.(map[string]any)
		}
	}
	if role == nil {
		t.Fatalf("no 店长 role in %v", roles)
	}
	granted := role["permissions"].([]any)
	granted = append(granted, map[string]any{"permission": string(perm.PlatformBrowse)})
	f.ok(t, f.Owner, "update_role", map[string]any{"role_id": role["id"], "name": "店长", "permissions": granted})
	if got := f.status(t, manager, "meituan")["status"]; got != "not_connected" {
		t.Fatalf("status = %v", got)
	}
}

func TestConnectFlowStoresCiphertext(t *testing.T) {
	f := newFixture(t)
	if got := f.status(t, f.Owner, "meituan"); got["status"] != "not_connected" || got["connected_at"] != nil {
		t.Fatalf("before connect: %v", got)
	}
	list := f.ok(t, f.Owner, "list_platform_connections", map[string]any{})
	if list["enabled"] != true || len(list["platforms"].([]any)) != 2 {
		t.Fatalf("list = %v", list)
	}

	f.SetNow(time.Date(2027, 3, 1, 10, 0, 0, 0, time.UTC))
	start := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})
	sid := start["session_id"].(string)
	if start["url"] != loginURL || start["platform"] != "meituan" {
		t.Fatalf("start = %v", start)
	}
	shot := f.ok(t, f.Owner, "screenshot_platform_login", map[string]any{"session_id": sid})
	png, err := base64.StdEncoding.DecodeString(shot["png"].(string))
	if err != nil || !strings.HasPrefix(string(png), "\x89PNG") {
		t.Fatalf("png = %q, %v", png, err)
	}
	f.ok(t, f.Owner, "click_platform_login", map[string]any{"session_id": sid, "x": 250, "y": 170})
	f.ok(t, f.Owner, "type_platform_login", map[string]any{"session_id": sid, "text": "123456"})
	f.ok(t, f.Owner, "press_platform_login", map[string]any{"session_id": sid, "key": "Enter"})
	if got := f.status(t, f.Owner, "meituan")["status"]; got != "not_connected" {
		t.Fatalf("before finish: %v", got)
	}

	done := f.ok(t, f.Owner, "finish_platform_login", map[string]any{"session_id": sid})
	if done["status"] != "connected" || done["connected_at"] == nil {
		t.Fatalf("finish = %v", done)
	}
	if got := f.status(t, f.Owner, "dianping")["status"]; got != "not_connected" {
		t.Fatalf("other platform = %v", got)
	}
	if n := f.sessionRows(t); n != 0 {
		t.Fatalf("login session rows left: %d", n)
	}
	if len(f.fake.open()) != 0 {
		t.Fatalf("browser sessions left open: %v", f.fake.open())
	}

	state, status, found := f.stored(t, f.Res.StoreID, "meituan")
	if !found || status != "connected" || state == nil {
		t.Fatalf("stored: %v %v %v", state, status, found)
	}
	if !strings.HasPrefix(*state, "v1:") || strings.Contains(*state, "ok-123456") || strings.Contains(*state, "cookies") {
		t.Fatalf("stored state is not ciphertext: %q", *state)
	}
	// 密文解开就是浏览器导出的登录态。
	plain, err := cipher(t).Open(*state, f.Res.StoreID.String()+"/meituan")
	if err != nil || !strings.Contains(string(plain), "ok-123456") {
		t.Fatalf("open: %q %v", plain, err)
	}
	// 密文搬到别的平台、别的门店都解不开。
	if _, err := cipher(t).Open(*state, f.Res.StoreID.String()+"/dianping"); err == nil {
		t.Fatal("ciphertext opened under another platform")
	}
	if _, err := cipher(t).Open(*state, uuid.NewString()+"/meituan"); err == nil {
		t.Fatal("ciphertext opened under another store")
	}
	// 接口不返回密文。
	if raw := f.ok(t, f.Owner, "list_platform_connections", map[string]any{}); strings.Contains(strings.ToLower(toJSON(raw)), "v1:") {
		t.Fatalf("list leaks state: %v", raw)
	}
}

func TestDisconnectClearsState(t *testing.T) {
	f := newFixture(t)
	f.connect(t, "meituan", "111111")
	f.connect(t, "dianping", "222222")
	out := f.ok(t, f.Owner, "disconnect_platform", map[string]any{"platform": "meituan"})
	if out["status"] != "not_connected" {
		t.Fatalf("disconnect = %v", out)
	}
	if _, _, found := f.stored(t, f.Res.StoreID, "meituan"); found {
		t.Fatal("meituan row still stored")
	}
	if _, _, found := f.stored(t, f.Res.StoreID, "dianping"); !found {
		t.Fatal("dianping was cleared by disconnecting meituan")
	}
	if got := f.status(t, f.Owner, "meituan")["status"]; got != "not_connected" {
		t.Fatalf("status = %v", got)
	}
	if _, err := f.svc.OpenReadOnly(context.Background(), f.Res.TenantID, f.Res.StoreID, platformconn.Meituan); !errors.Is(err, platformconn.ErrNotConnected) {
		t.Fatalf("OpenReadOnly after disconnect: %v", err)
	}
	// 断开时还在进行的登录会话一并关掉。
	sid := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "dianping"})["session_id"].(string)
	f.ok(t, f.Owner, "disconnect_platform", map[string]any{"platform": "dianping"})
	if _, _, found := f.stored(t, f.Res.StoreID, "dianping"); found {
		t.Fatal("dianping row still stored")
	}
	reject(t, f.call(t, f.Owner, "screenshot_platform_login", map[string]any{"session_id": sid}), http.StatusNotFound, "not found")
	if len(f.fake.open()) != 0 {
		t.Fatalf("browser sessions left open: %v", f.fake.open())
	}
}

func TestSessionBelongsToStoreAndStaff(t *testing.T) {
	f := newFixture(t)
	sid := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})["session_id"].(string)
	args := map[string]any{"session_id": sid}

	// 同一门店的另一名有权限的员工。
	role := f.ok(t, f.Owner, "create_role", map[string]any{"name": "连接员", "permissions": []any{map[string]any{"permission": "platform.browse"}}})["id"].(string)
	_, other := f.Hire("员工乙", "103", "staff-b", uuid.MustParse(role))
	for _, op := range []string{"screenshot_platform_login", "finish_platform_login"} {
		reject(t, f.call(t, other, op, args), http.StatusNotFound, "not found")
	}
	reject(t, f.call(t, other, "click_platform_login", map[string]any{"session_id": sid, "x": 1, "y": 1}), http.StatusNotFound, "not found")
	reject(t, f.call(t, other, "type_platform_login", map[string]any{"session_id": sid, "text": "1"}), http.StatusNotFound, "not found")
	reject(t, f.call(t, other, "press_platform_login", map[string]any{"session_id": sid, "key": "Enter"}), http.StatusNotFound, "not found")

	// 同一租户的另一家门店：老板本人也不行。
	otherStore := uuid.New()
	if _, err := f.Pool.Exec(context.Background(), "INSERT INTO stores (id,tenant_id,name) VALUES ($1,$2,'另一门店')", otherStore, f.Res.TenantID); err != nil {
		t.Fatal(err)
	}
	owner := f.MustCaller(f.Owner)
	owner.StoreID = otherStore
	for _, op := range []string{"screenshot_platform_login", "finish_platform_login"} {
		reject(t, f.HTTP(t, &owner, op, args), http.StatusNotFound, "not found")
	}
	if got := f.HTTP(t, &owner, "list_platform_connections", map[string]any{}); got.Status != 200 {
		t.Fatalf("list in other store: %d", got.Status)
	}

	// 另一个租户。
	res, err := staff.Bootstrap(context.Background(), f.Pool, staff.BootstrapInput{TenantName: "别家", StoreName: "别家", OwnerName: "别家老板", OwnerNumber: "001", OwnerAccount: "boss2", OwnerPassword: "owner-password-2"})
	if err != nil {
		t.Fatal(err)
	}
	_, token2 := f.Login(t, "boss2", "owner-password-2")
	reject(t, f.call(t, token2, "screenshot_platform_login", args), http.StatusNotFound, "not found")
	reject(t, f.call(t, token2, "finish_platform_login", args), http.StatusNotFound, "not found")

	// 发起人自己还能用。
	f.ok(t, f.Owner, "screenshot_platform_login", args)
	f.ok(t, f.Owner, "finish_platform_login", args)

	// 别的门店、别的租户读不到登录态：操作看不到，行级安全也看不到。
	if got := f.HTTP(t, &owner, "list_platform_connections", map[string]any{}).Body["platforms"].([]any)[0].(map[string]any)["status"]; got != "not_connected" {
		t.Fatalf("other store sees %v", got)
	}
	if got := f.status(t, token2, "meituan")["status"]; got != "not_connected" {
		t.Fatalf("other tenant sees %v", got)
	}
	tx := dbtest.AppTx(t, f.Pool, res.TenantID)
	var n int
	if err := tx.QueryRow(context.Background(), "SELECT count(*) FROM platform_connections").Scan(&n); err != nil || n != 0 {
		t.Fatalf("other tenant rows = %d, %v", n, err)
	}
	dbtest.Rollback(t, tx)
	if _, err := f.svc.OpenReadOnly(context.Background(), f.Res.TenantID, otherStore, platformconn.Meituan); !errors.Is(err, platformconn.ErrNotConnected) {
		t.Fatalf("OpenReadOnly in other store: %v", err)
	}
	if _, err := f.svc.OpenReadOnly(context.Background(), res.TenantID, f.Res.StoreID, platformconn.Meituan); !errors.Is(err, platformconn.ErrNotConnected) {
		t.Fatalf("OpenReadOnly in other tenant: %v", err)
	}
}

func TestMissingKeyDisablesFeature(t *testing.T) {
	f := newFixture(t)
	f.connect(t, "meituan", "123456")
	sid := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "dianping"})["session_id"].(string)

	noKey := platformconn.New(f.Pool, platformconn.Config{Browser: f.fake, LoginURLs: map[platformconn.Platform]string{platformconn.Meituan: loginURL}})
	f.SetPlatformConn(noKey)
	list := f.ok(t, f.Owner, "list_platform_connections", map[string]any{})
	if list["enabled"] != false || list["disabled_reason"] != "未配置商家后台连接密钥" {
		t.Fatalf("list = %v", list)
	}
	for op, a := range map[string]map[string]any{
		"start_platform_login":      {"platform": "meituan"},
		"screenshot_platform_login": {"session_id": sid},
		"click_platform_login":      {"session_id": sid, "x": 1, "y": 1},
		"type_platform_login":       {"session_id": sid, "text": "1"},
		"press_platform_login":      {"session_id": sid, "key": "Enter"},
		"finish_platform_login":     {"session_id": sid},
	} {
		reject(t, f.call(t, f.Owner, op, a), http.StatusConflict, "未配置商家后台连接密钥")
	}
	if _, err := noKey.OpenReadOnly(context.Background(), f.Res.TenantID, f.Res.StoreID, platformconn.Meituan); !errors.Is(err, platformconn.ErrNoKey) {
		t.Fatal("service built without key opened a read-only session")
	}
	// 没有 Service 时（nil）同样关闭。
	f.SetPlatformConn(nil)
	reject(t, f.call(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"}), http.StatusConflict, "未配置商家后台连接密钥")
	// 断开不需要密钥，也不需要浏览器。
	f.ok(t, f.Owner, "disconnect_platform", map[string]any{"platform": "meituan"})
	if _, _, found := f.stored(t, f.Res.StoreID, "meituan"); found {
		t.Fatal("disconnect without key left the row")
	}
}

func TestBrowserAndConfigProblems(t *testing.T) {
	f := newFixture(t)
	start := map[string]any{"platform": "meituan"}

	f.fake.down = true
	reject(t, f.call(t, f.Owner, "start_platform_login", start), http.StatusConflict, "浏览器服务未启动")
	f.fake.down = false

	f.fake.startErr = &browser.Error{Status: http.StatusTooManyRequests, Message: "busy"}
	reject(t, f.call(t, f.Owner, "start_platform_login", start), http.StatusConflict, "浏览器服务同时打开的会话太多，请稍后再试")
	f.fake.startErr = nil

	f.fake.openErr = &browser.Error{Status: http.StatusBadGateway, Message: "blocked"}
	reject(t, f.call(t, f.Owner, "start_platform_login", start), http.StatusConflict, "打不开商家后台登录页，请检查登录页网址和出站白名单")
	f.fake.openErr = nil
	if len(f.fake.open()) != 0 || f.sessionRows(t) != 0 {
		t.Fatalf("failed start left sessions: %v, %d rows", f.fake.open(), f.sessionRows(t))
	}

	// 没有浏览器服务。
	f.SetPlatformConn(platformconn.New(f.Pool, platformconn.Config{Cipher: cipher(t), LoginURLs: map[platformconn.Platform]string{platformconn.Meituan: loginURL}}))
	reject(t, f.call(t, f.Owner, "start_platform_login", start), http.StatusConflict, "浏览器服务未启动")
	if got := f.ok(t, f.Owner, "list_platform_connections", map[string]any{})["disabled_reason"]; got != "浏览器服务未启动" {
		t.Fatalf("disabled_reason = %v", got)
	}

	// 没配登录页网址。
	f.SetPlatformConn(platformconn.New(f.Pool, platformconn.Config{Browser: f.fake, Cipher: cipher(t), LoginURLs: map[platformconn.Platform]string{platformconn.Meituan: loginURL}}))
	reject(t, f.call(t, f.Owner, "start_platform_login", map[string]any{"platform": "dianping"}), http.StatusConflict, "未配置该平台的登录页网址")
	f.ok(t, f.Owner, "start_platform_login", start)
}

func TestLoginSessionIdleExpiry(t *testing.T) {
	f := newFixture(t)
	f.SetNow(time.Date(2027, 3, 1, 10, 0, 0, 0, time.UTC))
	sid := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})["session_id"].(string)

	// 每次操作都顺延十分钟。
	f.Advance(9 * time.Minute)
	f.ok(t, f.Owner, "screenshot_platform_login", map[string]any{"session_id": sid})
	f.Advance(9 * time.Minute)
	f.ok(t, f.Owner, "type_platform_login", map[string]any{"session_id": sid, "text": "1"})

	f.Advance(10 * time.Minute)
	reject(t, f.call(t, f.Owner, "screenshot_platform_login", map[string]any{"session_id": sid}), http.StatusConflict, "登录会话已过期，请重新开始连接")
	if f.sessionRows(t) != 0 || len(f.fake.open()) != 0 {
		t.Fatalf("expired session left behind: %d rows, %v", f.sessionRows(t), f.fake.open())
	}
	reject(t, f.call(t, f.Owner, "finish_platform_login", map[string]any{"session_id": sid}), http.StatusNotFound, "not found")

	// 开始新连接时顺手清掉别的闲置会话。
	old := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})["session_id"].(string)
	f.Advance(11 * time.Minute)
	f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "dianping"})
	if f.sessionRows(t) != 1 || len(f.fake.open()) != 1 {
		t.Fatalf("idle session not swept: %d rows, %v", f.sessionRows(t), f.fake.open())
	}
	reject(t, f.call(t, f.Owner, "screenshot_platform_login", map[string]any{"session_id": old}), http.StatusNotFound, "not found")
}

func TestStartReplacesOldSessionOfSamePlatform(t *testing.T) {
	f := newFixture(t)
	first := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})["session_id"].(string)
	second := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})["session_id"].(string)
	if first == second || f.sessionRows(t) != 1 || len(f.fake.open()) != 1 {
		t.Fatalf("old session kept: %d rows, %v", f.sessionRows(t), f.fake.open())
	}
	reject(t, f.call(t, f.Owner, "screenshot_platform_login", map[string]any{"session_id": first}), http.StatusNotFound, "not found")
	f.ok(t, f.Owner, "screenshot_platform_login", map[string]any{"session_id": second})
}

func TestBrowserSessionGone(t *testing.T) {
	f := newFixture(t)
	sid := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})["session_id"].(string)
	for _, name := range f.fake.open() {
		_ = f.fake.Close(context.Background(), name) // 浏览器服务重启了
	}
	reject(t, f.call(t, f.Owner, "screenshot_platform_login", map[string]any{"session_id": sid}), http.StatusConflict, "登录会话已过期，请重新开始连接")
	if f.sessionRows(t) != 0 {
		t.Fatal("local session row kept")
	}
}

func TestRuntimeStoresBackAndMarksNeedsReconnect(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.SetNow(time.Date(2027, 3, 1, 10, 0, 0, 0, time.UTC))
	if _, err := f.svc.OpenReadOnly(ctx, f.Res.TenantID, f.Res.StoreID, platformconn.Meituan); !errors.Is(err, platformconn.ErrNotConnected) {
		t.Fatalf("before connect: %v", err)
	}
	f.connect(t, "meituan", "123456")
	before, _, _ := f.stored(t, f.Res.StoreID, "meituan")

	// 只读会话装着登录态，页面刷新了 cookie，结束时存回。
	rs, err := f.svc.OpenReadOnly(ctx, f.Res.TenantID, f.Res.StoreID, platformconn.Meituan)
	if err != nil {
		t.Fatal(err)
	}
	if f.fake.session(rs.ID).mode != browser.ModeReadOnly {
		t.Fatal("runtime session is not read-only")
	}
	if got, _ := rs.Browser.Read(ctx, rs.ID); !strings.Contains(got.Text, "已登录：ok-123456") {
		t.Fatalf("page = %q", got.Text)
	}
	f.fake.setCookie(rs.ID, "ok-refreshed")
	later := f.Now().Add(3 * time.Hour)
	if err := rs.End(ctx, later, false); err != nil {
		t.Fatal(err)
	}
	if len(f.fake.open()) != 0 {
		t.Fatalf("runtime session left open: %v", f.fake.open())
	}
	after, status, _ := f.stored(t, f.Res.StoreID, "meituan")
	if status != "connected" || *after == *before || strings.Contains(*after, "ok-refreshed") {
		t.Fatalf("not stored back as ciphertext: %q", *after)
	}
	lastOK, err := time.Parse(time.RFC3339, f.status(t, f.Owner, "meituan")["last_ok_at"].(string))
	if err != nil || !lastOK.Equal(later) {
		t.Fatalf("last_ok_at = %v (%v), want %v", lastOK, err, later)
	}
	rs, err = f.svc.OpenReadOnly(ctx, f.Res.TenantID, f.Res.StoreID, platformconn.Meituan)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := rs.Browser.Read(ctx, rs.ID); !strings.Contains(got.Text, "已登录：ok-refreshed") {
		t.Fatalf("refreshed state not used: %q", got.Text)
	}

	// 跳回登录页：标成要重新连接，清掉登录态。
	if err := rs.End(ctx, later, true); err != nil {
		t.Fatal(err)
	}
	state, status, found := f.stored(t, f.Res.StoreID, "meituan")
	if !found || status != "needs_reconnect" || state != nil {
		t.Fatalf("after expiry: %v %v %v", state, status, found)
	}
	if got := f.status(t, f.Owner, "meituan")["status"]; got != "needs_reconnect" {
		t.Fatalf("status = %v", got)
	}
	if _, err := f.svc.OpenReadOnly(ctx, f.Res.TenantID, f.Res.StoreID, platformconn.Meituan); !errors.Is(err, platformconn.ErrNeedsReconnect) {
		t.Fatalf("OpenReadOnly after expiry: %v", err)
	}

	// 重新连接后恢复。
	f.connect(t, "meituan", "654321")
	if got := f.status(t, f.Owner, "meituan")["status"]; got != "connected" {
		t.Fatalf("status after reconnect = %v", got)
	}
	if rs, err = f.svc.OpenReadOnly(ctx, f.Res.TenantID, f.Res.StoreID, platformconn.Meituan); err != nil {
		t.Fatal(err)
	}
	if err := rs.End(ctx, later, false); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeEndDoesNotOverrideNewerConnection(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.connect(t, "meituan", "111111")

	// 会话开着时店主断开：结束时不能把登录态写回去。
	rs, err := f.svc.OpenReadOnly(ctx, f.Res.TenantID, f.Res.StoreID, platformconn.Meituan)
	if err != nil {
		t.Fatal(err)
	}
	f.ok(t, f.Owner, "disconnect_platform", map[string]any{"platform": "meituan"})
	if err := rs.End(ctx, f.Now(), false); err != nil {
		t.Fatal(err)
	}
	if _, _, found := f.stored(t, f.Res.StoreID, "meituan"); found {
		t.Fatal("End resurrected a disconnected platform")
	}

	// 会话开着时店主重新连接：旧会话报告登录失效，不能把新连接标成要重新连接。
	f.connect(t, "meituan", "222222")
	rs, err = f.svc.OpenReadOnly(ctx, f.Res.TenantID, f.Res.StoreID, platformconn.Meituan)
	if err != nil {
		t.Fatal(err)
	}
	f.Advance(time.Minute)
	f.connect(t, "meituan", "333333")
	if err := rs.End(ctx, f.Now(), true); err != nil {
		t.Fatal(err)
	}
	if got := f.status(t, f.Owner, "meituan")["status"]; got != "connected" {
		t.Fatalf("stale session marked the new connection: %v", got)
	}

	// 会话开着时店主重新连接：旧会话结束时存回的登录态不能盖掉新连接的。
	rs, err = f.svc.OpenReadOnly(ctx, f.Res.TenantID, f.Res.StoreID, platformconn.Meituan)
	if err != nil {
		t.Fatal(err)
	}
	f.Advance(time.Minute)
	f.connect(t, "meituan", "444444")
	f.fake.setCookie(rs.ID, "ok-stale")
	if err := rs.End(ctx, f.Now(), false); err != nil {
		t.Fatal(err)
	}
	fresh, err := f.svc.OpenReadOnly(ctx, f.Res.TenantID, f.Res.StoreID, platformconn.Meituan)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := fresh.Browser.Read(ctx, fresh.ID); !strings.Contains(got.Text, "ok-444444") {
		t.Fatalf("stale session overwrote the new connection: %q", got.Text)
	}
	if err := fresh.End(ctx, f.Now(), false); err != nil {
		t.Fatal(err)
	}
}

// 坐标和键名在后端先拦住：越界、非法键名是 4xx，不是 500；边界上的值放行。
func TestClickAndPressInputLimits(t *testing.T) {
	f := newFixture(t)
	sid := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})["session_id"].(string)
	clientError := func(r optest.Result) {
		t.Helper()
		if r.Status < 400 || r.Status >= 500 {
			t.Fatalf("got %d %q, want 4xx", r.Status, r.Detail())
		}
	}
	clientError(f.call(t, f.Owner, "click_platform_login", map[string]any{"session_id": sid, "x": browser.ViewportWidth, "y": 10}))
	clientError(f.call(t, f.Owner, "click_platform_login", map[string]any{"session_id": sid, "x": 10, "y": browser.ViewportHeight}))
	clientError(f.call(t, f.Owner, "click_platform_login", map[string]any{"session_id": sid, "x": -1, "y": 10}))
	f.ok(t, f.Owner, "click_platform_login", map[string]any{"session_id": sid, "x": browser.ViewportWidth - 1, "y": browser.ViewportHeight - 1})
	for _, key := range []string{"Ctrl-A", "Enter now", "", strings.Repeat("a", 31)} {
		clientError(f.call(t, f.Owner, "press_platform_login", map[string]any{"session_id": sid, "key": key}))
	}
	f.ok(t, f.Owner, "press_platform_login", map[string]any{"session_id": sid, "key": "Control+A"})
}

// 浏览器服务的 400/409 是规则错误，不是 500；打开登录页那一步之外的 409 也不说成「打不开登录页」。
func TestBrowserRefusalIsRuleError(t *testing.T) {
	f := newFixture(t)
	sid := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})["session_id"].(string)
	for _, status := range []int{http.StatusBadRequest, http.StatusConflict} {
		f.fake.actionErr = &browser.Error{Status: status, Message: "whatever the browser said"}
		reject(t, f.call(t, f.Owner, "click_platform_login", map[string]any{"session_id": sid, "x": 1, "y": 1}), http.StatusConflict, "浏览器拒绝了这个操作")
		reject(t, f.call(t, f.Owner, "press_platform_login", map[string]any{"session_id": sid, "key": "Enter"}), http.StatusConflict, "浏览器拒绝了这个操作")
	}
	f.fake.actionErr = nil

	f.fake.openErr = &browser.Error{Status: http.StatusConflict, Message: "wrong mode"}
	reject(t, f.call(t, f.Owner, "start_platform_login", map[string]any{"platform": "dianping"}), http.StatusConflict, "浏览器拒绝了这个操作")
}

// 并发开始连接同一平台：最后只剩一行会话、浏览器里只开着它对应的那一份。
func TestConcurrentStartLeavesOneSession(t *testing.T) {
	f := newFixture(t)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.call(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})
		}()
	}
	wg.Wait()
	var id string
	if err := f.Pool.QueryRow(context.Background(), "SELECT id::text FROM platform_login_sessions WHERE store_id=$1", f.Res.StoreID).Scan(&id); err != nil {
		t.Fatalf("want exactly one session row: %v", err)
	}
	if f.sessionRows(t) != 1 || len(f.fake.open()) != 1 || f.fake.open()[0] != "login-"+id {
		t.Fatalf("%d rows, browser sessions %v, row %s", f.sessionRows(t), f.fake.open(), id)
	}
}

// 登录会话有绝对上限：一直有动静（截图轮询）也到点失效；列表页顺手清掉过期的。
func TestLoginSessionAbsoluteLimit(t *testing.T) {
	keepAlive := func(f *fixture, sid string, total time.Duration) {
		for elapsed := time.Duration(0); elapsed+9*time.Minute < total; elapsed += 9 * time.Minute {
			f.Advance(9 * time.Minute)
			f.ok(t, f.Owner, "screenshot_platform_login", map[string]any{"session_id": sid})
		}
	}
	f := newFixture(t)
	f.SetNow(time.Date(2027, 3, 1, 10, 0, 0, 0, time.UTC))
	sid := f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})["session_id"].(string)
	keepAlive(f, sid, platformconn.LoginMaxAge)
	f.Advance(9 * time.Minute)
	reject(t, f.call(t, f.Owner, "screenshot_platform_login", map[string]any{"session_id": sid}), http.StatusConflict, "登录会话已过期，请重新开始连接")
	if f.sessionRows(t) != 0 || len(f.fake.open()) != 0 {
		t.Fatalf("over-age session left behind: %d rows, %v", f.sessionRows(t), f.fake.open())
	}

	sid = f.ok(t, f.Owner, "start_platform_login", map[string]any{"platform": "meituan"})["session_id"].(string)
	keepAlive(f, sid, platformconn.LoginMaxAge)
	f.Advance(9 * time.Minute)
	f.ok(t, f.Owner, "list_platform_connections", map[string]any{})
	if f.sessionRows(t) != 0 || len(f.fake.open()) != 0 {
		t.Fatalf("list did not sweep: %d rows, %v", f.sessionRows(t), f.fake.open())
	}
}

// 密钥换了解不开：标成要重新连接，不是内部错误。
func TestOpenReadOnlyWithChangedKey(t *testing.T) {
	f := newFixture(t)
	f.connect(t, "meituan", "123456")
	other, err := platformconn.CipherFromEnv(func(string) string {
		return base64.StdEncoding.EncodeToString([]byte("fedcba9876543210fedcba9876543210"))
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := platformconn.New(f.Pool, platformconn.Config{Browser: f.fake, Cipher: other})
	if _, err := svc.OpenReadOnly(context.Background(), f.Res.TenantID, f.Res.StoreID, platformconn.Meituan); !errors.Is(err, platformconn.ErrNeedsReconnect) {
		t.Fatalf("OpenReadOnly with another key: %v", err)
	}
	if state, status, found := f.stored(t, f.Res.StoreID, "meituan"); !found || status != "needs_reconnect" || state != nil {
		t.Fatalf("stored = %v %v %v", state, status, found)
	}
	if len(f.fake.open()) != 0 {
		t.Fatalf("browser session opened: %v", f.fake.open())
	}
}

// 调用者的 ctx 已取消（比如 AI 回合被中止）：登录态照样存回。
func TestRuntimeEndSurvivesCancelledContext(t *testing.T) {
	f := newFixture(t)
	f.connect(t, "meituan", "123456")
	before, _, _ := f.stored(t, f.Res.StoreID, "meituan")
	rs, err := f.svc.OpenReadOnly(context.Background(), f.Res.TenantID, f.Res.StoreID, platformconn.Meituan)
	if err != nil {
		t.Fatal(err)
	}
	f.fake.setCookie(rs.ID, "ok-refreshed")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rs.End(ctx, f.Now(), false); err != nil {
		t.Fatal(err)
	}
	if after, _, _ := f.stored(t, f.Res.StoreID, "meituan"); *after == *before {
		t.Fatal("refreshed state was not stored back")
	}

	rs, err = f.svc.OpenReadOnly(context.Background(), f.Res.TenantID, f.Res.StoreID, platformconn.Meituan)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.End(ctx, f.Now(), true); err != nil {
		t.Fatal(err)
	}
	if _, status, _ := f.stored(t, f.Res.StoreID, "meituan"); status != "needs_reconnect" {
		t.Fatalf("status = %s", status)
	}
}

// 完成连接导出登录态期间，会话被断开（或被新的开始连接替换）：这次保存作废，不写登录态。
func TestFinishAfterSessionRemovedWritesNothing(t *testing.T) {
	f := newFixture(t)
	sid := f.login(t, f.Owner, "meituan", "123456")
	f.fake.onExport = func() {
		f.fake.onExport = nil
		// 会话行被别的请求删掉（浏览器里的会话还在，所以导出照常成功）。
		if _, err := f.Pool.Exec(context.Background(), "DELETE FROM platform_login_sessions WHERE store_id=$1", f.Res.StoreID); err != nil {
			t.Error(err)
		}
	}
	reject(t, f.call(t, f.Owner, "finish_platform_login", map[string]any{"session_id": sid}), http.StatusConflict, "登录会话已过期，请重新开始连接")
	if _, _, found := f.stored(t, f.Res.StoreID, "meituan"); found {
		t.Fatal("finish wrote the login state after the session was removed")
	}
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
