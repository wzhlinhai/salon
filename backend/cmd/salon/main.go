// salon 是后端服务的入口。
//
//	salon serve            启动 HTTP 服务
//	salon migrate up       执行全部未执行的迁移
//	salon migrate down     回滚最近一次迁移
//	salon migrate status   显示当前迁移版本
//	salon openapi          输出 OpenAPI 文档（JSON），供前端生成类型，不需要数据库
//	salon bootstrap -tenant 名称 -store 名称 -owner-name 姓名 -owner-number 编号 -owner-account 账号
//	                       开店：建门店、老板和默认角色。老板密码从 BOOTSTRAP_PASSWORD 读取
//
// 环境变量：DATABASE_URL（必填）；serve 还需要 JWT_SECRET（至少 32 字节），
// 可选 HTTP_ADDR（默认 :8080）、TOKEN_TTL（默认 12h）。
// AI 对话可选 AI_API_KEY（设置后启用）、AI_BASE_URL（默认 https://api.deepseek.com）、
// AI_MODEL（默认 deepseek-flash）、AI_CONTEXT_WINDOW（上下文窗口 token 数，默认 1000000）、AI_EXTRA_HEADERS（每次模型请求附加的 HTTP 头，JSON 对象）、
// AI_MODEL_PRICES（按模型的每百万 token 单价，用于用量汇总的花费估算；格式见 backend/README.md）。
// GROUPBUY_FAKE_PLATFORMS=meituan,douyin 只在开发环境
// 注册内存假团购平台，生产必须不设置。
// 顾客小程序登录用 WECHAT_APPID 和 WECHAT_SECRET 启用微信官方接口；WECHAT_FAKE=1 只在
// 开发环境启用假登录，二者不能同时设置。
// PAYROLL_AUTO_LOCK=off 关闭后台自动锁月循环（开发环境和端到端测试使用）。
// DEV_MODE=1 才允许 DEV_CLOCK_START（RFC3339，含时区）和 DEV_CLOCK_SPEED（默认 1）：业务时钟从 START 起按
// SPEED 倍速走，用于营业日彩排；非开发配置下设置它们会拒绝启动。登录令牌和微信令牌缓存仍用真实时间。
// AI_AGENT=on 且配置了 AI 模型时启动门店 AI 循环；默认关闭。
// AI_CONSTRAINTS_OFF（逗号分隔，如 plan,delegate）关掉员工对话里按模型可关的约束（#577）；未设置全开，名字写错拒绝启动。
// ANALYSIS_SOCKET 是数据分析执行器的 unix socket 路径（ADR-0016）；设置后员工对话才有 analyze_data 工具。
// 连接美团、点评商家后台（#559，ADR-0017）要三样配置，缺哪样对应的操作就返回规则错误、其他功能不受影响：BROWSER_SOCKET（浏览器服务的 unix socket 路径）、
// PLATFORM_CONN_KEY（加密登录态的密钥，32 字节的 base64）、PLATFORM_LOGIN_URL_MEITUAN 和 PLATFORM_LOGIN_URL_DIANPING（各平台商家后台的登录页网址）。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aibrowse"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/analysis"
	"github.com/wzhlinhai/salon/backend/internal/analysisdata"
	"github.com/wzhlinhai/salon/backend/internal/auth"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/devclock"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy/fakeprovider"
	"github.com/wzhlinhai/salon/backend/internal/httpapi"
	"github.com/wzhlinhai/salon/backend/internal/miniprogram"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/payroll"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
	"github.com/wzhlinhai/salon/backend/internal/staff"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
	"github.com/wzhlinhai/salon/backend/internal/trends"
	"github.com/wzhlinhai/salon/backend/internal/wechat"
	"github.com/wzhlinhai/salon/backend/internal/wechat/fakewechat"
)

