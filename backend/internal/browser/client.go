// Package browser 是 AI 浏览器服务（cmd/browser，ADR-0017）的后端客户端：经 unix socket 调它那几个窄接口。
// 这一层只管说话，不做限额、打码和外发检查（那些在调用它的工具里）；应答不被信任，体量收到上限内。
package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// Mode 是会话模式：只读模式只能浏览，登录模式额外能截图、点坐标、打字、按键，也不拦请求。
type Mode string

// 会话的两种模式。
const (
	ModeReadOnly Mode = "readonly"
	ModeLogin    Mode = "login"
)

// 登录模式截图和点坐标用的视口大小，和 cmd/browser/server.js 里的 VIEWPORT（1280x800）一致；改一处要改另一处。
const (
	ViewportWidth  = 1280
	ViewportHeight = 800
)

// CallTimeout 是调用者没给期限时一次调用最长等多久。
const CallTimeout = 60 * time.Second

// maxResponseBytes 是应答体的上限：页面文字服务端最多 20 万字，截图一张 PNG，storageState 一份 cookie。
const maxResponseBytes = 16 << 20

// ErrRefused 表示服务拒绝了这次操作：只读模式点了名字含写操作字样的元素，或在只读模式下用了登录模式才有的接口。
var ErrRefused = errors.New("浏览器拒绝了这次操作")

// ErrUnavailable 表示连不上服务或它没有正常应答。
var ErrUnavailable = errors.New("浏览器服务不可用")

// Error 是服务回的业务错误（状态码和它的说明）：会话不存在、编号失效、网址打不开等；403 另有 ErrRefused。
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("浏览器服务应答 %d：%s", e.Status, e.Message)
}

// Is 让 403 满足 errors.Is(err, ErrRefused)。
func (e *Error) Is(target error) bool {
	return target == ErrRefused && e.Status == http.StatusForbidden
}

// Page 是打开、点击、后退之后所在的页面。
type Page struct {
	URL   string `json:"url"`
	Title string `json:"title"`
}

// Ref 是页面上一个可点元素：Ref 是它在最近一次 Read 里的编号。
type Ref struct {
	Ref  int    `json:"ref"`
	Role string `json:"role"`
	Name string `json:"name"`
	Href string `json:"href,omitempty"`
}

// Content 是 Read 的结果：页面可读文字和可点元素。
type Content struct {
	Page
	Text string `json:"text"`
	Refs []Ref  `json:"refs"`
}

// Client 是浏览器服务的客户端，经 unix socket 说话；零值不可用，用 NewClient。
type Client struct {
	http *http.Client
}

// NewClient 建一个连 socketPath 上的浏览器服务的客户端。
func NewClient(socketPath string) *Client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return &Client{http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		DisableKeepAlives: true,
	}}}
}

// Start 开一个会话（一个浏览器上下文）；storageState 非空时装进它（登录态）。
func (c *Client) Start(ctx context.Context, session string, mode Mode, storageState json.RawMessage) error {
	return c.call(ctx, "start", map[string]any{"session": session, "mode": mode, "storageState": storageState}, nil)
}

// Open 打开一个 http 或 https 网址。
func (c *Client) Open(ctx context.Context, session, url string) (Page, error) {
	var p Page
	err := c.call(ctx, "open", map[string]any{"session": session, "url": url}, &p)
	return p, err
}

// Read 读当前页面：可读文字和可点元素编号。
func (c *Client) Read(ctx context.Context, session string) (Content, error) {
	var out Content
	err := c.call(ctx, "read", map[string]any{"session": session}, &out)
	return out, err
}

// Click 点最近一次 Read 里编号为 ref 的元素。只读模式下名字含写操作字样的会被拒绝（ErrRefused）。
func (c *Client) Click(ctx context.Context, session string, ref int) (Page, error) {
	var p Page
	err := c.call(ctx, "click", map[string]any{"session": session, "ref": ref}, &p)
	return p, err
}

// Back 后退一页。
func (c *Client) Back(ctx context.Context, session string) (Page, error) {
	var p Page
	err := c.call(ctx, "back", map[string]any{"session": session}, &p)
	return p, err
}

// Screenshot 截当前视口的 PNG（仅登录模式）。
func (c *Client) Screenshot(ctx context.Context, session string) ([]byte, error) {
	return c.raw(ctx, "screenshot", map[string]any{"session": session})
}

// ClickAt 点视口里的坐标（仅登录模式）。
func (c *Client) ClickAt(ctx context.Context, session string, x, y int) (Page, error) {
	var p Page
	err := c.call(ctx, "click_at", map[string]any{"session": session, "x": x, "y": y}, &p)
	return p, err
}

// Type 向当前焦点打字（仅登录模式）。
func (c *Client) Type(ctx context.Context, session, text string) error {
	return c.call(ctx, "type", map[string]any{"session": session, "text": text}, nil)
}

// Press 按一个键，如 Enter（仅登录模式）。
func (c *Client) Press(ctx context.Context, session, key string) (Page, error) {
	var p Page
	err := c.call(ctx, "press", map[string]any{"session": session, "key": key}, &p)
	return p, err
}

// Export 导出会话的 storageState（cookie 和 localStorage），原样交给调用者去加密保存。
func (c *Client) Export(ctx context.Context, session string) (json.RawMessage, error) {
	var out struct {
		StorageState json.RawMessage `json:"storageState"`
	}
	err := c.call(ctx, "export", map[string]any{"session": session}, &out)
	return out.StorageState, err
}

// Close 关会话。
func (c *Client) Close(ctx context.Context, session string) error {
	return c.call(ctx, "close", map[string]any{"session": session}, nil)
}

func (c *Client) call(ctx context.Context, endpoint string, body map[string]any, out any) error {
	raw, err := c.raw(ctx, endpoint, body)
	if err != nil || out == nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%w：应答不是合法 JSON：%v", ErrUnavailable, err)
	}
	return nil
}

func (c *Client) raw(ctx context.Context, endpoint string, body map[string]any) ([]byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("编码请求: %w", err)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, CallTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://browser/"+endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("建请求: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w：%v", ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w：读应答: %v", ErrUnavailable, err)
	}
	if len(raw) > maxResponseBytes {
		return nil, fmt.Errorf("%w：应答超过 %d 字节", ErrUnavailable, maxResponseBytes)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &e) != nil || e.Error == "" {
			return nil, fmt.Errorf("%w：状态 %d", ErrUnavailable, resp.StatusCode)
		}
		return nil, &Error{Status: resp.StatusCode, Message: e.Error}
	}
	return raw, nil
}
