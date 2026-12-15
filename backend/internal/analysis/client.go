package analysis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/unixhttp"
)

// CallTimeout 是调用者没给期限时一次 Run 最长等多久：含排队，执行器自己的墙钟期限在里面。
const CallTimeout = 3 * time.Minute

// maxResponseBytes 是应答体的上限：4 张 1 MB 的图 base64 后约 5.4 MB，再加输出和余量。
const maxResponseBytes = 16 << 20

// Client 是执行器的后端客户端，经 unix socket 说话；零值不可用，用 NewClient。
type Client struct {
	rpc *unixhttp.Client
}

// NewClient 建一个连 socketPath 上的执行器的客户端。
func NewClient(socketPath string) *Client {
	return &Client{rpc: unixhttp.New(socketPath, "analysis", maxResponseBytes, ErrUnavailable)}
}

// Run 在执行器里跑一段 Python：files 是放进工作目录的文件（文件名和大小有上限），code 是要跑的代码。
// 输入不合规（含执行器回 400）返回 ErrInvalidInput；执行器连不上、没有正常应答或排队过满返回 ErrUnavailable；
// 脚本自己出错、超时、被杀不是错误，体现在 Result 里。结果经 Clamp 收到上限内，不信任执行器的应答。
func (c *Client) Run(ctx context.Context, files map[string][]byte, code string) (Result, error) {
	if err := ValidateInput(files, code); err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	status, raw, err := c.rpc.PostJSON(ctx, "run", Request{Files: files, Code: code})
	if err != nil {
		return Result{}, err
	}
	if status == http.StatusBadRequest {
		return Result{}, fmt.Errorf("%w：执行器拒绝了请求：%s", ErrInvalidInput, firstLine(raw))
	}
	if status != http.StatusOK {
		return Result{}, fmt.Errorf("%w：状态 %d %s", ErrUnavailable, status, firstLine(raw))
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
