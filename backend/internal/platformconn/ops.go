package platformconn

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/browser"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// PlatformInput 是按平台操作的参数。
type PlatformInput struct {
	Platform Platform `json:"platform" enum:"meituan,dianping" doc:"平台：meituan 美团，dianping 大众点评"`
}

// SessionInput 是按登录会话操作的参数。
type SessionInput struct {
	SessionID uuid.UUID `json:"session_id" doc:"开始连接时返回的登录会话号；只有发起它的员工在发起它的门店能用"`
}

// ClickInput 是 click_platform_login 的参数：坐标是截图上的像素位置。
// 上限是浏览器视口减一（browser.ViewportWidth x browser.ViewportHeight，1280x800）；标签里只能写字面值，测试守着两边一致。
type ClickInput struct {
	SessionID uuid.UUID `json:"session_id"`
	X         int       `json:"x" minimum:"0" maximum:"1279" doc:"截图上的横坐标（像素）"`
	Y         int       `json:"y" minimum:"0" maximum:"799" doc:"截图上的纵坐标（像素）"`
}

// TypeInput 是 type_platform_login 的参数。
type TypeInput struct {
	SessionID uuid.UUID `json:"session_id"`
	Text      string    `json:"text" minLength:"1" maxLength:"200" doc:"打到当前输入框里的文字，例如短信验证码"`
}

// PressInput 是 press_platform_login 的参数。
type PressInput struct {
	SessionID uuid.UUID `json:"session_id"`
	Key       string    `json:"key" minLength:"1" maxLength:"30" pattern:"^[A-Za-z0-9+]{1,30}$" doc:"按键名，例如 Enter、Tab、Backspace"`
}

// ListConnectionsInput 是 list_platform_connections 的参数（无）。
type ListConnectionsInput struct{}

// LoginSession 是一个刚开出来的登录会话。
type LoginSession struct {
	SessionID uuid.UUID `json:"session_id"`
	Platform  Platform  `json:"platform"`
	URL       string    `json:"url" doc:"浏览器当前所在的网址"`
	Title     string    `json:"title" doc:"浏览器当前页面的标题"`
}

// LoginPage 是点击、按键之后浏览器所在的页面。
type LoginPage struct {
	URL   string `json:"url"`
	Title string `json:"title"`
}

// LoginScreenshot 是登录会话当前视口的截图。
type LoginScreenshot struct {
	PNG []byte `json:"png" doc:"PNG 图片（JSON 里是 base64）"`
}

// TypeAck 是没有别的内容要返回的成功。
type TypeAck struct {
	OK bool `json:"ok"`
}

// PlatformConnection 是门店在一个平台上的连接状态；不含登录态。
type PlatformConnection struct {
	Platform    Platform   `json:"platform"`
	Label       string     `json:"label" doc:"平台中文名"`
	Status      string     `json:"status" enum:"connected,needs_reconnect,not_connected" doc:"已连接、要重新连接、未连接"`
	ConnectedAt *time.Time `json:"connected_at,omitempty" doc:"最近一次连接成功的时间"`
	LastOKAt    *time.Time `json:"last_ok_at,omitempty" doc:"登录态最后一次确认可用的时间"`
}

// PlatformConnections 是本店各平台的连接状态。
type PlatformConnections struct {
	Enabled        bool                 `json:"enabled" doc:"功能是否可用：没配置加密密钥或浏览器服务时为 false"`
	DisabledReason string               `json:"disabled_reason,omitempty" doc:"不可用的原因，可直接显示"`
	Platforms      []PlatformConnection `json:"platforms"`
}

