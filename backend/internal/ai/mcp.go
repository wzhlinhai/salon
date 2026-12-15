package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wzhlinhai/salon/backend/internal/ai/mcpfp"
)

const (
	// MCPServersEnv 是 MCP 服务部署配置（JSON 数组）的环境变量名；没设就完全没有 MCP。
	MCPServersEnv = "AI_MCP_SERVERS"
	// MCPToolPrefix 是外部工具名的前缀，完整名字是 mcp__<服务>__<工具>。
	MCPToolPrefix = "mcp__"
	// MCPListTimeout 是向一个 MCP 服务取工具列表的超时（含连接）。
	MCPListTimeout = 3 * time.Second
	// MCPCallTimeout 是一次外部工具调用的超时（含连接）。
	MCPCallTimeout = 15 * time.Second
	// MCPListCacheTTL 是成功取到的工具列表在进程内缓存的时间。
	MCPListCacheTTL = 10 * time.Minute
	// mcpCloseWait 是关会话最多等多久：SDK 的 Close 会向服务发 DELETE，服务卡住时不能拖住这次运行。
	mcpCloseWait = time.Second
	// MCPMaxResultBytes 是一条外部工具结果文字的上限，超出的截断并注明。
	MCPMaxResultBytes = 1 << 20
	// mcpMaxBodyBytes 是读一个 HTTP 响应体的上限。
	mcpMaxBodyBytes = 8 << 20
	// mcpMaxUnlistedWarnings 是一次取列表时，名单外或指纹变了的工具最多各记几条 warn。
	mcpMaxUnlistedWarnings = 5
)

var (
	mcpServerName = regexp.MustCompile(`^[a-z0-9_]+$`)
	// mcpToolName 限制在模型接口允许的函数名字符内。
	mcpToolName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	// mcpHeaderName 是 HTTP 头名（token）允许的字符。
	mcpHeaderName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
)

// maxMCPToolFullName 是完整外部工具名的字数上限，同模型接口对函数名的限制。
const maxMCPToolFullName = 64

// mcpRunKinds 是配置里 run_kinds 允许的写法和对应的运行种类。
var mcpRunKinds = map[string]string{"chat": RunKindChat, "employee": RunKindStaff, "store": RunKindStore}

// mcpServer 是一个 MCP 服务的部署配置。
type mcpServer struct {
	Name     string            `json:"name"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers"`
	RunKinds []string          `json:"run_kinds"`
	Tools    []struct {
		Name        string `json:"name"`
		Fingerprint string `json:"fingerprint"`
	} `json:"tools"`

	// runs 是 RunKinds 换成运行种类后的样子；allowed 是工具名单：工具名到指纹。
	runs    []string
	allowed map[string]string
	client  *http.Client
}

// MCP 是 MCP 服务的部署配置和连接：只支持 Streamable HTTP，每次列工具和调工具各开一个会话，用完即关。
// nil 表示没有配置 MCP，它的方法都可以直接调用。
type MCP struct {
	servers []*mcpServer
	// now、listTimeout、callTimeout 默认取上面的常量，测试里替换。
	now         func() time.Time
	listTimeout time.Duration
	callTimeout time.Duration

	mu    sync.Mutex
	cache map[string]mcpCacheEntry
}

// mcpTool 是一个通过了工具名单的外部工具。
type mcpTool struct {
	server      *mcpServer
	remote      string
	name        string
	description string
	schema      map[string]any
}

type mcpCacheEntry struct {
	tools []mcpTool
	at    time.Time
}

// MCPFromEnv 读 AI_MCP_SERVERS 构造 MCP 配置；没设返回 nil。配置格式错误时报错并说清哪一项，错误里没有 headers 的值。
func MCPFromEnv() (*MCP, error) {
	return ParseMCP(os.Getenv(MCPServersEnv))
}

