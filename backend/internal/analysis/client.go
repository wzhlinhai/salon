package analysis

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

// CallTimeout 是调用者没给期限时一次 Run 最长等多久：含排队，执行器自己的墙钟期限在里面。
const CallTimeout = 3 * time.Minute

// maxResponseBytes 是应答体的上限：4 张 1 MB 的图 base64 后约 5.4 MB，再加输出和余量。
const maxResponseBytes = 16 << 20

// Client 是执行器的后端客户端，经 unix socket 说话；零值不可用，用 NewClient。
type Client struct {
	http *http.Client
}

// NewClient 建一个连 socketPath 上的执行器的客户端。
func NewClient(socketPath string) *Client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return &Client{http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		DisableKeepAlives: true,
	}}}
}

// Run 在执行器里跑一段 Python：files 是放进工作目录的文件（文件名和大小有上限），code 是要跑的代码。
// 输入不合规（含执行器回 400）返回 ErrInvalidInput；执行器连不上、没有正常应答或排队过满返回 ErrUnavailable；
// 脚本自己出错、超时、被杀不是错误，体现在 Result 里。结果经 Clamp 收到上限内，不信任执行器的应答。
func (c *Client) Run(ctx context.Context, files map[string][]byte, code string) (Result, error) {
	if err := ValidateInput(files, code); err != nil {
		return Result{}, err
	}
	body, err := json.Marshal(Request{Files: files, Code: code})
	if err != nil {
		return Result{}, fmt.Errorf("编码请求: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://analysis/run", bytes.NewReader(body))
	if err != nil {
		return Result{}, fmt.Errorf("建请求: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, fmt.Errorf("%w：%v", ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, fmt.Errorf("%w：读应答: %v", ErrUnavailable, err)
	}
	if resp.StatusCode == http.StatusBadRequest {
		return Result{}, fmt.Errorf("%w：执行器拒绝了请求：%s", ErrInvalidInput, firstLine(raw))
	}
	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("%w：状态 %d %s", ErrUnavailable, resp.StatusCode, firstLine(raw))
	}
	if len(raw) > maxResponseBytes {
		return Result{}, fmt.Errorf("%w：应答超过 %d 字节", ErrUnavailable, maxResponseBytes)
	}
	var result Result
	if err := json.Unmarshal(raw, &result); err != nil {
		return Result{}, errors.Join(ErrUnavailable, fmt.Errorf("应答不是合法 JSON: %w", err))
	}
	return Clamp(result, nil), nil
}

func firstLine(b []byte) string {
	b = bytes.TrimSpace(b)
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		b = b[:i]
	}
	if len(b) > 200 {
		b = b[:200]
	}
	return string(b)
}