const usage = "usage: salon serve | salon openapi | salon migrate up|down|status | salon bootstrap -tenant <名称> -store <名称> -owner-name <姓名> -owner-number <编号> -owner-account <账号>"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		slog.Error("salon", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	if args[0] == "openapi" {
		return printOpenAPI()
	}
	pool, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()

	switch {
	case args[0] == "serve":
		// AI 追踪（#619）：配了 OTLP 地址才导出，配置有问题只记警告、不阻止服务启动；进程退出时把没发出去的 span 发完。
		shutdownTrace := aitrace.SetupOrNoop(ctx, os.Getenv)
		defer func() {
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := shutdownTrace(flushCtx); err != nil {
				slog.Warn("salon: flush ai traces", "err", err)
			}
		}()
		return serve(ctx, pool)
	case args[0] == "bootstrap":
		return bootstrap(ctx, pool, args[1:])
	case args[0] == "migrate" && len(args) == 2:
		switch args[1] {
		case "up":
			return db.MigrateUp(ctx, pool)
		case "down":
			return db.MigrateDown(ctx, pool)
		case "status":
			v, err := db.MigrationVersion(ctx, pool)
			if err != nil {
				return err
			}
			fmt.Println("version:", v)
			return nil
		}
	}
	return errors.New(usage)
}

func openDatabase(ctx context.Context) (*pgxpool.Pool, error) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return nil, errors.New("DATABASE_URL is required")
	}
	pool, err := db.NewPool(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect database: %w", err)
	}
	return pool, nil
}

func serve(ctx context.Context, pool *pgxpool.Pool) error {
	ttl := 12 * time.Hour
	if v := os.Getenv("TOKEN_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("TOKEN_TTL: %w", err)
		}
		ttl = d
	}
	authn, err := auth.NewService(pool, []byte(os.Getenv("JWT_SECRET")), ttl)
	if err != nil {
		return err
	}
	addr := os.Getenv("HTTP_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	cfg, err := ai.OpenAIConfigFromEnv()
	if err != nil {
		return err
	}
	var model func() ai.Model
	if cfg.APIKey != "" {
		m := ai.NewOpenAIModel(cfg)
		model = func() ai.Model { return m }
	}
	compaction, err := ai.CompactConfigFromEnv()
	if err != nil {
		return err
	}
	mcp, err := ai.MCPFromEnv()
	if err != nil {
		return err
	}
	prices, err := aiusage.PricesFromEnv()
	if err != nil {
		return err
	}
	wiring, err := newClockWiring(os.Getenv, time.Now)
	if err != nil {
		return err
	}
	now := wiring.Now
	providers, fakes := fakeGroupbuy(os.Getenv("GROUPBUY_FAKE_PLATFORMS"), now())
	if len(fakes) > 0 {
		slog.Warn("dev-only fake groupbuy platforms enabled; never set GROUPBUY_FAKE_PLATFORMS in production", "platforms", fakes)
	}
	wechatProvider, err := wechatLoginProvider()
	if err != nil {
		return err
	}
	customerLogin := miniprogram.NewLoginService(pool, authn, wechatProvider)
	platformConn, err := platformconn.FromEnv(os.Getenv, pool)
	if err != nil {
		return err
	}
	trendSvc, err := trends.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	agentOn := aiAgentEnabled(os.Getenv("AI_AGENT"), model != nil)
	apiConfig := httpapi.Config{
		Authenticate: authn.Authenticate, AuthenticateCustomer: authn.AuthenticateCustomer,
		Login: authn.Login, CustomerLogin: customerLogin.Login, AIModel: model, AIPrices: prices, Groupbuy: providers, AIAgent: agentOn,
		PlatformConn: platformConn, Trends: trendSvc,
	}
	wiring.apply(&apiConfig)
	e, registry := httpapi.New(pool, apiConfig)
	if agentOn {
		if name := ai.ModelName(model()); name != "" {
			if _, priced := prices[name]; !priced {
				slog.Warn("ai daily cost limit: current model has no price in "+aiusage.PricesEnv+", its calls are not counted toward the limit", "model", name)
			}
		}
	}
	// 草稿过期扫描和自动锁月同一个时钟；草稿的结果出口在 httpapi.New 里已接好。
	runner, err := newStoreRunner(os.Getenv, registry, model, compaction, mcp)
	if err != nil {
		return err
	}
	// 员工对话里 AI 只读浏览商家后台（#560）：没连接任何平台、或连接功能没配置时对话里没有浏览工具。
	runner.Browse = aibrowse.FromService(platformConn)
	runner.BrowseGap = aibrowse.NewGap()
	go drafts.RunExpiry(ctx, pool, registry, now, slog.Default())
	startLoops(wiring, os.Getenv("PAYROLL_AUTO_LOCK") != "off", agentOn,
		func(now func() time.Time) { go payroll.RunAutoLock(ctx, pool, now, slog.Default()) },
		func(now func() time.Time) {
			runner.Limit = aiusage.NewLimiter(prices, now)
			go storeai.RunLoop(ctx, pool, now, runner.Run, slog.Default())
		})
	// 行业趋势（#641）：没配来源（trendSvc 为 nil）时不启动；采集在这个后台循环里做，不在任何 AI 运行里。
	storeai.SetTrendsEnabled(trendSvc.Enabled())
	if trendSvc.Enabled() {
		go trends.RunLoop(ctx, trendSvc, pool, now, slog.Default())
	}
	slog.Info("trends collection", "enabled", trendSvc.Enabled())
	slog.Info("store ai agent", "enabled", agentOn)
	sc := echo.StartConfig{Address: addr, HideBanner: true}
	return sc.Start(ctx, e)
}

