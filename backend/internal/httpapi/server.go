// Package httpapi 组装 HTTP 接口。
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humaecho"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"

	"github.com/wzhlinhai/salon/backend/internal/aftersales"
	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/attendance"
	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/auth"
	"github.com/wzhlinhai/salon/backend/internal/booking"
	"github.com/wzhlinhai/salon/backend/internal/buildinfo"
	"github.com/wzhlinhai/salon/backend/internal/cards"
	"github.com/wzhlinhai/salon/backend/internal/catalog"
	"github.com/wzhlinhai/salon/backend/internal/closing"
	"github.com/wzhlinhai/salon/backend/internal/collections"
	"github.com/wzhlinhai/salon/backend/internal/commission"
	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/dataio"
	"github.com/wzhlinhai/salon/backend/internal/debts"
	"github.com/wzhlinhai/salon/backend/internal/devclock"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy"
	"github.com/wzhlinhai/salon/backend/internal/miniprogram"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/payroll"
	"github.com/wzhlinhai/salon/backend/internal/performance"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
	"github.com/wzhlinhai/salon/backend/internal/redpackets"
	"github.com/wzhlinhai/salon/backend/internal/reports"
	"github.com/wzhlinhai/salon/backend/internal/rotation"
	"github.com/wzhlinhai/salon/backend/internal/servicerecords"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/slotfill/filler"
	"github.com/wzhlinhai/salon/backend/internal/staff"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
	"github.com/wzhlinhai/salon/backend/internal/stores"
	"github.com/wzhlinhai/salon/backend/internal/storeskills"
	"github.com/wzhlinhai/salon/backend/internal/trends"
)

// Authenticator 从请求中识别调用者。识别不出时返回 false，业务操作会返回 401。
type Authenticator func(r *http.Request) (ops.Caller, bool)

// LoginFunc 校验账号密码并返回登录凭证。
type LoginFunc func(ctx context.Context, account, password string) (string, error)

// CustomerLoginFunc 用微信 code 和可选的手机号 code 登录顾客小程序。
type CustomerLoginFunc func(ctx context.Context, storeID uuid.UUID, code, phoneCode string) (miniprogram.LoginResult, error)

// Config 是组装 HTTP 接口所需的依赖。
type Config struct {
	// Groupbuy 保存已配置的平台实现；未配置的平台拒绝操作。
	Groupbuy *groupbuy.Providers
	// Now 提供每次业务调用的时刻，nil 时使用真实时钟。
	Now func() time.Time
	// DevClock 非空时额外开放只读的 GET /dev/clock，报告业务时钟的现在和倍速；只给开发时钟用。
	DevClock     *devclock.Clock
	Authenticate Authenticator
	// AuthenticateCustomer 识别顾客小程序凭证；与员工 Authenticate 互不通用。
	AuthenticateCustomer Authenticator
	Login                LoginFunc
	CustomerLogin        CustomerLoginFunc
	// AIModel 返回 AI 对话使用的模型；返回 nil 时发话（send_ai_message）返回 503。
	AIModel func() ai.Model
	// AIPrices 是按模型配的单价，用来估算 AI 用量汇总里的花费；没配的模型不估算。
	AIPrices aiusage.Prices
	// AIAgent 表示门店 AI 循环在跑；不在跑时员工发话（send_ai_message）返回 503 AI 未启用。
	AIAgent bool
	// PlatformConn 管门店的商家后台连接（#559）；nil 时这组操作都返回「未配置」。
	PlatformConn *platformconn.Service
	// Trends 是行业趋势（#641）的来源配置；nil 表示没配来源（功能「没开」，名单仍可维护）。
	Trends *trends.Service
	// Ready 返回服务是否处于可接收流量状态；返回 false 时 /readyz 与 /healthz 立即返回 503（draining）。nil 视为始终就绪。
	Ready func() bool
	// CheckSchema 是可选的数据库迁移一致性检查；返回非 nil 错误时 /readyz 与 /healthz 返回 503。
	CheckSchema func(ctx context.Context) error
	// SidecarSockets 是可选的边车 Unix socket 路径（如 analysis、browser）；非空路径会在 /readyz 中探测 /healthz。
	SidecarSockets map[string]string
	// LoginRateLimit 配置员工与顾客登录接口按 IP 的限流；nil 时使用宽松默认值。
	LoginRateLimit *LoginRateLimitConfig
	// Logger 是访问日志使用的 logger；nil 时使用 slog.Default()。
	Logger *slog.Logger
}

func init() {
	// 业务操作返回的列表都不是 nil（空列表返回 []），OpenAPI 里不标为可空，前端类型因此更准确。
	huma.DefaultArrayNullable = false
}

