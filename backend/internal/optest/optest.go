// Package optest 让测试通过 HTTP 和 AI 两条路径调用同一个业务操作。
package optest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/auth"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy"
	"github.com/wzhlinhai/salon/backend/internal/httpapi"
	"github.com/wzhlinhai/salon/backend/internal/miniprogram"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
	"github.com/wzhlinhai/salon/backend/internal/trends"
	"github.com/wzhlinhai/salon/backend/internal/wechat"
	"github.com/wzhlinhai/salon/backend/internal/wechat/fakewechat"
)

// App 是一个完整的后端实例。调用者可以用真实的账号密码登录，也可以由测试直接指定。
type App struct {
	// Groupbuy 是测试可替换的平台注册表。
	Groupbuy *groupbuy.Providers
	Handler  http.Handler
	Registry *ops.Registry
	Auth     *auth.Service

	mu           sync.Mutex
	callers      map[string]ops.Caller
	instant      *time.Time
	aiModel      ai.Model
	prices       aiusage.Prices
	platformConn *platformconn.Service
	trends       *trends.Service
	build        func(aiAgent bool)
}

// New 用 pool 组装后端。
func New(t testing.TB, pool *pgxpool.Pool) *App {
	return newApp(t, pool, fakewechat.New())
}

// NewWithoutWechat 组装后端但不配置微信登录，用于验证 503。
func NewWithoutWechat(t testing.TB, pool *pgxpool.Pool) *App {
	return newApp(t, pool, nil)
}

func newApp(t testing.TB, pool *pgxpool.Pool, provider wechat.Provider) *App {
	t.Helper()
	svc, err := auth.NewService(pool, []byte("test secret that is at least 32 bytes long"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{Groupbuy: &groupbuy.Providers{}, Auth: svc, callers: map[string]ops.Caller{}}
	customerLogin := miniprogram.NewLoginService(pool, svc, provider)
	a.build = func(aiAgent bool) {
		a.Handler, a.Registry = httpapi.New(pool, httpapi.Config{
			Groupbuy: a.Groupbuy, Authenticate: a.authenticate, AuthenticateCustomer: svc.AuthenticateCustomer,
			Login: svc.Login, CustomerLogin: customerLogin.Login, Now: a.Now, AIModel: a.currentAIModel,
			AIAgent: aiAgent, AIPrices: a.currentAIPrices(), PlatformConn: a.currentPlatformConn(), Trends: a.currentTrends(),
		})
	}
	a.build(true)
	return a
}

// DisableAIAgent 按「门店 AI 循环没开」重建后端（默认是开的），用来验证员工发话被拒绝。
func (a *App) DisableAIAgent() { a.build(false) }

// SetAIModel 替换 AI 对话（send_ai_message 的员工收件箱运行）使用的模型；测试用脚本化假模型，不访问网络。
func (a *App) SetAIModel(model ai.Model) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.aiModel = model
}

// SetAIPrices 按给定单价重建后端，用来验证运行记录和用量汇总里的花费估算。
func (a *App) SetAIPrices(prices aiusage.Prices) {
	a.mu.Lock()
	a.prices = prices
	a.mu.Unlock()
	a.build(true)
}

// SetPlatformConn 换上商家后台连接服务（默认没配置：相关操作都返回「未配置」）并重建后端；测试用假浏览器和固定的测试密钥。
func (a *App) SetPlatformConn(s *platformconn.Service) {
	a.mu.Lock()
	a.platformConn = s
	a.mu.Unlock()
	a.build(true)
}

// SetTrends 换上行业趋势的来源配置（默认没配置：功能「没开」）并重建后端；测试用假来源。
func (a *App) SetTrends(s *trends.Service) {
	a.mu.Lock()
	a.trends = s
	a.mu.Unlock()
	a.build(true)
}

func (a *App) currentTrends() *trends.Service {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.trends
}

func (a *App) currentPlatformConn() *platformconn.Service {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.platformConn
}

func (a *App) currentAIPrices() aiusage.Prices {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.prices
}

// AIModel 返回当前 AI 对话使用的模型。
func (a *App) AIModel() ai.Model {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.aiModel
}

func (a *App) currentAIModel() ai.Model { return a.AIModel() }

// authenticate 先认测试直接指定的调用者，再走真实的登录凭证。
func (a *App) authenticate(r *http.Request) (ops.Caller, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ops.Caller{}, false
	}
	a.mu.Lock()
	c, ok := a.callers[token]
	a.mu.Unlock()
	if ok {
		return c, true
	}
	return a.Auth.Authenticate(r)
}

