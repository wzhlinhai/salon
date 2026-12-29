// salon 是后端服务的入口。
//
//	salon serve [--allow-schema-drift] 启动 HTTP 服务
//	salon version                      输出二进制版本、提交与构建信息，不需要数据库
//	salon check                        校验生产配置、数据库连接、迁移一致性和边车健康（脱敏输出）
//	salon migrate up                   执行全部未执行的迁移
//	salon migrate down                 回滚最近一次迁移
//	salon migrate status               显示当前迁移版本
//	salon openapi                      输出 OpenAPI 文档（JSON），供前端生成类型，不需要数据库
//	salon bootstrap -tenant 名称 -store 名称 -owner-name 姓名 -owner-number 编号 -owner-account 账号
//	                                   开店：建门店、老板和默认角色。老板密码从 BOOTSTRAP_PASSWORD 读取
//
// 环境变量：DATABASE_URL（必填）；serve 还需要 JWT_SECRET（至少 32 字节），
// 可选 HTTP_ADDR（默认 :8080）、METRICS_ADDR（内部 Prometheus /metrics 地址，例如 127.0.0.1:9090，绝不挂在公网端口）、TOKEN_TTL（默认 12h）、LOG_FORMAT（text/json，默认 text）、LOG_LEVEL（debug/info/warn/error，默认 info）、
// SHUTDOWN_TIMEOUT（默认 20s）、SHUTDOWN_DRAIN_DELAY（生产默认 2s，DEV_MODE=1 默认 0s）、
// LOGIN_RATE_LIMIT_MAX（默认 60）、LOGIN_RATE_LIMIT_WINDOW（默认 1m）、
// DB_MAX_CONNS、DB_MIN_CONNS、DB_MAX_CONN_LIFETIME、DB_MAX_CONN_IDLE_TIME、DB_HEALTH_CHECK_PERIOD。
// AI 对话可选 AI_API_KEY（设置后启用）、AI_BASE_URL（默认 https://api.deepseek.com）、
// AI_MODEL（默认 deepseek-flash）、AI_CONTEXT_WINDOW（上下文窗口 token 数，默认 1000000）、AI_EXTRA_HEADERS（每次模型请求附加的 HTTP 头，JSON 对象）、
// AI_MODEL_PRICES（按模型的每百万 token 单价，用于用量汇总的花费估算；格式见 backend/README.md）。
// GROUPBUY_FAKE_PLATFORMS=meituan,douyin 和 WECHAT_FAKE=1 仅在 DEV_MODE=1 下允许，未设 DEV_MODE=1 时拒绝启动。
// 顾客小程序登录用 WECHAT_APPID 和 WECHAT_SECRET 启用微信官方接口；WECHAT_FAKE=1 只在
// 开发环境启用假登录，二者不能同时设置。
// PAYROLL_AUTO_LOCK=off 关闭后台自动锁月循环（开发环境和端到端测试使用）。
// DAY_AUTO_SEAL=off 关闭后台自动封账循环（开发环境和端到端测试使用）。
// DEV_MODE=1 才允许 DEV_CLOCK_START（RFC3339，含时区）和 DEV_CLOCK_SPEED（默认 1）：业务时钟从 START 起按
// SPEED 倍速走，用于营业日彩排；非开发配置下设置它们会拒绝启动。登录令牌和微信令牌缓存仍用真实时间。
// AI_AGENT=on 且配置了 AI 模型时启动门店 AI 循环；默认关闭。
// AI_CONSTRAINTS_OFF（逗号分隔，如 plan,skills）关掉按模型可关的约束（#577）：对话约束作用于员工对话，finish-verify 与 loop-guard 同时作用于门店/员工后台运行，汇总运行不受影响；未设置全开，名字写错拒绝启动。
// ANALYSIS_SOCKET 是数据分析执行器的 unix socket 路径（ADR-0016）；设置后员工对话才有 analyze_data 工具。
// 连接美团、点评商家后台（#559，ADR-0017）要三样配置，缺哪样对应的操作就返回规则错误、其他功能不受影响：BROWSER_SOCKET（浏览器服务的 unix socket 路径）、
// PLATFORM_CONN_KEY（加密登录态的密钥，32 字节的 base64）、PLATFORM_LOGIN_URL_MEITUAN 和 PLATFORM_LOGIN_URL_DIANPING（各平台商家后台的登录页网址）。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aibrowse"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/airetention"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/analysis"
	"github.com/wzhlinhai/salon/backend/internal/analysisdata"
	"github.com/wzhlinhai/salon/backend/internal/auth"
	"github.com/wzhlinhai/salon/backend/internal/buildinfo"
	"github.com/wzhlinhai/salon/backend/internal/closing"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/devclock"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy/fakeprovider"
	"github.com/wzhlinhai/salon/backend/internal/httpapi"
	"github.com/wzhlinhai/salon/backend/internal/logging"
	"github.com/wzhlinhai/salon/backend/internal/metrics"
	"github.com/wzhlinhai/salon/backend/internal/miniprogram"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/payroll"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
	"github.com/wzhlinhai/salon/backend/internal/staff"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
	"github.com/wzhlinhai/salon/backend/internal/trends"
	"github.com/wzhlinhai/salon/backend/internal/wechat"
	"github.com/wzhlinhai/salon/backend/internal/wechat/fakewechat"
)