// clockWiring 是服务里所有业务「现在」的唯一来源：真实时间，或开发时钟。
type clockWiring struct {
	Now func() time.Time
	Dev *devclock.Clock
}

// newStoreRunner 造门店 AI 循环的 Runner：除了花费上限（要等时钟定下来才有）以外的配置都在这里，
// 其中 AI_CONSTRAINTS_OFF 写错名字返回错误，服务启动时就停。
func newStoreRunner(getenv func(string) string, registry *ops.Registry, model func() ai.Model, compaction ai.CompactConfig, mcp *ai.MCP) (*storeai.Runner, error) {
	constraintsOff, err := ai.ConstraintsOffFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	if names := constraintsOff.Names(); len(names) > 0 {
		slog.Info("ai constraints turned off for this model", "constraints", names)
	}
	return &storeai.Runner{Registry: registry, Model: model, Logger: slog.Default(), Compaction: compaction, MCP: mcp, Analysis: analysisExecutor(getenv), ConstraintsOff: constraintsOff}, nil
}

// newClockWiring 按环境变量装配时钟；开发时钟下同时把门店 AI 的租约按倍速放大。
func newClockWiring(getenv func(string) string, real func() time.Time) (clockWiring, error) {
	clock, err := devclock.FromEnv(getenv, real)
	if err != nil {
		return clockWiring{}, err
	}
	if clock == nil {
		return clockWiring{Now: real}, nil
	}
	storeai.ScaleLeaseForClock(clock.Speed())
	slog.Warn("dev-only test clock enabled; never set DEV_MODE or DEV_CLOCK_* in production",
		"start", clock.Start(), "speed", clock.Speed())
	return clockWiring{Now: clock.Now, Dev: clock}, nil
}

// apply 把时钟交给 HTTP 服务配置。
func (w clockWiring) apply(cfg *httpapi.Config) {
	cfg.Now = w.Now
	cfg.DevClock = w.Dev
}

// startLoops 用同一个时钟启动后台循环。
func startLoops(w clockWiring, autoLock, aiAgent bool, runAutoLock, runAILoop func(now func() time.Time)) {
	if autoLock {
		runAutoLock(w.Now)
	}
	if aiAgent {
		runAILoop(w.Now)
	}
}

func aiAgentEnabled(value string, modelConfigured bool) bool {
	return value == "on" && modelConfigured
}