// ParseMCP 解析 MCP 服务的部署配置（JSON 数组）；空串返回 nil。错误信息只写位置和原因，不带 headers 的值。
func ParseMCP(raw string) (*MCP, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var servers []*mcpServer
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&servers); err != nil {
		return nil, mcpDecodeError(err)
	}
	if decoder.More() {
		return nil, fmt.Errorf("%s 后面有多余内容", MCPServersEnv)
	}
	names := map[string]bool{}
	fullNames := map[string]bool{}
	for i, s := range servers {
		if s == nil {
			return nil, fmt.Errorf("%s 第 %d 项不能是 null", MCPServersEnv, i+1)
		}
		if err := s.validate(); err != nil {
			return nil, fmt.Errorf("%s 第 %d 项（%q）：%w", MCPServersEnv, i+1, s.Name, err)
		}
		if names[s.Name] {
			return nil, fmt.Errorf("%s 第 %d 项：服务名 %q 重复", MCPServersEnv, i+1, s.Name)
		}
		names[s.Name] = true
		for tool := range s.allowed {
			full := mcpFullName(s.Name, tool)
			if fullNames[full] {
				return nil, fmt.Errorf("%s 第 %d 项：外部工具名 %q 重复", MCPServersEnv, i+1, full)
			}
			fullNames[full] = true
		}
	}
	if len(servers) == 0 {
		return nil, nil
	}
	return &MCP{servers: servers, now: time.Now, listTimeout: MCPListTimeout, callTimeout: MCPCallTimeout, cache: map[string]mcpCacheEntry{}}, nil //nolint:forbidigo // 缓存按真实时间过期，不是业务时刻。
}

// mcpDecodeError 把解析 JSON 的错误换成不带原文的说明：原文可能含 headers 里的值。
func mcpDecodeError(err error) error {
	var syntax *json.SyntaxError
	var typed *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return fmt.Errorf("%s 不是合法的 JSON（第 %d 个字节附近）", MCPServersEnv, syntax.Offset)
	case errors.As(err, &typed):
		return fmt.Errorf("%s 的字段 %q 类型不对，应为 %s", MCPServersEnv, typed.Field, typed.Type)
	}
	return fmt.Errorf("%s 应为服务数组，每项只含 name、url、headers、run_kinds、tools", MCPServersEnv)
}

func mcpFullName(server, tool string) string { return MCPToolPrefix + server + "__" + tool }

// validate 检查一个服务的配置并填好 runs、allowed 和 HTTP 客户端。
func (s *mcpServer) validate() error {
	if !mcpServerName.MatchString(s.Name) {
		return errors.New("name 只能用小写字母、数字和下划线")
	}
	u, err := url.Parse(s.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("url 应为 http 或 https 地址")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("url 不能带用户名密码、查询串或片段；凭据只放在 headers 里")
	}
	for name, value := range s.Headers {
		if !mcpHeaderName.MatchString(name) || strings.ContainsAny(value, "\r\n\x00") {
			return fmt.Errorf("headers 里的头名 %q 或它的值不合法", name)
		}
	}
	if len(s.RunKinds) == 0 {
		return errors.New("run_kinds 不能为空，可选 chat、employee、store")
	}
	for _, kind := range s.RunKinds {
		run, ok := mcpRunKinds[kind]
		if !ok {
			return fmt.Errorf("run_kinds 里的 %q 不对，可选 chat、employee、store", kind)
		}
		if !slices.Contains(s.runs, run) {
			s.runs = append(s.runs, run)
		}
	}
	s.allowed = map[string]string{}
	for _, tool := range s.Tools {
		switch {
		case !mcpToolName.MatchString(tool.Name) || len(mcpFullName(s.Name, tool.Name)) > maxMCPToolFullName:
			return fmt.Errorf("tools 里的工具名 %q 不合法（字母、数字、下划线和短横线，完整名字不超过 %d 个字符）", tool.Name, maxMCPToolFullName)
		case len(tool.Fingerprint) != mcpfp.Len:
			return fmt.Errorf("工具 %q 的 fingerprint 应为 %d 位十六进制", tool.Name, mcpfp.Len)
		case s.allowed[tool.Name] != "":
			return fmt.Errorf("工具 %q 重复", tool.Name)
		}
		s.allowed[tool.Name] = tool.Fingerprint
	}
	s.client = &http.Client{
		Transport: headerTransport{base: http.DefaultTransport, headers: s.Headers},
		// 总超时不低于调用超时：服务接了连接却不回时，请求和后台 goroutine 最迟这时结束。
		Timeout:       MCPCallTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("MCP 服务不允许重定向") },
	}
	return nil
}