const (
	usage = "usage: salon serve [--allow-schema-drift] | salon version | salon check | salon openapi | salon migrate up|down|status | salon bootstrap -tenant <名称> -store <名称> -owner-name <姓名> -owner-number <编号> -owner-account <账号>"

	defaultTotalShutdownBudget = 50 * time.Second
	defaultShutdownTimeout     = 20 * time.Second
	defaultProdDrainDelay      = 2 * time.Second
	defaultHTTPGraceTimeout    = 15 * time.Second
	metricsShutdownTimeout     = 5 * time.Second
	traceFlushTimeout          = 5 * time.Second
	metricsAddrEnv             = "METRICS_ADDR"
	shutdownTimeoutEnv         = "SHUTDOWN_TIMEOUT"
	shutdownDrainDelayEnv      = "SHUTDOWN_DRAIN_DELAY"
	devModeEnv                 = "DEV_MODE"
	wechatFakeEnv              = "WECHAT_FAKE"
	groupbuyFakePlatformsEnv   = "GROUPBUY_FAKE_PLATFORMS"
	browserSocketEnv           = "BROWSER_SOCKET"
)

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
	if args[0] == "version" {
		if len(args) != 1 {
			return errors.New(usage)
		}
		return printVersion(os.Stdout)
	}
	if args[0] == "check" {
		if len(args) != 1 {
			return errors.New(usage)
		}
		return runCheck(ctx, os.Getenv, os.Stdout)
	}
	if _, err := logging.Setup(os.Getenv); err != nil {
		return err
	}
	dsnEnv := "DATABASE_URL"
	if args[0] == "migrate" || args[0] == "bootstrap" {
		if strings.TrimSpace(os.Getenv("MIGRATE_DATABASE_URL")) != "" {
			dsnEnv = "MIGRATE_DATABASE_URL"
		}
	}
	pool, err := openDatabaseEnv(ctx, dsnEnv)
	if err != nil {
		return err
	}
	var closePoolOnce sync.Once
	closePool := func() { closePoolOnce.Do(pool.Close) }
	defer closePool()

	switch {
	case args[0] == "serve":
		if err := checkServeDBRole(ctx, pool, os.Getenv); err != nil {
			return err
		}
		// AI 追踪（#619）：配了 OTLP 地址才导出，配置有问题只记警告、不阻止服务启动；进程退出时把没发出去的 span 发完。
		shutdownTrace := aitrace.SetupOrNoop(ctx, os.Getenv)
		var flushTraceOnce sync.Once
		flushTrace := func(flushCtx context.Context) error {
			var err error
			flushTraceOnce.Do(func() {
				err = shutdownTrace(flushCtx)
			})
			return err
		}
		defer func() {
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), traceFlushTimeout)
			defer cancel()
			if err := flushTrace(flushCtx); err != nil {
				slog.Warn("salon: flush ai traces", "err", err)
			}
		}()
		return serve(ctx, pool, args[1:], flushTrace, closePool)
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
	return openDatabaseEnv(ctx, "DATABASE_URL")
}

