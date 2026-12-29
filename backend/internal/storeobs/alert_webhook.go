package storeobs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// 外部运维告警 Webhook 的环境变量、签名头和熔断参数。
const (
	AlertWebhookURLEnv          = "ALERT_WEBHOOK_URL"
	AlertWebhookSecretEnv       = "ALERT_WEBHOOK_SECRET"
	AlertWebhookSignatureHeader = "X-Salon-Signature"

	alertWebhookTimeout     = 5 * time.Second
	alertWebhookMaxFailures = 3
	alertWebhookCooldown    = 5 * time.Minute

	// 单次检查最多推送的告警变更数；防止历史遗留或异常批量状态一次产生无界的外部请求。
	maxAlertWebhookDeliveriesPerCheck = 20
)

// ErrAlertWebhookCircuitOpen 表示告警 Webhook 连续失败触发熔断，暂时跳过外发。
var ErrAlertWebhookCircuitOpen = errors.New("storeobs: alert webhook circuit open")

// AlertWebhookPayload 是发往外部运维 Webhook 的零隐私告警事件载荷，只包含租户/门店 UUID、指标名与告警轮次。
type AlertWebhookPayload struct {
	Event     string    `json:"event"`
	TenantID  uuid.UUID `json:"tenant_id"`
	StoreID   uuid.UUID `json:"store_id"`
	Metric    string    `json:"metric"`
	Episode   int32     `json:"episode"`
	Active    bool      `json:"active"`
	Timestamp time.Time `json:"timestamp"`
}

// AlertWebhook 把告警触发和恢复事件推送给外部运维系统，支持可选 HMAC-SHA256 签名、5 秒超时与 3 次连续失败熔断。
type AlertWebhook struct {
	targetURL   string
	redactedURL string
	secret      string
	client      *http.Client
	logger      *slog.Logger

	mu                  sync.Mutex
	consecutiveFailures int
	openUntil           time.Time
}

// NewAlertWebhook 构造外部告警 Webhook 推送器；rawURL 为空时返回 (nil, nil)。
func NewAlertWebhook(rawURL, secret string, logger *slog.Logger) (*AlertWebhook, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("ALERT_WEBHOOK_URL must be a valid http(s) URL")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &AlertWebhook{
		targetURL:   trimmed,
		redactedURL: fmt.Sprintf("%s://%s", u.Scheme, u.Host),
		secret:      strings.TrimSpace(secret),
		client: &http.Client{
			Timeout: alertWebhookTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("alert webhook redirects are disabled")
			},
		},
		logger: logger,
	}, nil
}

// NewAlertWebhookFromEnv 按环境变量构造外部告警 Webhook 推送器。
func NewAlertWebhookFromEnv(getenv func(string) string, logger *slog.Logger) (*AlertWebhook, error) {
	if getenv == nil {
		return nil, nil
	}
	return NewAlertWebhook(getenv(AlertWebhookURLEnv), getenv(AlertWebhookSecretEnv), logger)
}

// SignAlertWebhook 使用 HMAC-SHA256 为请求体生成签名头取值（sha256=<hex>）。
func SignAlertWebhook(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// RedactedURL 返回脱敏后的目标地址（仅 scheme://host，不含凭据和查询串）。
func (w *AlertWebhook) RedactedURL() string {
	if w == nil {
		return ""
	}
	return w.redactedURL
}

// Send 推送单条零隐私告警事件；若处于熔断冷却期则返回 ErrAlertWebhookCircuitOpen 而不发起外呼。
func (w *AlertWebhook) Send(ctx context.Context, now time.Time, payload AlertWebhookPayload) error {
	if w == nil {
		return nil
	}
	if w.isCircuitOpen(now) {
		return ErrAlertWebhookCircuitOpen
	}

	safe := sanitizeWebhookPayload(payload)
	body, err := json.Marshal(safe)
	if err != nil {
		return err
	}

	reqCtx, cancel := context.WithTimeout(ctx, alertWebhookTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, w.targetURL, bytes.NewReader(body))
	if err != nil {
		w.recordFailure(now)
		return fmt.Errorf("alert webhook request failed (%s)", w.redactedURL)
	}
	req.Header.Set("Content-Type", "application/json")
	if w.secret != "" {
		req.Header.Set(AlertWebhookSignatureHeader, SignAlertWebhook(w.secret, body))
	}

	resp, err := w.client.Do(req)
	if err != nil {
		w.recordFailure(now)
		return fmt.Errorf("alert webhook delivery failed (%s)", w.redactedURL)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		w.recordFailure(now)
		return fmt.Errorf("alert webhook returned status %d", resp.StatusCode)
	}
	w.recordSuccess()
	return nil
}

// deliverTransitions 尽力推送一批告警状态变更；单条失败仅记脱敏警告，不影响告警检查主流程。
func (w *AlertWebhook) deliverTransitions(ctx context.Context, now time.Time, tenantID, storeID uuid.UUID, transitions []alertTransition) {
	if w == nil || len(transitions) == 0 {
		return
	}
	if len(transitions) > maxAlertWebhookDeliveriesPerCheck {
		transitions = transitions[:maxAlertWebhookDeliveriesPerCheck]
	}
	for _, tr := range transitions {
		err := w.Send(ctx, now, AlertWebhookPayload{
			Event:     tr.event,
			TenantID:  tenantID,
			StoreID:   storeID,
			Metric:    tr.metric,
			Episode:   tr.episode,
			Active:    tr.active,
			Timestamp: now.UTC(),
		})
		if err != nil {
			w.logger.Warn("store ai: alert webhook delivery skipped or failed",
				"target", w.redactedURL,
				"event", tr.event,
				"metric", sanitizeAlertMetric(tr.metric),
				"err", err,
			)
		}
	}
}

func (w *AlertWebhook) isCircuitOpen(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.consecutiveFailures >= alertWebhookMaxFailures && now.Before(w.openUntil)
}

func (w *AlertWebhook) recordFailure(now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.consecutiveFailures++
	if w.consecutiveFailures >= alertWebhookMaxFailures {
		w.openUntil = now.Add(alertWebhookCooldown)
	}
}

func (w *AlertWebhook) recordSuccess() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.consecutiveFailures = 0
	w.openUntil = time.Time{}
}

func sanitizeWebhookPayload(p AlertWebhookPayload) AlertWebhookPayload {
	p.Metric = sanitizeAlertMetric(p.Metric)
	if p.Event != "alert.opened" && p.Event != "alert.resolved" {
		if p.Active {
			p.Event = "alert.opened"
		} else {
			p.Event = "alert.resolved"
		}
	}
	return p
}

// sanitizeAlertMetric 确保发往外部 Webhook 的指标名不含任何疑似手机号的长数字串或非法字符。
func sanitizeAlertMetric(metric string) string {
	m := strings.TrimSpace(metric)
	if m == "" || alertDigitsText.MatchString(m) || !alertToolName.MatchString(m) {
		return "unknown"
	}
	return m
}
