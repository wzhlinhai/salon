// Package langfuse 提供基于标准库 net/http 的轻量级 Langfuse Public REST API 客户端，用于离线评测数据集、实验运行和打分回传。
package langfuse

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Langfuse 连接环境变量名。
const (
	HostEnv      = "LANGFUSE_HOST"
	BaseURLEnv   = "LANGFUSE_BASE_URL"
	PublicKeyEnv = "LANGFUSE_PUBLIC_KEY"
	SecretKeyEnv = "LANGFUSE_SECRET_KEY"

	// DefaultTimeout 是未显式指定超时时的默认单次 HTTP 请求上限。
	DefaultTimeout = 15 * time.Second

	// ScoreDataTypeNumeric 等是 Langfuse Score 支持的数据类型枚举。
	ScoreDataTypeNumeric     = "NUMERIC"
	ScoreDataTypeBoolean     = "BOOLEAN"
	ScoreDataTypeCategorical = "CATEGORICAL"

	maxErrorBodyBytes = 256
)

// Config 是 Langfuse Public API 客户端的连接配置。
type Config struct {
	Host       string
	PublicKey  string
	SecretKey  string
	Timeout    time.Duration
	HTTPClient *http.Client
}

// Configured 报告环境变量里是否配齐了 Langfuse 地址和密钥对。
func Configured(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	host := resolveHost(getenv)
	pk := strings.TrimSpace(getenv(PublicKeyEnv))
	sk := strings.TrimSpace(getenv(SecretKeyEnv))
	return host != "" && pk != "" && sk != ""
}

// ConfigFromEnv 从环境变量读取并校验 Langfuse 连接配置；错误信息绝不包含密钥原文。
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	if getenv == nil {
		return Config{}, errors.New("langfuse: getenv function is nil")
	}
	host := resolveHost(getenv)
	pk := strings.TrimSpace(getenv(PublicKeyEnv))
	sk := strings.TrimSpace(getenv(SecretKeyEnv))
	if host == "" && pk == "" && sk == "" {
		return Config{}, errors.New("langfuse: 未配置 LANGFUSE_HOST（或 LANGFUSE_BASE_URL）、LANGFUSE_PUBLIC_KEY 和 LANGFUSE_SECRET_KEY")
	}
	if host == "" {
		return Config{}, errors.New("langfuse: 缺少 LANGFUSE_HOST（或 LANGFUSE_BASE_URL）")
	}
	if pk == "" || sk == "" {
		return Config{}, errors.New("langfuse: LANGFUSE_PUBLIC_KEY 和 LANGFUSE_SECRET_KEY 必须同时配置")
	}
	return Config{
		Host:      host,
		PublicKey: pk,
		SecretKey: sk,
		Timeout:   DefaultTimeout,
	}, nil
}

func resolveHost(getenv func(string) string) string {
	if host := strings.TrimSpace(getenv(HostEnv)); host != "" {
		return host
	}
	return strings.TrimSpace(getenv(BaseURLEnv))
}

// Client 是轻量级 Langfuse Public REST API 客户端。
type Client struct {
	baseURL    string
	publicKey  string
	secretKey  string
	basicToken string
	httpClient *http.Client
}

// New 校验配置并返回 Langfuse 客户端；配置错误绝不包含密钥原文。
func New(cfg Config) (*Client, error) {
	rawHost := strings.TrimSpace(cfg.Host)
	if rawHost == "" {
		return nil, errors.New("langfuse: host 不能为空")
	}
	parsed, err := url.Parse(rawHost)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("langfuse: host 必须是合法的 http 或 https URL")
	}
	pk := strings.TrimSpace(cfg.PublicKey)
	sk := strings.TrimSpace(cfg.SecretKey)
	if pk == "" || sk == "" {
		return nil, errors.New("langfuse: public key 和 secret key 不能为空")
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = DefaultTimeout
		}
		httpClient = &http.Client{Timeout: timeout}
	}
	token := base64.StdEncoding.EncodeToString([]byte(pk + ":" + sk))
	return &Client{
		baseURL:    strings.TrimRight(rawHost, "/"),
		publicKey:  pk,
		secretKey:  sk,
		basicToken: token,
		httpClient: httpClient,
	}, nil
}

// DatasetRequest 是创建或更新 Langfuse 数据集的请求体。
type DatasetRequest struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

// DatasetResponse 是 Langfuse 数据集接口的响应体。
type DatasetResponse struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

// DatasetItem 是 Langfuse 数据集条目（按稳定 ID 幂等写入）。
type DatasetItem struct {
	ID                  string         `json:"id,omitempty"`
	DatasetName         string         `json:"datasetName"`
	Input               any            `json:"input,omitempty"`
	ExpectedOutput      any            `json:"expectedOutput,omitempty"`
	Metadata            map[string]any `json:"metadata,omitempty"`
	SourceTraceID       string         `json:"sourceTraceId,omitempty"`
	SourceObservationID string         `json:"sourceObservationId,omitempty"`
	Status              string         `json:"status,omitempty"`
}

// DatasetItemResponse 是写入数据集条目的响应体。
type DatasetItemResponse struct {
	ID          string `json:"id"`
	DatasetID   string `json:"datasetId,omitempty"`
	DatasetName string `json:"datasetName,omitempty"`
	Status      string `json:"status,omitempty"`
}