func openDatabaseEnv(ctx context.Context, dsnEnv string) (*pgxpool.Pool, error) {
	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		return nil, fmt.Errorf("%s is required", dsnEnv)
	}
	pool, err := db.NewPool(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect database: %w", err)
	}
	return pool, nil
}

// checkServeDBRole 校验 serve 使用的数据库角色权限。
// 配置 DB_REQUIRE_NONPRIV=1 或（非开发模式下配置了 MIGRATE_DATABASE_URL 分离迁移连接）时强制拒绝 superuser/BYPASSRLS；
// 其余单 DSN 开发场景仅记录警告，避免破坏既有开发与测试流程。
func checkServeDBRole(ctx context.Context, pool *pgxpool.Pool, getenv func(string) string) error {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	err := db.AssertNonPrivilegedRole(ctx, pool)
	if err == nil {
		return nil
	}
	requireNonPriv := strings.TrimSpace(getenv("DB_REQUIRE_NONPRIV")) == "1"
	splitDSN := getenv(devModeEnv) != "1" && strings.TrimSpace(getenv("MIGRATE_DATABASE_URL")) != ""
	if requireNonPriv || splitDSN {
		return err
	}
	slog.Warn("salon: running serve with privileged database role; configure a non-privileged role and set DB_REQUIRE_NONPRIV=1", "err", err)
	return nil
}

// shutdownConfig 保存优雅停机的等待和排空时长。
type shutdownConfig struct {
	Timeout    time.Duration
	DrainDelay time.Duration
}

// shutdownConfigFromEnv 解析 SHUTDOWN_TIMEOUT（默认 45s）和 SHUTDOWN_DRAIN_DELAY（生产默认 2s，DEV_MODE=1 默认 0s）。
func shutdownConfigFromEnv(getenv func(string) string) (shutdownConfig, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	cfg := shutdownConfig{
		Timeout:    defaultShutdownTimeout,
		DrainDelay: defaultProdDrainDelay,
	}
	if getenv(devModeEnv) == "1" {
		cfg.DrainDelay = 0
	}
	if raw := strings.TrimSpace(getenv(shutdownTimeoutEnv)); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return shutdownConfig{}, fmt.Errorf("%s: invalid duration %q (must be > 0)", shutdownTimeoutEnv, raw)
		}
		cfg.Timeout = d
	}
	if raw := strings.TrimSpace(getenv(shutdownDrainDelayEnv)); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < 0 {
			return shutdownConfig{}, fmt.Errorf("%s: invalid duration %q (must be >= 0)", shutdownDrainDelayEnv, raw)
		}
		cfg.DrainDelay = d
	}
	return cfg, nil
}

// checkDevOnlyFlags 拦截在非开发配置（未设 DEV_MODE=1）下开启假微信登录或假团购平台，避免生产误开。
func checkDevOnlyFlags(getenv func(string) string) error {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	if getenv(devModeEnv) == "1" {
		return nil
	}
	if strings.TrimSpace(getenv(wechatFakeEnv)) == "1" {
		return errors.New("WECHAT_FAKE=1 requires DEV_MODE=1; never enable fake WeChat login in production")
	}
	if strings.TrimSpace(getenv(groupbuyFakePlatformsEnv)) != "" {
		return errors.New("GROUPBUY_FAKE_PLATFORMS requires DEV_MODE=1; never enable fake groupbuy platforms in production")
	}
	return nil
}

// checkSchemaParity 检查数据库迁移版本是否落后于当前二进制；allowDrift 为真时仅记警告。
func checkSchemaParity(ctx context.Context, pool *pgxpool.Pool, allowDrift bool) error {
	pending, err := db.PendingMigrations(ctx, pool)
	if err != nil {
		return fmt.Errorf("check migrations: %w", err)
	}
	if len(pending) == 0 {
		return nil
	}
	if allowDrift {
		slog.Warn("salon: database schema has pending migrations (--allow-schema-drift)", "pending_count", len(pending), "first_pending", pending[0])
		return nil
	}
	return fmt.Errorf("database schema has %d pending migration(s) (first pending: %d); run 'salon migrate up' first or pass --allow-schema-drift", len(pending), pending[0])
}