// wechatLoginProvider 按环境变量选择真实或开发假微信登录；二者同时配置时拒绝启动。
func wechatLoginProvider() (wechat.Provider, error) {
	appID, secret := os.Getenv("WECHAT_APPID"), os.Getenv("WECHAT_SECRET")
	real := appID != "" || secret != ""
	fake := os.Getenv("WECHAT_FAKE") == "1"
	if fake && real {
		return nil, errors.New("WECHAT_FAKE and WECHAT_APPID/WECHAT_SECRET cannot both be set")
	}
	if fake {
		slog.Warn("dev-only fake WeChat login enabled; never set WECHAT_FAKE in production")
		return fakewechat.New(), nil
	}
	if real {
		if appID == "" || secret == "" {
			return nil, errors.New("WECHAT_APPID and WECHAT_SECRET must both be set")
		}
		return wechat.NewClient(wechat.Config{AppID: appID, Secret: secret, Now: time.Now})
	}
	return nil, nil
}

// fakeGroupbuy 按逗号分隔的平台名注册内存假适配器；空值不注册任何平台。
func fakeGroupbuy(value string, now time.Time) (*groupbuy.Providers, []string) {
	providers := &groupbuy.Providers{}
	seen := map[string]bool{}
	platforms := []string{}
	for _, raw := range strings.Split(value, ",") {
		platform := strings.TrimSpace(raw)
		if platform == "" || seen[platform] {
			continue
		}
		seen[platform] = true
		platforms = append(platforms, platform)
	}
	for _, platform := range platforms {
		providers.Register(platform, fakeprovider.New(platform, now))
	}
	return providers, platforms
}

func bootstrap(ctx context.Context, pool *pgxpool.Pool, args []string) error {
	fs := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	var in staff.BootstrapInput
	fs.StringVar(&in.TenantName, "tenant", "", "租户名称")
	fs.StringVar(&in.StoreName, "store", "", "门店名称")
	fs.StringVar(&in.OwnerName, "owner-name", "", "老板姓名")
	fs.StringVar(&in.OwnerNumber, "owner-number", "", "老板的员工编号")
	fs.StringVar(&in.OwnerAccount, "owner-account", "", "老板的登录账号")
	if err := fs.Parse(args); err != nil {
		return err
	}
	in.OwnerPassword = os.Getenv("BOOTSTRAP_PASSWORD")
	if in.TenantName == "" || in.StoreName == "" || in.OwnerName == "" || in.OwnerNumber == "" || in.OwnerAccount == "" {
		return errors.New(usage)
	}
	if len(in.OwnerPassword) < 8 {
		return errors.New("BOOTSTRAP_PASSWORD must be at least 8 characters")
	}
	res, err := staff.Bootstrap(ctx, pool, in)
	if err != nil {
		return err
	}
	fmt.Printf("tenant: %s\nstore: %s\nowner: %s\n", res.TenantID, res.StoreID, res.OwnerID)
	return nil
}

func printOpenAPI() error {
	e, _ := httpapi.New(nil, httpapi.Config{
		Authenticate: func(*http.Request) (ops.Caller, bool) { return ops.Caller{}, false },
		Login:        func(context.Context, string, string) (string, error) { return "", errors.New("unavailable") },
	})
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if rec.Code != http.StatusOK {
		return fmt.Errorf("openapi: status %d", rec.Code)
	}
	_, err := os.Stdout.Write(rec.Body.Bytes())
	return err
}

// analysisSocketEnv 是数据分析执行器的 unix socket 路径（#556，ADR-0016）；没设置就没有 analyze_data 工具。
const analysisSocketEnv = "ANALYSIS_SOCKET"

// analysisExecutor 按环境变量返回数据分析执行器客户端；没配置返回 nil（接口 nil，不是带 nil 指针的接口）。
func analysisExecutor(getenv func(string) string) analysisdata.Executor {
	socket := strings.TrimSpace(getenv(analysisSocketEnv))
	if socket == "" {
		return nil
	}
	return analysis.NewClient(socket)
}