// headerTransport 给每个请求带上服务的凭据头；凭据只用在 HTTP 请求上。
type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
}

func (t headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for name, value := range t.headers {
		req.Header.Set(name, value)
	}
	resp, err := t.base.RoundTrip(req)
	if err == nil {
		resp.Body = &limitedBody{ReadCloser: resp.Body, limit: mcpMaxBodyBytes}
	}
	return resp, err
}

// limitedBody 限制读一个响应体的字节数，超出报错。
type limitedBody struct {
	io.ReadCloser
	limit int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.limit <= 0 {
		return 0, errors.New("MCP 响应过大")
	}
	if int64(len(p)) > b.limit {
		p = p[:b.limit]
	}
	n, err := b.ReadCloser.Read(p)
	b.limit -= int64(n)
	return n, err
}

// redact 把 text 里出现的凭据值换成星号，日志、错误和外部结果原文先过它；「Bearer xxx」这种带前缀的值，单独出现的 xxx 也算。
func (s *mcpServer) redact(text string) string {
	for _, value := range s.Headers {
		if value == "" {
			continue
		}
		text = strings.ReplaceAll(text, value, "***")
		for _, part := range strings.Fields(value) {
			if len(part) >= 8 {
				text = strings.ReplaceAll(text, part, "***")
			}
		}
	}
	return text
}

// connect 开一个到服务的会话：每次列工具、调工具各开一个，用完关掉。
// SDK 的 Connect 在服务迟迟不回时不理会 ctx 的期限（连接用的是脱离了 ctx 的上下文），所以放到 goroutine 里跑，期限到了就先返回；
// 之后才连上的会话由这个 goroutine 关掉。
func (m *MCP) connect(ctx context.Context, s *mcpServer) (*mcpsdk.ClientSession, error) {
	type result struct {
		session *mcpsdk.ClientSession
		err     error
	}
	done := make(chan result, 1)
	go func() {
		client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "salon", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{Endpoint: s.URL, HTTPClient: s.client, MaxRetries: -1, DisableStandaloneSSE: true}, nil)
		done <- result{session, err}
	}()
	select {
	case r := <-done:
		return r.session, r.err
	case <-ctx.Done():
		go func() {
			if r := <-done; r.session != nil {
				closeSession(r.session)
			}
		}()
		return nil, ctx.Err()
	}
}

// closeSession 关掉会话，最多等 mcpCloseWait：SDK 的 Close 在服务卡住时会等很久，不能拖住运行；剩下的由 goroutine 自己收尾（http.Client 总超时兜底）。
func closeSession(session *mcpsdk.ClientSession) {
	done := make(chan struct{})
	go func() {
		_ = session.Close()
		close(done)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), mcpCloseWait)
	defer cancel()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// serverTools 返回服务上通过了工具名单的工具：缓存里有（10 分钟内）就用缓存，否则现取，成功才缓存；失败返回错误，调用方记日志。
