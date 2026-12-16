package platformconn

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/browser"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// Platform 是商家后台所在的平台。
type Platform string

// 现在支持的两个平台。
const (
	Meituan  Platform = "meituan"
	Dianping Platform = "dianping"
)

// Platforms 是全部平台，按显示顺序。
var Platforms = []Platform{Meituan, Dianping}

// Label 是平台的中文名。
func (p Platform) Label() string {
	switch p {
	case Meituan:
		return "美团"
	case Dianping:
		return "大众点评"
	}
	return string(p)
}

// 连接状态。NotConnected 只在查询结果里出现，库里没有这样的行。
const (
	StatusConnected      = "connected"
	StatusNeedsReconnect = "needs_reconnect"
	StatusNotConnected   = "not_connected"
)

// LoginIdle 是登录会话没有动静多久后自动关；浏览器服务闲置关闭的默认值也是 10 分钟，这边先到或同时到。
const LoginIdle = 10 * time.Minute

// LoginMaxAge 是一个登录会话从开始起最多能开多久：一直有动静（截图轮询）也到点失效。
const LoginMaxAge = 30 * time.Minute

// endTimeout 是运行结束时存回登录态、做标记的期限；这几步不受调用者取消的影响。
const endTimeout = 30 * time.Second

// 功能没开或浏览器不可用时，操作返回的规则错误；运行时取用的函数返回同样的值。
var (
	ErrNoKey          = ops.Rule("未配置商家后台连接密钥")
	ErrBrowserDown    = ops.Rule("浏览器服务未启动")
	ErrNoLoginURL     = ops.Rule("未配置该平台的登录页网址")
	ErrSessionExpired = ops.Rule("登录会话已过期，请重新开始连接")
	ErrLoginPage      = ops.Rule("打不开商家后台登录页，请检查登录页网址和出站白名单") // 只用于打开登录页那一步的导航错误
	ErrBrowserRefused = ops.Rule("浏览器拒绝了这个操作")
	ErrBrowserBusy    = ops.Rule("浏览器服务同时打开的会话太多，请稍后再试")
)

// 运行时取用登录态时，AI 照实转告老板的两种情况。
var (
	ErrNotConnected   = errors.New("商家后台还没有连接，请老板到设置里连接")
	ErrNeedsReconnect = errors.New("商家后台要重新登录，请老板到设置里连接")
)

// Browser 是浏览器服务客户端（browser.Client）用到的那几个方法；测试里用假的替换。
type Browser interface {
	Start(ctx context.Context, session string, mode browser.Mode, storageState json.RawMessage) error
	Open(ctx context.Context, session, url string) (browser.Page, error)
	Read(ctx context.Context, session string) (browser.Content, error)
	Click(ctx context.Context, session string, ref int) (browser.Page, error)
	Back(ctx context.Context, session string) (browser.Page, error)
	Screenshot(ctx context.Context, session string) ([]byte, error)
	ClickAt(ctx context.Context, session string, x, y int) (browser.Page, error)
	Type(ctx context.Context, session, text string) error
	Press(ctx context.Context, session, key string) (browser.Page, error)
	Export(ctx context.Context, session string) (json.RawMessage, error)
	Close(ctx context.Context, session string) error
}

// Config 是 Service 的部署配置；Browser、Cipher 为空表示对应的部分没配置，功能关闭。
type Config struct {
	Browser Browser
	Cipher  *Cipher
	// LoginURLs 是各平台商家后台的登录页网址；没配置的平台不能开始连接。
	LoginURLs map[Platform]string
}

// Service 管门店的平台连接：登录会话、加密存取登录态、给运行时开只读会话。
type Service struct {
	pool *pgxpool.Pool
	cfg  Config
}

// New 造一个 Service；配置不全也能造，缺的部分对应的操作返回规则错误。
func New(pool *pgxpool.Pool, cfg Config) *Service {
	return &Service{pool: pool, cfg: cfg}
}

// disabled 返回功能没开的原因：缺密钥，或没配浏览器服务；开着返回 nil。nil 的 Service 当作什么都没配。
func (s *Service) disabled() error {
	switch {
	case s == nil || s.cfg.Cipher == nil:
		return ErrNoKey
	case s.cfg.Browser == nil:
		return ErrBrowserDown
	}
	return nil
}

func sealAAD(storeID uuid.UUID, platform Platform) string {
	return storeID.String() + "/" + string(platform)
}

func loginSessionName(id uuid.UUID) string { return "login-" + id.String() }

func readSessionName(id uuid.UUID) string { return "read-" + id.String() }

// closeSession 尽力关浏览器里的会话：已经没了、服务不可用都不算错；调用者的 ctx 取消了也要关。
func (s *Service) closeSession(ctx context.Context, name string) {
	if s.cfg.Browser == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = s.cfg.Browser.Close(ctx, name)
}

// browserError 把浏览器服务的错误翻成规则错误；不认识的原样返回（服务端错误，不把服务的说明透给店主）。
func browserError(err error) error {
	var be *browser.Error
	switch {
	case err == nil:
		return nil
	case errors.Is(err, browser.ErrUnavailable):
		return ErrBrowserDown
	case errors.As(err, &be) && be.Status == http.StatusTooManyRequests:
		return ErrBrowserBusy
	case errors.As(err, &be) && (be.Status == http.StatusBadRequest || be.Status == http.StatusConflict):
		return ErrBrowserRefused
	}
	return err
}