// Register 声明连接商家后台的操作：都要 platform.browse，都不向 AI 开放。s 为 nil 当作功能没配置。
func Register(r *ops.Registry, s *Service) {
	if s == nil {
		s = New(nil, Config{})
	}
	ops.Register(r, ops.Operation[ListConnectionsInput, PlatformConnections]{
		Name: "list_platform_connections", Summary: "查看本店各平台商家后台的连接状态", Kind: ops.Read, Permission: perm.PlatformBrowse, AI: ops.AINone, Phased: true,
		Handle: s.list,
	})
	ops.Register(r, ops.Operation[PlatformInput, LoginSession]{
		Name: "start_platform_login", Summary: "开始连接商家后台：开一个远程登录会话，打开该平台的登录页", Kind: ops.Write, Permission: perm.PlatformBrowse, AI: ops.AINone, Phased: true,
		Handle: s.start,
	})
	ops.Register(r, ops.Operation[SessionInput, LoginScreenshot]{
		Name: "screenshot_platform_login", Summary: "取登录会话当前的截图", Kind: ops.Write, Permission: perm.PlatformBrowse, AI: ops.AINone, Phased: true,
		Handle: func(ctx context.Context, env ops.Env, in *SessionInput) (*LoginScreenshot, error) {
			var out *LoginScreenshot
			err := s.withSession(ctx, env, in.SessionID, func(name string) error {
				png, err := s.cfg.Browser.Screenshot(ctx, name)
				out = &LoginScreenshot{PNG: png}
				return err
			})
			return out, err
		},
	})
	ops.Register(r, ops.Operation[ClickInput, LoginPage]{
		Name: "click_platform_login", Summary: "在登录会话的截图上点一个位置", Kind: ops.Write, Permission: perm.PlatformBrowse, AI: ops.AINone, Phased: true,
		Handle: func(ctx context.Context, env ops.Env, in *ClickInput) (*LoginPage, error) {
			return s.page(ctx, env, in.SessionID, func(name string) (browser.Page, error) {
				return s.cfg.Browser.ClickAt(ctx, name, in.X, in.Y)
			})
		},
	})
	ops.Register(r, ops.Operation[TypeInput, TypeAck]{
		Name: "type_platform_login", Summary: "向登录会话当前的输入框打字", Kind: ops.Write, Permission: perm.PlatformBrowse, AI: ops.AINone, Phased: true,
		Handle: func(ctx context.Context, env ops.Env, in *TypeInput) (*TypeAck, error) {
			err := s.withSession(ctx, env, in.SessionID, func(name string) error {
				return s.cfg.Browser.Type(ctx, name, in.Text)
			})
			if err != nil {
				return nil, err
			}
			return &TypeAck{OK: true}, nil
		},
	})
	ops.Register(r, ops.Operation[PressInput, LoginPage]{
		Name: "press_platform_login", Summary: "在登录会话里按一个键", Kind: ops.Write, Permission: perm.PlatformBrowse, AI: ops.AINone, Phased: true,
		Handle: func(ctx context.Context, env ops.Env, in *PressInput) (*LoginPage, error) {
			return s.page(ctx, env, in.SessionID, func(name string) (browser.Page, error) {
				return s.cfg.Browser.Press(ctx, name, in.Key)
			})
		},
	})
	ops.Register(r, ops.Operation[SessionInput, PlatformConnection]{
		Name: "finish_platform_login", Summary: "完成连接：把登录会话里的登录态加密保存，关掉会话", Kind: ops.Write, Permission: perm.PlatformBrowse, AI: ops.AINone, Phased: true,
		Handle: s.finish,
	})
	ops.Register(r, ops.Operation[PlatformInput, PlatformConnection]{
		Name: "disconnect_platform", Summary: "断开连接：删除已保存的登录态", Kind: ops.Write, Permission: perm.PlatformBrowse, AI: ops.AINone, Phased: true,
		Handle: s.disconnect,
	})
}

func connectionView(platform string, status string, connectedAt, lastOK pgtype.Timestamptz) PlatformConnection {
	p := Platform(platform)
	out := PlatformConnection{Platform: p, Label: p.Label(), Status: status}
	if connectedAt.Valid {
		out.ConnectedAt = &connectedAt.Time
	}
	if lastOK.Valid {
		out.LastOKAt = &lastOK.Time
	}
	return out
}

