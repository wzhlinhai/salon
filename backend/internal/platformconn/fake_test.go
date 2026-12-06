package platformconn_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/wzhlinhai/salon/backend/internal/browser"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
)

var _ platformconn.Browser = (*fakeBrowser)(nil)

// fakeSession 是假浏览器里的一个会话：只记模式、当前网址、输入的文字和 cookie 值。
type fakeSession struct {
	mode   browser.Mode
	url    string
	typed  string
	cookie string
}

// fakeBrowser 模拟浏览器服务：登录模式下输入文字再按 Enter 就「登录」（cookie 是 ok-<输入>），导出的 storageState 里带这个 cookie，装进新会话后保留。
type fakeBrowser struct {
	mu       sync.Mutex
	sessions map[string]*fakeSession
	started  []string
	down     bool
	startErr error
	openErr  error
	// actionErr 非空时，点击和按键返回它。
	actionErr error
	// onExport 在导出登录态时（不持锁）被调用，用来模拟导出期间别的请求插进来。
	onExport func()
}

func newFakeBrowser() *fakeBrowser { return &fakeBrowser{sessions: map[string]*fakeSession{}} }

func (f *fakeBrowser) lookup(name string) (*fakeSession, error) {
	if f.down {
		return nil, browser.ErrUnavailable
	}
	s, ok := f.sessions[name]
	if !ok {
		return nil, &browser.Error{Status: http.StatusNotFound, Message: "no such session"}
	}
	return s, nil
}

func (f *fakeBrowser) loginOnly(name string) (*fakeSession, error) {
	s, err := f.lookup(name)
	if err == nil && s.mode != browser.ModeLogin {
		return nil, &browser.Error{Status: http.StatusForbidden, Message: "only allowed in login mode"}
	}
	return s, err
}

func (f *fakeBrowser) Start(_ context.Context, name string, mode browser.Mode, state json.RawMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return browser.ErrUnavailable
	}
	if f.startErr != nil {
		return f.startErr
	}
	s := &fakeSession{mode: mode}
	if len(state) > 0 {
		var parsed struct {
			Cookies []struct{ Value string }
		}
		if err := json.Unmarshal(state, &parsed); err != nil {
			return &browser.Error{Status: http.StatusBadRequest, Message: "invalid storageState"}
		}
		if len(parsed.Cookies) > 0 {
			s.cookie = parsed.Cookies[0].Value
		}
	}
	f.sessions[name] = s
	f.started = append(f.started, name)
	return nil
}

func (f *fakeBrowser) Open(_ context.Context, name, url string) (browser.Page, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.lookup(name)
	if err != nil {
		return browser.Page{}, err
	}
	if f.openErr != nil {
		return browser.Page{}, f.openErr
	}
	s.url = url
	return browser.Page{URL: url, Title: "商家登录"}, nil
}

func (f *fakeBrowser) Read(_ context.Context, name string) (browser.Content, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.lookup(name)
	if err != nil {
		return browser.Content{}, err
	}
	text := "未登录"
	if s.cookie != "" {
		text = "已登录：" + s.cookie
	}
	return browser.Content{Page: browser.Page{URL: s.url, Title: "我的"}, Text: text}, nil
}

func (f *fakeBrowser) Click(context.Context, string, int) (browser.Page, error) {
	return browser.Page{}, fmt.Errorf("not used")
}

func (f *fakeBrowser) Back(context.Context, string) (browser.Page, error) {
	return browser.Page{}, fmt.Errorf("not used")
}

func (f *fakeBrowser) Screenshot(_ context.Context, name string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.loginOnly(name); err != nil {
		return nil, err
	}
	return []byte("\x89PNG fake screenshot of " + name), nil
}

func (f *fakeBrowser) ClickAt(_ context.Context, name string, x, y int) (browser.Page, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.loginOnly(name)
	if err != nil {
		return browser.Page{}, err
	}
	if f.actionErr != nil {
		return browser.Page{}, f.actionErr
	}
	return browser.Page{URL: fmt.Sprintf("%s#%d,%d", s.url, x, y), Title: "商家登录"}, nil
}

func (f *fakeBrowser) Type(_ context.Context, name, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.loginOnly(name)
	if err != nil {
		return err
	}
	s.typed += text
	return nil
}

func (f *fakeBrowser) Press(_ context.Context, name, key string) (browser.Page, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.loginOnly(name)
	if err != nil {
		return browser.Page{}, err
	}
	if f.actionErr != nil {
		return browser.Page{}, f.actionErr
	}
	if key == "Enter" && s.typed != "" {
		s.cookie = "ok-" + s.typed
	}
	return browser.Page{URL: s.url, Title: "我的"}, nil
}

func (f *fakeBrowser) Export(_ context.Context, name string) (json.RawMessage, error) {
	if f.onExport != nil {
		f.onExport()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.lookup(name)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(fmt.Sprintf(`{"cookies":[{"name":"sid","value":%q,"domain":"merchant.test"}],"origins":[]}`, s.cookie)), nil
}

func (f *fakeBrowser) Close(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.lookup(name); err != nil {
		return err
	}
	delete(f.sessions, name)
	return nil
}

// open 返回现在开着的会话名，按字典序。
func (f *fakeBrowser) open() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for name := range f.sessions {
		names = append(names, name)
	}
	return names
}

// session 返回会话，没有就返回 nil。
func (f *fakeBrowser) session(name string) *fakeSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions[name]
}

// setCookie 模拟页面在会话里刷新了 cookie。
func (f *fakeBrowser) setCookie(name, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[name].cookie = value
}