func sidecarSocketsFromEnv(getenv func(string) string) map[string]string {
	if getenv == nil {
		return nil
	}
	out := map[string]string{}
	if sock := strings.TrimSpace(getenv(analysisSocketEnv)); sock != "" {
		out["analysis"] = sock
	}
	if sock := strings.TrimSpace(getenv(browserSocketEnv)); sock != "" {
		out["browser"] = sock
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func serve(ctx context.Context, pool *pgxpool.Pool, args []string, flushTrace func(context.Context) error, closePool func()) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	allowSchemaDrift := fs.Bool("allow-schema-drift", false, "允许数据库迁移落后于二进制版本时启动")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(usage)
	}
	if err := checkDevOnlyFlags(os.Getenv); err != nil {
		return err
	}
	shutdownCfg, err := shutdownConfigFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	if err := checkSchemaParity(ctx, pool, *allowSchemaDrift); err != nil {
		return err
	}
	bi := buildinfo.Info()
	slog.Info("salon: starting", "version", bi.Version, "commit", bi.Commit, "build_time", bi.BuildTime, "go_version", bi.GoVersion)
	metrics.Default().SetDBPool(pool)
	defer metrics.Default().SetDBPool(nil)
	storeai.SetOnInboxNotify(storeai.NotifyDefaultInbox)
	defer storeai.SetOnInboxNotify(nil)

	ttl := 12 * time.Hour
	if v := os.Getenv("TOKEN_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("TOKEN_TTL: invalid duration %q", v)
		}
		ttl = d
	}
	loginRateLimit, err := loginRateLimitFromEnv(os.Getenv)
	if err != nil {
		return err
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
	cbCfg, err := ai.CircuitBreakerConfigFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	var model func() ai.Model
	if cfg.APIKey != "" {
		m := wrapModelWithCircuitBreaker("primary", ai.NewOpenAIModel(cfg), cbCfg, metrics.Default(), slog.Default())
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
	aiLimit := aiusage.NewLimiter(prices, now)
	providers, fakes, err := fakeGroupbuyFromEnv(os.Getenv, now())
	if err != nil {
		return err
	}
	if len(fakes) > 0 {
		slog.Warn("dev-only fake groupbuy platforms enabled; never set GROUPBUY_FAKE_PLATFORMS in production", "platforms", fakes)
	}
	wechatProvider, err := wechatLoginProvider(os.Getenv)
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

	var ready atomic.Bool
	apiConfig := httpapi.Config{
		Authenticate: authn.Authenticate, AuthenticateCustomer: authn.AuthenticateCustomer,
		Login: authn.Login, CustomerLogin: customerLogin.Login, AIModel: model, AIPrices: prices, Groupbuy: providers, AIAgent: agentOn,
		PlatformConn: platformConn, Trends: trendSvc,
		Ready:          ready.Load,
		SidecarSockets: sidecarSocketsFromEnv(os.Getenv),
		LoginRateLimit: loginRateLimit,
		Logger:         slog.Default(),
	}
	if !*allowSchemaDrift {
		apiConfig.CheckSchema = func(checkCtx context.Context) error {
			pending, err := db.PendingMigrations(checkCtx, pool)
			if err != nil {
				return err
			}
			if len(pending) > 0 {
				return fmt.Errorf("%d pending migration(s)", len(pending))
			}
			return nil
		}
	}
	wiring.apply(&apiConfig)
	e, registry := httpapi.New(pool, apiConfig)
	if strings.TrimSpace(os.Getenv("AI_API_KEY")) != "" {
		if err := checkRequiredModelPrices(os.Getenv, prices); err != nil {
			return err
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

	onlineEval, err := newOnlineEvaluator(os.Getenv, pool, cfg, cbCfg, model, aiLimit, slog.Default())
	if err != nil {
		return err
	}
	if onlineEval != nil {
		if runner.Observer == nil {
			runner.Observer = &storeobs.Observer{Logger: slog.Default()}
		}
		runner.Observer.OnlineEval = onlineEval
		onlineEval.Start()
		slog.Info("ai online eval", "enabled", true)
	}

	var loops []func(context.Context)
	loops = append(loops, func(loopCtx context.Context) {
		drafts.RunExpiry(loopCtx, pool, registry, now, slog.Default())
	})
	loops = append(loops, func(loopCtx context.Context) {
		airetention.RunLoop(loopCtx, pool, now, airetention.DefaultConfig(), slog.Default())
	})
	startLoops(wiring, os.Getenv("PAYROLL_AUTO_LOCK") != "off", os.Getenv("DAY_AUTO_SEAL") != "off", agentOn,
		func(clock func() time.Time) {
			loops = append(loops, func(loopCtx context.Context) {
				payroll.RunAutoLock(loopCtx, pool, clock, slog.Default())
			})
		},
		func(clock func() time.Time) {
			loops = append(loops, func(loopCtx context.Context) {
				closing.RunAutoSeal(loopCtx, pool, clock, slog.Default())
			})
		},
		func(clock func() time.Time) {
			runner.Limit = aiLimit
			loops = append(loops, func(loopCtx context.Context) {
				storeai.RunLoop(loopCtx, pool, clock, runner.Run, slog.Default())
			})
		})
	// 行业趋势（#641）：没配来源（trendSvc 为 nil）时不启动；采集在这个后台循环里做，不在任何 AI 运行里。
	storeai.SetTrendsEnabled(trendSvc.Enabled())
	if trendSvc.Enabled() {
		loops = append(loops, func(loopCtx context.Context) {
			trends.RunLoop(loopCtx, trendSvc, pool, now, slog.Default())
		})
	}
	slog.Info("trends collection", "enabled", trendSvc.Enabled())
	slog.Info("store ai agent", "enabled", agentOn)

	var metricsSrv *http.Server
	if metricsAddr := strings.TrimSpace(os.Getenv(metricsAddrEnv)); metricsAddr != "" {
		metricsSrv = newMetricsServer(metricsAddr, metrics.Default())
		slog.Info("salon: internal metrics endpoint enabled", "addr", metricsAddr)
	}

	sc := echo.StartConfig{
		Address:         addr,
		HideBanner:      true,
		GracefulTimeout: defaultHTTPGraceTimeout,
	}
	return runServerLifecycle(ctx, lifecycleConfig{
		StartConfig:     sc,
		Handler:         e,
		MetricsServer:   metricsSrv,
		Ready:           &ready,
		DrainDelay:      shutdownCfg.DrainDelay,
		ShutdownTimeout: shutdownCfg.Timeout,
		Loops:           loops,
		DrainOnlineEval: onlineEval.Shutdown,
		FlushTrace:      flushTrace,
		ClosePool:       closePool,
	})
}

// lifecycleConfig 描述 HTTP 服务和后台循环的协调启停配置。
type lifecycleConfig struct {
	StartConfig         echo.StartConfig
	Handler             http.Handler
	MetricsServer       *http.Server
	MetricsListener     net.Listener
	Ready               *atomic.Bool
	DrainDelay          time.Duration
	ShutdownTimeout     time.Duration
	TotalShutdownBudget time.Duration
	Loops               []func(ctx context.Context)
	DrainOnlineEval     func(ctx context.Context) error
	FlushTrace          func(ctx context.Context) error
	ClosePool           func()
}

// newMetricsServer 构造只挂载内部 GET /metrics 的独立 HTTP 服务，绝不复用公网 Echo 路由。
func newMetricsServer(addr string, reg *metrics.Registry) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("/metrics", reg.Handler())
	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
}

// runServerLifecycle 按严格顺序协调服务关闭，并受单一总停机预算限制（默认 50s，小于容器 stop_grace_period 60s）：
// 1) 置 ready=false（/readyz 立即 503）；2) 等待排空延迟；3) 取消在途请求 context（主动结束 SSE）并优雅排空 HTTP 与内部 /metrics；
// 4) 取消后台循环 context 并等待全部后台任务退出；5) 刷新在线评测与 AI 追踪 span；6) 最后关闭数据库连接池。
func runServerLifecycle(sigCtx context.Context, cfg lifecycleConfig) error {
	if cfg.Ready == nil {
		cfg.Ready = &atomic.Bool{}
	}
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = defaultShutdownTimeout
	}
	if cfg.TotalShutdownBudget <= 0 {
		cfg.TotalShutdownBudget = defaultTotalShutdownBudget
	}

	var deadlineMu sync.Mutex
	var shutdownDeadline time.Time
	recordDeadline := func() {
		deadlineMu.Lock()
		if shutdownDeadline.IsZero() {
			shutdownDeadline = time.Now().Add(cfg.TotalShutdownBudget)
		}
		deadlineMu.Unlock()
	}
	remaining := func(capDur time.Duration) time.Duration {
		if capDur <= 0 {
			return 0
		}
		deadlineMu.Lock()
		dl := shutdownDeadline
		deadlineMu.Unlock()
		if dl.IsZero() {
			return capDur
		}
		rem := time.Until(dl)
		if rem <= 0 {
			return 0
		}
		if rem > capDur {
			return capDur
		}
		return rem
	}

	loopCtx, cancelLoops := context.WithCancel(context.Background())
	var loopWG sync.WaitGroup
	for _, fn := range cfg.Loops {
		loopWG.Go(func() { fn(loopCtx) })
	}

	var metricsWG sync.WaitGroup
	if cfg.MetricsServer != nil {
		metricsWG.Go(func() {
			var err error
			if cfg.MetricsListener != nil {
				err = cfg.MetricsServer.Serve(cfg.MetricsListener)
			} else {
				err = cfg.MetricsServer.ListenAndServe()
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("salon: internal metrics server stopped unexpectedly", "addr", cfg.MetricsServer.Addr, "err", err)
			}
		})
	}

	httpCtx, cancelHTTP := context.WithCancel(context.Background())
	reqCtx, cancelReqs := context.WithCancel(context.Background())
	defer cancelReqs()
	httpDone := make(chan struct{})
	cfg.Ready.Store(true)

	// 在 DrainDelay 结束后仅取消 SSE/流式请求的 context，让普通业务写请求在排空窗口内自然完成。
	wrappedHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isStreamingRequest(r) {
			cfg.Handler.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		stop := context.AfterFunc(reqCtx, cancel)
		defer func() {
			stop()
			cancel()
		}()
		cfg.Handler.ServeHTTP(w, r.WithContext(ctx))
	})

	var triggerWG sync.WaitGroup
	triggerWG.Go(func() {
		select {
		case <-sigCtx.Done():
			recordDeadline()
			cfg.Ready.Store(false)
			if delay := remaining(cfg.DrainDelay); delay > 0 {
				timer := time.NewTimer(delay)
				<-timer.C
			}
			cancelReqs()
			cancelHTTP()
		case <-httpDone:
		}
	})

	httpErr := cfg.StartConfig.Start(httpCtx, wrappedHandler)
	recordDeadline()
	cfg.Ready.Store(false)
	close(httpDone)
	cancelReqs()
	cancelHTTP()
	triggerWG.Wait()

	if cfg.MetricsServer != nil {
		if mTimeout := remaining(metricsShutdownTimeout); mTimeout > 0 {
			mCtx, mCancel := context.WithTimeout(context.Background(), mTimeout)
			if err := cfg.MetricsServer.Shutdown(mCtx); err != nil {
				slog.Warn("salon: shutdown metrics server", "err", err)
			}
			mCancel()
		} else {
			_ = cfg.MetricsServer.Close()
		}
		metricsWG.Wait()
	}

	cancelLoops()
	loopsDone := make(chan struct{})
	go func() {
		loopWG.Wait()
		close(loopsDone)
	}()
	if loopTimeout := remaining(cfg.ShutdownTimeout); loopTimeout > 0 {
		timer := time.NewTimer(loopTimeout)
		select {
		case <-loopsDone:
			timer.Stop()
			slog.Info("salon: background loops stopped cleanly")
		case <-timer.C:
			slog.Warn("salon: timed out waiting for background loops to stop", "timeout", loopTimeout)
		}
	} else {
		slog.Warn("salon: skipping background loop wait (total shutdown budget exhausted)")
	}

	if cfg.DrainOnlineEval != nil {
		if evalTimeout := remaining(traceFlushTimeout); evalTimeout > 0 {
			evalCtx, evalCancel := context.WithTimeout(context.Background(), evalTimeout)
			if err := cfg.DrainOnlineEval(evalCtx); err != nil {
				slog.Warn("salon: drain online eval queue", "err", err)
			}
			evalCancel()
		} else {
			slog.Warn("salon: skipping online eval drain (total shutdown budget exhausted)")
		}
	}

	if cfg.FlushTrace != nil {
		if flushTimeout := remaining(traceFlushTimeout); flushTimeout > 0 {
			flushCtx, cancel := context.WithTimeout(context.Background(), flushTimeout)
			if err := cfg.FlushTrace(flushCtx); err != nil {
				slog.Warn("salon: flush ai traces", "err", err)
			}
			cancel()
		} else {
			slog.Warn("salon: skipping ai trace flush (total shutdown budget exhausted)")
		}
	}
	if cfg.ClosePool != nil {
		cfg.ClosePool()
	}
	return httpErr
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
	alertWebhook, err := storeobs.NewAlertWebhookFromEnv(getenv, slog.Default())
	if err != nil {
		return nil, err
	}
	// #716：可观测（告警 Webhook 等）经 storeobs.Observer 接入，Runner 上只有一个 Observer 字段。
	var observer *storeobs.Observer
	if alertWebhook != nil {
		observer = &storeobs.Observer{AlertWebhook: alertWebhook, Logger: slog.Default()}
	}
	return &storeai.Runner{
		Registry: registry, Model: model, Logger: slog.Default(),
		Compaction: compaction, MCP: mcp, Analysis: analysisExecutor(getenv),
		ConstraintsOff: constraintsOff, Observer: observer,
	}, nil
}

