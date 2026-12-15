// Package unixhttp 提供经 Unix domain socket 调用本地 JSON HTTP 服务的最小客户端。
package unixhttp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// Client 是连到单个 Unix socket 的 HTTP 客户端，统一处理连接、读体上限和上下文错误。
type Client struct {
	http        *http.Client
	host        string
	maxBytes    int64
	unavailable error
}

// New 构造指向 socketPath 的客户端；unavailable 是连接或应答异常时包装的哨兵错误。
func New(socketPath, host string, maxBytes int64, unavailable error) *Client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return &Client{
		host:        host,
		maxBytes:    maxBytes,
		unavailable: unavailable,
		http: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socketPath)
			},
			DisableKeepAlives: true,
		}},
	}
}

// PostJSON 把 body 编码为 JSON 发到 http://<host>/<endpoint>，返回 HTTP 状态码和应答体（受 maxBytes 限制）。
func (c *Client) PostJSON(ctx context.Context, endpoint string, body any) (int, []byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil, fmt.Errorf("编码请求: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.host+"/"+endpoint, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, fmt.Errorf("建请求: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, fmt.Errorf("%w：%v", c.unavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, fmt.Errorf("%w：读应答: %v", c.unavailable, err)
	}
	if int64(len(raw)) > c.maxBytes {
		return resp.StatusCode, nil, fmt.Errorf("%w：应答超过 %d 字节", c.unavailable, c.maxBytes)
	}
	return resp.StatusCode, raw, nil
}
