package platformconn

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/browser"
)

// BrowserSocketEnv 是浏览器服务（cmd/browser）的 unix socket 路径；没设置时连接商家后台的功能关闭。
const BrowserSocketEnv = "BROWSER_SOCKET"

// LoginURLEnv 返回某个平台登录页网址的环境变量名：PLATFORM_LOGIN_URL_MEITUAN、PLATFORM_LOGIN_URL_DIANPING。没设置的平台不能开始连接。
func LoginURLEnv(p Platform) string { return "PLATFORM_LOGIN_URL_" + strings.ToUpper(string(p)) }

// FromEnv 按环境变量造 Service：BROWSER_SOCKET、PLATFORM_CONN_KEY、各平台的 PLATFORM_LOGIN_URL_*。
// 都没设置也能造（功能关闭）；密钥格式不对、登录页网址不是 http 或 https 返回错误，服务启动时就停。
func FromEnv(getenv func(string) string, pool *pgxpool.Pool) (*Service, error) {
	var cfg Config
	if socket := strings.TrimSpace(getenv(BrowserSocketEnv)); socket != "" {
		cfg.Browser = browser.NewClient(socket)
	}
	var err error
	if cfg.Cipher, err = CipherFromEnv(getenv); err != nil {
		return nil, err
	}
	cfg.LoginURLs = map[Platform]string{}
	for _, p := range Platforms {
		raw := strings.TrimSpace(getenv(LoginURLEnv(p)))
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("%s 要是 http 或 https 网址", LoginURLEnv(p))
		}
		cfg.LoginURLs[p] = raw
	}
	return New(pool, cfg), nil
}