// New 返回配置好路由的 Echo 实例，以及注册了全部业务操作的 Registry（供 AI 使用）。
func New(pool *pgxpool.Pool, cfg Config) (*echo.Echo, *ops.Registry) {
	e := echo.New()
	e.Use(middleware.Recover())
	e.Use(accessLogMiddleware(cfg.Logger))
	e.GET("/livez", livez())
	readyHandler := readyz(pool, cfg.Ready, cfg.CheckSchema, cfg.SidecarSockets)
	e.GET("/readyz", readyHandler)
	e.GET("/healthz", readyHandler)
	registerDevClock(e, cfg.DevClock)

	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			caller, ok := ops.Caller{}, false
			if cfg.Authenticate != nil {
				caller, ok = cfg.Authenticate(c.Request())
			}
			if !ok && strings.HasPrefix(c.Request().URL.Path, ops.PathPrefix) && cfg.AuthenticateCustomer != nil {
				caller, ok = cfg.AuthenticateCustomer(c.Request())
			}
			if ok {
				c.SetRequest(c.Request().WithContext(ops.WithCaller(c.Request().Context(), caller)))
			}
			return next(c)
		}
	})

	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	var rlCfg LoginRateLimitConfig
	if cfg.LoginRateLimit != nil {
		rlCfg = *cfg.LoginRateLimit
	}
	rlNow := rlCfg.Now
	if rlNow == nil {
		rlNow = cfg.Now
	}
	staffLimiter := newIPRateLimiter(rlCfg.Max, rlCfg.Window, rlCfg.MaxBuckets, rlNow)
	customerLimiter := newIPRateLimiter(rlCfg.Max, rlCfg.Window, rlCfg.MaxBuckets, rlNow)
	e.Use(loginRateLimitMiddleware(staffLimiter, customerLimiter, rlCfg.TrustedProxies))

	hc := huma.DefaultConfig("Salon API", "0.1.0")
	// 不给响应体加 $schema 字段。
	hc.CreateHooks = nil
	api := humaecho.New(e, hc)
	registerLogin(api, cfg.Login)
	registerCustomerLogin(api, cfg.CustomerLogin)

	reg := ops.NewRegistry(pool, api, cfg.Now)
	model := cfg.AIModel
	if model == nil {
		model = func() ai.Model { return nil }
	}
	aiconversations.Register(reg)
	aidirect.Register(reg)
	aiconversations.RegisterStream(e, pool)
	aiconversations.RegisterImages(e, pool)
	aiconversations.RegisterAttachments(e, pool, cfg.Now)
	groupbuy.Register(reg, cfg.Groupbuy)
	stores.Register(reg)
	staff.Register(reg)
	catalog.Register(reg)
	aftersales.Register(reg)
	orders.Register(reg)
	collections.Register(reg)
	closing.Register(reg)
	performance.Register(reg)
	reports.Register(reg, pool, cfg.AIPrices)
	commission.Register(reg)
	payroll.Register(reg)
	attendance.Register(reg)
	rotation.Register(reg)
	booking.Register(reg)
	debts.Register(reg)
	redpackets.Register(reg)
	storeai.Register(reg)
	aimemory.Register(reg)
	storeai.RegisterRuns(reg, cfg.AIPrices)
	storeobs.RegisterOps(reg)
	storeai.RegisterChat(reg, func() bool { return cfg.AIAgent && model() != nil })
	storeai.RegisterInboxStream(e)
	storeskills.Register(reg)
	aiusage.Register(reg, cfg.AIPrices)
	cards.Register(reg)
	customers.Register(reg)
	servicerecords.Register(reg)
	miniprogram.Register(reg)
	dataio.Register(reg)
	settings.Register(reg)
	audit.Register(reg)
	drafts.Register(reg)
	filler.Register(reg)
	platformconn.Register(reg, cfg.PlatformConn)
	trends.Register(reg, cfg.Trends)
	dataio.RegisterHTTP(e, pool, cfg.Now)
	return e, reg
}

type loginInput struct {
	Body struct {
		Account  string `json:"account" minLength:"1" maxLength:"50"`
		Password string `json:"password" minLength:"1" maxLength:"128"`
	}
}

type loginOutput struct {
	Body struct {
		Token string `json:"token" doc:"登录凭证，放在 Authorization: Bearer 头里"`
	}
}

func registerLogin(api huma.API, login LoginFunc) {
	huma.Register(api, huma.Operation{
		OperationID: "login",
		Method:      http.MethodPost,
		Path:        "/api/auth/login",
		Summary:     "员工登录",
	}, func(ctx context.Context, in *loginInput) (*loginOutput, error) {
		token, err := login(ctx, in.Body.Account, in.Body.Password)
		if errors.Is(err, auth.ErrLoginLocked) {
			return nil, huma.Error429TooManyRequests("登录失败次数过多，请 15 分钟后再试")
		}
		if errors.Is(err, auth.ErrInvalidLogin) {
			return nil, huma.Error401Unauthorized("账号或密码不正确")
		}
		if err != nil {
			return nil, err
		}
		out := &loginOutput{}
		out.Body.Token = token
		return out, nil
	})
}