// Login 通过 HTTP 登录，返回状态码和登录凭证。
func (a *App) Login(t testing.TB, account, password string) (int, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"account": account, "password": password})
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.Handler.ServeHTTP(rec, req)
	var out struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Token
}

// CustomerLogin 通过 HTTP 用微信 code 登录顾客小程序，返回状态码和响应体。
func (a *App) CustomerLogin(t testing.TB, storeID uuid.UUID, code, phoneCode string) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"store_id": storeID, "code": code, "phone_code": phoneCode})
	req := httptest.NewRequest(http.MethodPost, "/api/customer/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.Handler.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode customer login response %q: %v", rec.Body.String(), err)
		}
	}
	return rec.Code, out
}

// CustomerCallerFor 用顾客登录凭证识别顾客本人。
func (a *App) CustomerCallerFor(t testing.TB, token string) (ops.Caller, bool) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	return a.Auth.AuthenticateCustomer(req)
}

// HTTPWithToken 用登录凭证通过 HTTP 调用操作。
func (a *App) HTTPWithToken(t testing.TB, token, op string, args any) Result {
	t.Helper()
	return a.do(t, token, op, args)
}

// CallerFor 用登录凭证识别调用者，与 HTTP 请求的识别方式相同。AI 调用用它取得发起人本人的 Caller。
func (a *App) CallerFor(t testing.TB, token string) (ops.Caller, bool) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	return a.Auth.Authenticate(req)
}

func (a *App) token(c ops.Caller) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	tok := uuid.NewString()
	a.callers[tok] = c
	return tok
}

// Result 是一次调用的结果。HTTP 和 AI 两条路径的结果统一成同一种形式，便于比较。
type Result struct {
	// Status：HTTP 调用为响应状态码；AI 调用按错误映射为同义的状态码。
	Status int
	Body   map[string]any
	Err    error
}

// Detail 返回拒绝的提示文字：HTTP 取响应的 detail，AI 取错误文字。
func (r Result) Detail() string {
	if detail, ok := r.Body["detail"].(string); ok {
		return detail
	}
	if r.Err != nil {
		return r.Err.Error()
	}
	return ""
}

// HTTP 以 caller 身份通过 HTTP 调用操作。caller 为 nil 时不带登录信息。
func (a *App) HTTP(t testing.TB, caller *ops.Caller, op string, args any) Result {
	t.Helper()
	token := ""
	if caller != nil {
		token = a.token(*caller)
	}
	return a.do(t, token, op, args)
}

func (a *App) do(t testing.TB, token, op string, args any) Result {
	t.Helper()
	body, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, ops.PathPrefix+op, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	a.Handler.ServeHTTP(rec, req)
	var m map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatalf("decode %s response %q: %v", op, rec.Body.String(), err)
		}
	}
	return Result{Status: rec.Code, Body: m}
}

// AI 以 caller 身份通过 AI 工具调用操作。
func (a *App) AI(t testing.TB, caller ops.Caller, op string, args any) Result {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Registry.CallTool(context.Background(), caller, op, raw)
	if err != nil {
		// AI 通道测试覆盖到草稿管理工具（create_draft/reject_draft/update_draft_params/compose_draft/fill_*）：
		// 通用 CallTool 按可暴露规则拒绝后，按员工对话的显式草稿控制入口再调一次（只开放 AIManageDraft 操作）。
		if errors.Is(err, ops.ErrUnknownOperation) {
			out, err = a.Registry.CallDraftControl(context.Background(), caller, op, raw)
		}
		if err != nil {
			return Result{Status: ops.StatusOf(err), Err: err}
		}
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	return Result{Status: http.StatusOK, Body: m}
}

// Channel 是一条调用路径，供表格测试对两条路径跑同一组用例。
type Channel struct {
	Name string
	Call func(t testing.TB, caller ops.Caller, op string, args any) Result
}

// Channels 返回 HTTP 和 AI 两条调用路径。
func (a *App) Channels() []Channel {
	return []Channel{
		{"http", func(t testing.TB, c ops.Caller, op string, args any) Result { return a.HTTP(t, &c, op, args) }},
		{"ai", a.AI},
	}
}

// SetNow 把业务操作的时刻固定为 t，零值恢复真实时间。
func (a *App) SetNow(t time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if t.IsZero() {
		a.instant = nil
	} else {
		a.instant = &t
	}
}

// Advance 将当前时刻前移 d，未固定时从真实时刻开始并固定。
func (a *App) Advance(d time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	t := a.current().Add(d)
	a.instant = &t
}

// Now 返回业务操作此刻会使用的时刻。
func (a *App) Now() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.current()
}

// current 在持有 mu 时读取时刻。
func (a *App) current() time.Time {
	if a.instant != nil {
		return *a.instant
	}
	return time.Now()
}