// wrapModelWithCircuitBreaker 为上游模型挂载自适应熔断器并接入内部 Prometheus 指标与结构化日志；
// 熔断器被配置禁用（FailureThreshold <= 0）时原样返回底层模型。
func wrapModelWithCircuitBreaker(name string, inner ai.Model, cfg ai.CircuitBreakerConfig, reg *metrics.Registry, logger *slog.Logger) ai.Model {
	if inner == nil || cfg.FailureThreshold <= 0 {
		return inner
	}
	if logger == nil {
		logger = slog.Default()
	}
	modelName := ai.ModelName(inner)
	if reg != nil {
		reg.SetAICircuitState(name, int(ai.CircuitClosed))
	}
	cfg.OnStateChange = func(from, to ai.CircuitState, trips int, openFor time.Duration) {
		if reg != nil {
			reg.SetAICircuitState(name, int(to))
			if to == ai.CircuitOpen {
				reg.IncAICircuitTrip(name)
			}
		}
		if to == ai.CircuitOpen {
			logger.Warn("ai upstream circuit opened", "circuit", name, "model", modelName, "from", from.String(), "trips", trips, "open_for", openFor)
		} else {
			logger.Info("ai upstream circuit state changed", "circuit", name, "model", modelName, "from", from.String(), "to", to.String())
		}
	}
	cfg.OnReject = func(ai.CircuitState) {
		if reg != nil {
			reg.IncAICircuitRejected(name)
		}
	}
	return ai.NewCircuitBreaker(cfg).Wrap(inner)
}