// DatasetRunItem 是将一次实验运行中的用例与 Langfuse Dataset Run 关联的请求体。
type DatasetRunItem struct {
	RunName        string         `json:"runName"`
	RunDescription string         `json:"runDescription,omitempty"`
	DatasetItemID  string         `json:"datasetItemId"`
	TraceID        string         `json:"traceId,omitempty"`
	ObservationID  string         `json:"observationId,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
}

// DatasetRunItemResponse 是关联数据集运行条目的响应体。
type DatasetRunItemResponse struct {
	ID             string `json:"id"`
	DatasetRunID   string `json:"datasetRunId,omitempty"`
	DatasetRunName string `json:"datasetRunName,omitempty"`
	DatasetItemID  string `json:"datasetItemId,omitempty"`
	TraceID        string `json:"traceId,omitempty"`
}

// Score 是向 Langfuse 写入单条评测指标打分的请求体。
type Score struct {
	ID            string         `json:"id,omitempty"`
	TraceID       string         `json:"traceId"`
	ObservationID string         `json:"observationId,omitempty"`
	Name          string         `json:"name"`
	Value         any            `json:"value"`
	DataType      string         `json:"dataType,omitempty"`
	Comment       string         `json:"comment,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
}

// ScoreResponse 是写入打分的响应体。
type ScoreResponse struct {
	ID string `json:"id"`
}

// UpsertDataset 创建或更新指定名称的 Langfuse 数据集（POST /api/public/v2/datasets）。
func (c *Client) UpsertDataset(ctx context.Context, name, description string, metadata map[string]any) (*DatasetResponse, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("langfuse: dataset name 不能为空")
	}
	var resp DatasetResponse
	err := c.postJSON(ctx, "/api/public/v2/datasets", DatasetRequest{
		Name:        name,
		Description: description,
		Metadata:    metadata,
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// UpsertDatasetItem 按稳定 ID 幂等写入数据集条目（POST /api/public/dataset-items）。
func (c *Client) UpsertDatasetItem(ctx context.Context, item DatasetItem) (*DatasetItemResponse, error) {
	item.DatasetName = strings.TrimSpace(item.DatasetName)
	if item.DatasetName == "" {
		return nil, errors.New("langfuse: datasetName 不能为空")
	}
	var resp DatasetItemResponse
	if err := c.postJSON(ctx, "/api/public/dataset-items", item, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// CreateDatasetRunItem 记录一次数据集实验运行条目（POST /api/public/dataset-run-items）。
func (c *Client) CreateDatasetRunItem(ctx context.Context, item DatasetRunItem) (*DatasetRunItemResponse, error) {
	item.RunName = strings.TrimSpace(item.RunName)
	item.DatasetItemID = strings.TrimSpace(item.DatasetItemID)
	if item.RunName == "" {
		return nil, errors.New("langfuse: runName 不能为空")
	}
	if item.DatasetItemID == "" {
		return nil, errors.New("langfuse: datasetItemId 不能为空")
	}
	var resp DatasetRunItemResponse
	if err := c.postJSON(ctx, "/api/public/dataset-run-items", item, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// CreateScore 为指定 trace 写入一条评测维度打分（POST /api/public/scores）。
func (c *Client) CreateScore(ctx context.Context, score Score) (*ScoreResponse, error) {
	score.TraceID = strings.TrimSpace(score.TraceID)
	score.Name = strings.TrimSpace(score.Name)
	if score.TraceID == "" {
		return nil, errors.New("langfuse: score traceId 不能为空")
	}
	if score.Name == "" {
		return nil, errors.New("langfuse: score name 不能为空")
	}
	var resp ScoreResponse
	if err := c.postJSON(ctx, "/api/public/scores", score, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) postJSON(ctx context.Context, path string, payload any, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("langfuse: marshal %s: %w", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("langfuse: build request %s: %s", path, c.redactSecrets(err.Error()))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Basic "+c.basicToken)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("langfuse: request %s failed: %s", path, c.redactSecrets(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("langfuse: read response %s: %s", path, c.redactSecrets(err.Error()))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > maxErrorBodyBytes {
			snippet = snippet[:maxErrorBodyBytes] + "..."
		}
		snippet = c.redactSecrets(snippet)
		if snippet == "" {
			return fmt.Errorf("langfuse: %s returned HTTP %d", path, resp.StatusCode)
		}
		return fmt.Errorf("langfuse: %s returned HTTP %d: %s", path, resp.StatusCode, snippet)
	}
	if out == nil || len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("langfuse: decode response %s: %s", path, c.redactSecrets(err.Error()))
	}
	return nil
}

// redactSecrets 从任意错误或响应片段中抹去密钥与 Basic 凭证，防止日志或错误链泄漏凭据。
func (c *Client) redactSecrets(text string) string {
	if text == "" {
		return ""
	}
	replacer := strings.NewReplacer(
		c.basicToken, "[REDACTED]",
		c.secretKey, "[REDACTED]",
		c.publicKey, "[REDACTED]",
	)
	return replacer.Replace(text)
}