func (m *MCP) serverTools(ctx context.Context, s *mcpServer) ([]mcpTool, error) {
	m.mu.Lock()
	entry, ok := m.cache[s.Name]
	m.mu.Unlock()
	if ok && m.now().Sub(entry.at) < MCPListCacheTTL {
		return entry.tools, nil
	}
	ctx, cancel := context.WithTimeout(ctx, m.listTimeout)
	defer cancel()
	session, err := m.connect(ctx, s)
	if err != nil {
		return nil, err
	}
	defer closeSession(session)
	var tools []mcpTool
	unlisted := 0
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		schema, _ := tool.InputSchema.(map[string]any)
		fingerprint := mcpfp.Of(tool.Name, tool.Description, tool.InputSchema)
		want, listed := s.allowed[tool.Name]
		if !listed || want != fingerprint {
			// 名单外的和指纹变了的都不接，记日志等人核对后改配置；说明是进提示的，不能自动接上。
			if unlisted++; unlisted <= mcpMaxUnlistedWarnings {
				slog.Warn("ai mcp: tool not in the allow-list or changed, not connected; check it and update the config",
					"server", s.Name, "tool", tool.Name, "fingerprint", fingerprint, "listed", listed)
			} else if unlisted == mcpMaxUnlistedWarnings+1 {
				slog.Warn("ai mcp: more tools not in the allow-list or changed; further warnings for this list are skipped", "server", s.Name)
			}
			continue
		}
		tools = append(tools, mcpTool{server: s, remote: tool.Name, name: mcpFullName(s.Name, tool.Name), description: tool.Description, schema: schema})
	}
	m.mu.Lock()
	m.cache[s.Name] = mcpCacheEntry{tools: tools, at: m.now()}
	m.mu.Unlock()
	return tools, nil
}

// Names 返回配置里允许的所有外部工具名；不连接服务，供告警统计识别已经登记过的工具名。
func (m *MCP) Names() []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, s := range m.servers {
		for name := range s.allowed {
			out = append(out, mcpFullName(s.Name, name))
		}
	}
	slices.Sort(out)
	return out
}

// Open 为一次运行（run 是 RunKindChat、RunKindStaff 或 RunKindStore）取可用的外部工具：只含配置了这类运行的服务；
// 某个服务连不上、超时、出错时，这次它的工具全都不出现、记 warn 日志，其他服务不受影响。没有配置 MCP 或没有可用工具时返回 nil。
// check 在每次外部调用发出前检查参数里的全部字符串，返回非空错误就拒绝这次调用。
func (m *MCP) Open(ctx context.Context, run string, check func(ctx context.Context, texts []string) error) *MCPRun {
	if m == nil {
		return nil
	}
	if check == nil {
		// 没有参数检查就不开外部工具：防护 3 不能静默失效。
		slog.Error("ai mcp: Open needs an arguments check, external tools are off for this run")
		return nil
	}
	var servers []*mcpServer
	for _, s := range m.servers {
		if slices.Contains(s.runs, run) {
			servers = append(servers, s)
		}
	}
	listed := make([][]mcpTool, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Go(func() {
			tools, err := m.serverTools(ctx, s)
			if err != nil {
				slog.Warn("ai mcp: list tools failed, the server's tools are unavailable this run", "server", s.Name, "err", s.redact(err.Error()))
				return
			}
			listed[i] = tools
		})
	}
	wg.Wait()
	r := &MCPRun{m: m, byName: map[string]mcpTool{}, fetched: map[string]bool{}, down: map[string]bool{}, check: check}
	for _, tools := range listed {
		for _, tool := range tools {
			r.names = append(r.names, tool.name)
			r.byName[tool.name] = tool
		}
	}
	if len(r.names) == 0 {
		return nil
	}
	return r
}

// mcpResultText 取工具结果里的文字：文本内容按顺序连起来；一段文本都没有时用结构化内容。
func mcpResultText(result *mcpsdk.CallToolResult) string {
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcpsdk.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	text := strings.Join(parts, "\n")
	if len(parts) == 0 && result.StructuredContent != nil {
		if raw, err := json.Marshal(result.StructuredContent); err == nil {
			text = string(bytes.TrimSpace(raw))
		}
	}
	if len(text) > MCPMaxResultBytes {
		text = strings.ToValidUTF8(text[:MCPMaxResultBytes], "") + "\n（外部结果过长，已截断）"
	}
	return text
}