type customerLoginInput struct {
	Body struct {
		StoreID   uuid.UUID `json:"store_id" format:"uuid" doc:"门店 ID"`
		Code      string    `json:"code" minLength:"1" maxLength:"200" doc:"微信小程序登录 code"`
		PhoneCode string    `json:"phone_code,omitempty" maxLength:"200" doc:"微信手机号 code；不填时已有绑定仍可登录"`
	}
}

type customerLoginOutput struct {
	Body miniprogram.LoginResult
}

func registerCustomerLogin(api huma.API, login CustomerLoginFunc) {
	huma.Register(api, huma.Operation{
		OperationID: "customer_login",
		Method:      http.MethodPost,
		Path:        "/api/customer/login",
		Summary:     "顾客微信登录",
	}, func(ctx context.Context, in *customerLoginInput) (*customerLoginOutput, error) {
		if login == nil {
			return nil, huma.Error503ServiceUnavailable(miniprogram.ErrDisabled.Error())
		}
		result, err := login(ctx, in.Body.StoreID, in.Body.Code, in.Body.PhoneCode)
		switch {
		case errors.Is(err, miniprogram.ErrDisabled):
			return nil, huma.Error503ServiceUnavailable(miniprogram.ErrDisabled.Error())
		case errors.Is(err, miniprogram.ErrStoreNotFound):
			return nil, huma.Error404NotFound(miniprogram.ErrStoreNotFound.Error())
		case errors.Is(err, miniprogram.ErrWechatLoginFailed):
			return nil, huma.Error401Unauthorized(miniprogram.ErrWechatLoginFailed.Error())
		case err != nil:
			var rule *ops.RuleError
			if errors.As(err, &rule) {
				return nil, huma.NewError(http.StatusConflict, rule.Message)
			}
			return nil, err
		}
		return &customerLoginOutput{Body: result}, nil
	})
}

type liveResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

type healthResponse struct {
	Status   string            `json:"status"`
	Database string            `json:"database,omitempty"`
	Schema   string            `json:"schema,omitempty"`
	Sidecars map[string]string `json:"sidecars,omitempty"`
}

func livez() echo.HandlerFunc {
	return func(c *echo.Context) error {
		bi := buildinfo.Info()
		return c.JSON(http.StatusOK, liveResponse{
			Status:  "ok",
			Version: bi.Version,
			Commit:  bi.Commit,
		})
	}
}

func readyz(pool *pgxpool.Pool, ready func() bool, checkSchema func(context.Context) error, sidecars map[string]string) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if ready != nil && !ready() {
			return c.JSON(http.StatusServiceUnavailable, healthResponse{Status: "draining"})
		}
		ctx, cancel := context.WithTimeout(c.Request().Context(), 2*time.Second)
		defer cancel()
		if pool == nil || pool.Ping(ctx) != nil {
			return c.JSON(http.StatusServiceUnavailable, healthResponse{Status: "unavailable", Database: "unreachable"})
		}

		resp := healthResponse{Status: "ok", Database: "ok"}
		healthy := true

		if checkSchema != nil {
			if err := checkSchema(ctx); err != nil {
				resp.Schema = "out_of_date"
				healthy = false
			} else {
				resp.Schema = "ok"
			}
		}

		if len(sidecars) > 0 {
			results := make(map[string]string, len(sidecars))
			for name, sock := range sidecars {
				trimmed := strings.TrimSpace(sock)
				if trimmed == "" {
					continue
				}
				if err := CheckUnixSocketHealth(ctx, trimmed); err != nil {
					results[name] = "unreachable"
					healthy = false
				} else {
					results[name] = "ok"
				}
			}
			if len(results) > 0 {
				resp.Sidecars = results
			}
		}

		if !healthy {
			resp.Status = "unavailable"
			return c.JSON(http.StatusServiceUnavailable, resp)
		}
		return c.JSON(http.StatusOK, resp)
	}
}

// CheckUnixSocketHealth 通过 Unix domain socket 访问边车服务的 GET /healthz，状态码为 200 时返回 nil。
func CheckUnixSocketHealth(ctx context.Context, socketPath string) error {
	dialer := &net.Dialer{Timeout: 1500 * time.Millisecond}
	transport := &http.Transport{
		DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(dialCtx, "unix", socketPath)
		},
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{Transport: transport, Timeout: 1500 * time.Millisecond}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://sidecar/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sidecar healthz returned status %d", resp.StatusCode)
	}
	return nil
}