// newOnlineEvaluator 按环境变量装配可选的异步在线抽样评测器与 Langfuse 评分推送器；采样率为 0 时返回 (nil, nil)。
func newOnlineEvaluator(getenv func(string) string, pool *pgxpool.Pool, aiCfg ai.OpenAIConfig, cbCfg ai.CircuitBreakerConfig, mainModel func() ai.Model, limit *aiusage.Limiter, logger *slog.Logger) (*storeobs.OnlineEvaluator, error) {
	evalCfg, err := storeobs.OnlineEvalConfigFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	if !evalCfg.Enabled() {
		return nil, nil
	}
	sink, err := storeobs.NewLangfuseScoreSinkFromEnv(getenv, logger)
	if err != nil {
		return nil, err
	}
	judgeModel := mainModel
	if evalCfg.JudgeModel != "" && aiCfg.APIKey != "" {
		overrideCfg := aiCfg
		overrideCfg.Model = evalCfg.JudgeModel
		jm := wrapModelWithCircuitBreaker("judge", ai.NewOpenAIModel(overrideCfg), cbCfg, metrics.Default(), logger)
		judgeModel = func() ai.Model { return jm }
	}
	var scoreSink storeobs.OnlineScoreSink
	if sink != nil {
		scoreSink = sink
	}
	evaluator := storeobs.NewOnlineEvaluator(evalCfg, pool, judgeModel, scoreSink, logger)
	if evaluator != nil {
		evaluator.SetLimiter(limit)
	}
	return evaluator, nil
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
func startLoops(w clockWiring, autoLock, autoSeal, aiAgent bool, runAutoLock, runAutoSeal, runAILoop func(now func() time.Time)) {
	if autoLock {
		runAutoLock(w.Now)
	}
	if autoSeal {
		runAutoSeal(w.Now)
	}
	if aiAgent {
		runAILoop(w.Now)
	}
}

func aiAgentEnabled(value string, modelConfigured bool) bool {
	return value == "on" && modelConfigured
}

// wechatLoginProvider 按环境变量选择真实或开发假微信登录；二者同时配置或非 DEV_MODE 下开假登录时拒绝启动。
func wechatLoginProvider(getenv func(string) string) (wechat.Provider, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	appID, secret := getenv("WECHAT_APPID"), getenv("WECHAT_SECRET")
	real := appID != "" || secret != ""
	fake := strings.TrimSpace(getenv(wechatFakeEnv)) == "1"
	if fake && real {
		return nil, errors.New("WECHAT_FAKE and WECHAT_APPID/WECHAT_SECRET cannot both be set")
	}
	if fake {
		if getenv(devModeEnv) != "1" {
			return nil, errors.New("WECHAT_FAKE=1 requires DEV_MODE=1; never enable fake WeChat login in production")
		}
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

// fakeGroupbuyFromEnv 校验 DEV_MODE 并按 GROUPBUY_FAKE_PLATFORMS 注册内存假适配器。
func fakeGroupbuyFromEnv(getenv func(string) string, now time.Time) (*groupbuy.Providers, []string, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	raw := strings.TrimSpace(getenv(groupbuyFakePlatformsEnv))
	if raw != "" && getenv(devModeEnv) != "1" {
		return nil, nil, errors.New("GROUPBUY_FAKE_PLATFORMS requires DEV_MODE=1; never enable fake groupbuy platforms in production")
	}
	providers, platforms := fakeGroupbuy(raw, now)
	return providers, platforms, nil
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

func printVersion(out io.Writer) error {
	_, err := fmt.Fprintln(out, buildinfo.Info().String())
	return err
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

func loginRateLimitFromEnv(getenv func(string) string) (*httpapi.LoginRateLimitConfig, error) {
	cfg := &httpapi.LoginRateLimitConfig{
		Max:    httpapi.DefaultLoginRateLimitMax,
		Window: httpapi.DefaultLoginRateLimitWindow,
	}
	if raw := strings.TrimSpace(getenv("LOGIN_RATE_LIMIT_MAX")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("LOGIN_RATE_LIMIT_MAX: must be a positive integer (got %q)", raw)
		}
		cfg.Max = n
	}
	if raw := strings.TrimSpace(getenv("LOGIN_RATE_LIMIT_WINDOW")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("LOGIN_RATE_LIMIT_WINDOW: invalid duration %q", raw)
		}
		cfg.Window = d
	}
	if raw := strings.TrimSpace(getenv("LOGIN_TRUSTED_PROXIES")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			s := strings.TrimSpace(part)
			if s == "" {
				continue
			}
			p, err := netip.ParsePrefix(s)
			if err != nil {
				return nil, fmt.Errorf("LOGIN_TRUSTED_PROXIES: invalid CIDR %q", s)
			}
			cfg.TrustedProxies = append(cfg.TrustedProxies, p)
		}
	}
	return cfg, nil
}

// isStreamingRequest 判断请求是否为 SSE 长连接，停机排空期结束时只主动取消这些请求，不打断普通写请求。
func isStreamingRequest(r *http.Request) bool {
	if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		return true
	}
	p := r.URL.Path
	return p == storeai.InboxStreamPath || aiconversations.IsStreamPath(p)
}