func (s *Service) list(ctx context.Context, env ops.Env, _ *ListConnectionsInput) (*PlatformConnections, error) {
	// 页面打开必调这里：顺手清掉本店过期的登录会话（闲置或开太久），关掉浏览器里的那一份。
	var rows []dbgen.ListPlatformConnectionsRow
	var expired []uuid.UUID
	err := env.Transact(ctx, func(q *dbgen.Queries) error {
		var err error
		if expired, err = q.DeletePlatformLoginSessions(ctx, expiredSessions(env.Caller.StoreID, env.Now)); err != nil {
			return err
		}
		rows, err = q.ListPlatformConnections(ctx, env.Caller.StoreID)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.closeAll(ctx, expired)
	byPlatform := map[Platform]PlatformConnection{}
	for _, row := range rows {
		byPlatform[Platform(row.Platform)] = connectionView(row.Platform, row.Status, row.ConnectedAt, row.LastOkAt)
	}
	out := &PlatformConnections{Platforms: make([]PlatformConnection, 0, len(Platforms))}
	if err := s.disabled(); err != nil {
		out.DisabledReason = err.Error()
	} else {
		out.Enabled = true
	}
	for _, p := range Platforms {
		c, ok := byPlatform[p]
		if !ok {
			c = PlatformConnection{Platform: p, Label: p.Label(), Status: StatusNotConnected}
		}
		out.Platforms = append(out.Platforms, c)
	}
	return out, nil
}

// expiredSessions 是清理本店过期登录会话的参数：闲置超过 LoginIdle，或开始超过 LoginMaxAge。
func expiredSessions(storeID uuid.UUID, now time.Time) dbgen.DeletePlatformLoginSessionsParams {
	return dbgen.DeletePlatformLoginSessionsParams{StoreID: storeID, Cutoff: db.Timestamptz(now.Add(-LoginIdle)), CreatedCutoff: db.Timestamptz(now.Add(-LoginMaxAge))}
}

// closeAll 关掉一批登录会话在浏览器里的那一份。
func (s *Service) closeAll(ctx context.Context, ids []uuid.UUID) {
	for _, id := range ids {
		s.closeSession(ctx, loginSessionName(id))
	}
}

func (s *Service) start(ctx context.Context, env ops.Env, in *PlatformInput) (*LoginSession, error) {
	if err := s.disabled(); err != nil {
		return nil, err
	}
	loginURL := s.cfg.LoginURLs[in.Platform]
	if loginURL == "" {
		return nil, ErrNoLoginURL
	}
	// 同一门店同一平台的开始连接排队：在同一个事务里清掉过期的和同一平台旧的会话，并登记新会话，
	// 所以同一平台最后只剩最新的一行。浏览器里的会话在事务之后开，失败再把登记撤掉。
	id := uuid.New()
	name := loginSessionName(id)
	var stale []uuid.UUID
	err := env.Transact(ctx, func(q *dbgen.Queries) error {
		if err := q.LockPlatformLogin(ctx, dbgen.LockPlatformLoginParams{StoreID: env.Caller.StoreID, Platform: string(in.Platform)}); err != nil {
			return err
		}
		expired, err := q.DeletePlatformLoginSessions(ctx, expiredSessions(env.Caller.StoreID, env.Now))
		if err != nil {
			return err
		}
		same, err := q.DeletePlatformLoginSessions(ctx, dbgen.DeletePlatformLoginSessionsParams{StoreID: env.Caller.StoreID, Platform: new(string(in.Platform))})
		if err != nil {
			return err
		}
		stale = append(expired, same...)
		return q.InsertPlatformLoginSession(ctx, dbgen.InsertPlatformLoginSessionParams{
			TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, ID: id, Platform: string(in.Platform), StaffID: env.Caller.StaffID, Now: db.Timestamptz(env.Now),
		})
	})
	if err != nil {
		return nil, err
	}
	s.closeAll(ctx, stale)

	page, err := s.openLogin(ctx, name, loginURL)
	if err == nil {
		// 开浏览器期间，会话被别的开始连接或断开清掉了：关掉刚开的，这次作废。
		err = env.Transact(ctx, func(q *dbgen.Queries) error {
			_, err := q.GetPlatformLoginSession(ctx, dbgen.GetPlatformLoginSessionParams{StoreID: env.Caller.StoreID, ID: id})
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrSessionExpired
			}
			return err
		})
	}
	if err != nil {
		s.closeSession(ctx, name)
		_ = env.Transact(context.WithoutCancel(ctx), func(q *dbgen.Queries) error {
			_, err := q.DeletePlatformLoginSessions(ctx, dbgen.DeletePlatformLoginSessionsParams{StoreID: env.Caller.StoreID, ID: &id})
			return err
		})
		return nil, err
	}
	return &LoginSession{SessionID: id, Platform: in.Platform, URL: page.URL, Title: page.Title}, nil
}

// openLogin 在浏览器里开登录会话并打开登录页。ErrLoginPage 只用于打开登录页这一步的导航错误。
func (s *Service) openLogin(ctx context.Context, name, loginURL string) (browser.Page, error) {
	if err := s.cfg.Browser.Start(ctx, name, browser.ModeLogin, nil); err != nil {
		return browser.Page{}, browserError(err)
	}
	page, err := s.cfg.Browser.Open(ctx, name, loginURL)
	if err == nil {
		return page, nil
	}
	var be *browser.Error
	if errors.As(err, &be) && be.Status != http.StatusTooManyRequests && be.Status != http.StatusConflict {
		return browser.Page{}, ErrLoginPage
	}
	return browser.Page{}, browserError(err)
}

// useSession 找出登录会话并确认它属于调用者的门店和本人、没有闲置超时也没开过头，随后把它的最后动静时间记为现在；返回它的平台。
// 本店别的闲置超时的会话顺手清掉。会话号不存在、属于别的门店或别的员工都是 ErrNotFound，不透露它是否存在。
func (s *Service) useSession(ctx context.Context, env ops.Env, id uuid.UUID) (Platform, error) {
	var platform Platform
	var expired bool
	var idle []uuid.UUID
	err := env.Transact(ctx, func(q *dbgen.Queries) error {
		row, err := q.GetPlatformLoginSession(ctx, dbgen.GetPlatformLoginSessionParams{StoreID: env.Caller.StoreID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return ops.ErrNotFound
		}
		if err != nil {
			return err
		}
		if row.StaffID != env.Caller.StaffID {
			return ops.ErrNotFound
		}
		expired = !row.LastActiveAt.Time.After(env.Now.Add(-LoginIdle)) || !row.CreatedAt.Time.After(env.Now.Add(-LoginMaxAge))
		if idle, err = q.DeletePlatformLoginSessions(ctx, expiredSessions(env.Caller.StoreID, env.Now)); err != nil {
			return err
		}
		if expired {
			return nil
		}
		platform = Platform(row.Platform)
		return q.TouchPlatformLoginSession(ctx, dbgen.TouchPlatformLoginSessionParams{StoreID: env.Caller.StoreID, ID: id, Now: db.Timestamptz(env.Now)})
	})
	if err != nil {
		return "", err
	}
	s.closeAll(ctx, idle)
	if expired {
		return "", ErrSessionExpired
	}
	return platform, nil
}

// withSession 先过 useSession 的检查，再对浏览器里的会话做一件事。浏览器里的会话已经没了（浏览器服务重启或自己闲置关了），
// 就把本地的记录也删掉，返回会话过期。
func (s *Service) withSession(ctx context.Context, env ops.Env, id uuid.UUID, do func(name string) error) error {
	if err := s.disabled(); err != nil {
		return err
	}
	if _, err := s.useSession(ctx, env, id); err != nil {
		return err
	}
	err := do(loginSessionName(id))
	var be *browser.Error
	if errors.As(err, &be) && be.Status == 404 {
		if derr := env.Transact(ctx, func(q *dbgen.Queries) error {
			_, err := q.DeletePlatformLoginSessions(ctx, dbgen.DeletePlatformLoginSessionsParams{StoreID: env.Caller.StoreID, ID: &id})
			return err
		}); derr != nil {
			return derr
		}
		return ErrSessionExpired
	}
	return browserError(err)
}

func (s *Service) page(ctx context.Context, env ops.Env, id uuid.UUID, do func(name string) (browser.Page, error)) (*LoginPage, error) {
	var out LoginPage
	err := s.withSession(ctx, env, id, func(name string) error {
		p, err := do(name)
		out = LoginPage{URL: p.URL, Title: p.Title}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Service) finish(ctx context.Context, env ops.Env, in *SessionInput) (*PlatformConnection, error) {
	if err := s.disabled(); err != nil {
		return nil, err
	}
	platform, err := s.useSession(ctx, env, in.SessionID)
	if err != nil {
		return nil, err
	}
	name := loginSessionName(in.SessionID)
	state, err := s.cfg.Browser.Export(ctx, name)
	var be *browser.Error
	if errors.As(err, &be) && be.Status == 404 {
		return nil, ErrSessionExpired
	}
	if err != nil {
		return nil, browserError(err)
	}
	sealed, err := s.cfg.Cipher.Seal(state, sealAAD(env.Caller.StoreID, platform))
	if err != nil {
		return nil, err
	}
	var out PlatformConnection
	err = env.Transact(ctx, func(q *dbgen.Queries) error {
		// 会话在导出期间被别的请求结束或替换了：这次保存作废。
		deleted, err := q.DeletePlatformLoginSessions(ctx, dbgen.DeletePlatformLoginSessionsParams{StoreID: env.Caller.StoreID, ID: &in.SessionID})
		if err != nil {
			return err
		}
		if len(deleted) == 0 {
			return ErrSessionExpired
		}
		row, err := q.UpsertPlatformConnection(ctx, dbgen.UpsertPlatformConnectionParams{
			TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, Platform: string(platform), StorageState: &sealed, Now: db.Timestamptz(env.Now),
		})
		out = connectionView(row.Platform, row.Status, row.ConnectedAt, row.LastOkAt)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.closeSession(ctx, name)
	return &out, nil
}

// disconnect 不要密钥和浏览器：删登录态不需要它们，密钥丢了、功能关了以后，店主仍然能清掉库里留下的登录态。
func (s *Service) disconnect(ctx context.Context, env ops.Env, in *PlatformInput) (*PlatformConnection, error) {
	var stale []uuid.UUID
	err := env.Transact(ctx, func(q *dbgen.Queries) error {
		if _, err := q.DeletePlatformConnection(ctx, dbgen.DeletePlatformConnectionParams{StoreID: env.Caller.StoreID, Platform: string(in.Platform)}); err != nil {
			return err
		}
		var err error
		stale, err = q.DeletePlatformLoginSessions(ctx, dbgen.DeletePlatformLoginSessionsParams{StoreID: env.Caller.StoreID, Platform: new(string(in.Platform))})
		return err
	})
	if err != nil {
		return nil, err
	}
	s.closeAll(ctx, stale)
	return &PlatformConnection{Platform: in.Platform, Label: in.Platform.Label(), Status: StatusNotConnected}, nil
}