// LoginURL 返回平台登录页的配置网址；没配置返回空串。浏览工具用它判断页面是否跳回了登录页。
func (s *Service) LoginURL(p Platform) string {
	if s == nil {
		return ""
	}
	return s.cfg.LoginURLs[p]
}

// ConnectedPlatforms 返回门店已连接（状态为 connected）的平台，按 Platforms 的顺序；功能没开（没密钥或没浏览器）时为空，不报错。
// 浏览工具靠它决定本店这次对话有没有、有哪些浏览工具。
func (s *Service) ConnectedPlatforms(ctx context.Context, tenantID, storeID uuid.UUID) ([]Platform, error) {
	if s.disabled() != nil {
		return nil, nil
	}
	var rows []dbgen.ListPlatformConnectionsRow
	err := db.InTenantReadOnly(ctx, s.pool, tenantID, func(q *dbgen.Queries) error {
		var err error
		rows, err = q.ListPlatformConnections(ctx, storeID)
		return err
	})
	if err != nil {
		return nil, err
	}
	var out []Platform
	for _, p := range Platforms {
		for _, row := range rows {
			if row.Platform == string(p) && row.Status == StatusConnected {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// ReadSession 是运行时开出来的一个只读浏览器会话：装着门店的登录态。用完必须调 End。
type ReadSession struct {
	// ID 是浏览器服务里的会话号，调用 Browser 的方法时用。
	ID string
	// Browser 是浏览器服务客户端；这个会话是只读模式。
	Browser Browser

	service     *Service
	tenantID    uuid.UUID
	storeID     uuid.UUID
	platform    Platform
	connectedAt pgtype.Timestamptz
}

// OpenReadOnly 取门店在平台上的登录态，开一个装着它的只读浏览器会话（#560 的浏览工具用）。
// 没连接返回 ErrNotConnected，要重新连接返回 ErrNeedsReconnect，功能没开返回 ErrNoKey 或 ErrBrowserDown。
func (s *Service) OpenReadOnly(ctx context.Context, tenantID, storeID uuid.UUID, platform Platform) (*ReadSession, error) {
	if err := s.disabled(); err != nil {
		return nil, err
	}
	var row dbgen.GetPlatformConnectionStateRow
	err := db.InTenantReadOnly(ctx, s.pool, tenantID, func(q *dbgen.Queries) error {
		var err error
		row, err = q.GetPlatformConnectionState(ctx, dbgen.GetPlatformConnectionStateParams{StoreID: storeID, Platform: string(platform)})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotConnected
	}
	if err != nil {
		return nil, err
	}
	if row.Status != StatusConnected || row.StorageState == nil {
		return nil, ErrNeedsReconnect
	}
	state, err := s.cfg.Cipher.Open(*row.StorageState, sealAAD(storeID, platform))
	if err != nil {
		// 多半是部署换了密钥：这份登录态再也用不上，标成要重新连接，店主重新登录就恢复。日志不带登录态内容。
		slog.Warn("platform connection state cannot be decrypted, marked needs_reconnect", "store_id", storeID, "platform", platform)
		markErr := db.InTenant(ctx, s.pool, tenantID, func(q *dbgen.Queries) error {
			_, err := q.UpdatePlatformConnectionState(ctx, dbgen.UpdatePlatformConnectionStateParams{Status: "needs_reconnect", StoreID: storeID, Platform: string(platform), ConnectedAt: row.ConnectedAt})
			return err
		})
		if markErr != nil {
			return nil, markErr
		}
		return nil, ErrNeedsReconnect
	}
	name := readSessionName(uuid.New())
	if err := s.cfg.Browser.Start(ctx, name, browser.ModeReadOnly, state); err != nil {
		return nil, browserError(err)
	}
	return &ReadSession{ID: name, Browser: s.cfg.Browser, service: s, tenantID: tenantID, storeID: storeID, platform: platform, connectedAt: row.ConnectedAt}, nil
}

// End 结束只读会话并关掉浏览器里的会话。loginExpired 为真（调用者看到页面跳回了登录页）时，把连接标成要重新连接并清掉登录态；
// 否则导出刷新后的登录态，加密存回，并把最后可用时间记为 now。期间门店已断开或重新连接了，就什么都不改。
func (r *ReadSession) End(ctx context.Context, now time.Time, loginExpired bool) error {
	s := r.service
	defer s.closeSession(ctx, r.ID)
	// 调用者的 ctx 取消了（比如 AI 回合被中止）也要把登录态存回、把标记做完。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTimeout)
	defer cancel()
	if loginExpired {
		return db.InTenant(ctx, s.pool, r.tenantID, func(q *dbgen.Queries) error {
			_, err := q.UpdatePlatformConnectionState(ctx, dbgen.UpdatePlatformConnectionStateParams{Status: "needs_reconnect", StoreID: r.storeID, Platform: string(r.platform), ConnectedAt: r.connectedAt})
			return err
		})
	}
	state, err := s.cfg.Browser.Export(ctx, r.ID)
	if err != nil {
		return browserError(err)
	}
	sealed, err := s.cfg.Cipher.Seal(state, sealAAD(r.storeID, r.platform))
	if err != nil {
		return err
	}
	return db.InTenant(ctx, s.pool, r.tenantID, func(q *dbgen.Queries) error {
		_, err := q.UpdatePlatformConnectionState(ctx, dbgen.UpdatePlatformConnectionStateParams{
			Status: "connected", StorageState: &sealed, LastOkAt: db.Timestamptz(now), StoreID: r.storeID, Platform: string(r.platform), ConnectedAt: r.connectedAt,
		})
		return err
	})
}
