package httpapi

import (
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/metrics"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

const (
	requestIDHeader = "X-Request-ID"
	maxRequestIDLen = 64
)

// accessLogMiddleware 记录每次 HTTP 请求的结构化访问日志（不含任何鉴权头、查询串、手机号、姓名或请求体）。
// 注册在鉴权中间件外层：next(c) 返回时鉴权中间件已通过 c.SetRequest 写入 Caller，可读取 tenant_id 和 store_id。
func accessLogMiddleware(logger *slog.Logger) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			req := c.Request()
			reqID := sanitizeRequestID(req.Header.Get(requestIDHeader))
			if reqID == "" {
				reqID = uuid.NewString()
			}
			c.Response().Header().Set(requestIDHeader, reqID)

			path := req.URL.Path
			sseStream := sseStreamKind(path)
			if sseStream != "" {
				metrics.Default().IncSSEStream(sseStream)
				defer metrics.Default().DecSSEStream(sseStream)
			}

			elapsed := ai.Stopwatch()
			err := next(c)
			dur := elapsed()
			latencyMs := dur.Milliseconds()

			_, status := echo.ResolveResponseStatus(c.Response(), err)
			metrics.Default().ObserveHTTP(req.Method, path, status, dur)
			op := ""
			if strings.HasPrefix(path, ops.PathPrefix) {
				op = strings.TrimPrefix(path, ops.PathPrefix)
			}

			tenantID, storeID := "", ""
			if caller, ok := ops.CallerFrom(c.Request().Context()); ok {
				if caller.TenantID != uuid.Nil {
					tenantID = caller.TenantID.String()
				}
				if caller.StoreID != uuid.Nil {
					storeID = caller.StoreID.String()
				}
			}

			log := logger
			if log == nil {
				log = slog.Default()
			}
			level := slog.LevelInfo
			switch {
			case status >= 500:
				level = slog.LevelError
			case status >= 400:
				level = slog.LevelWarn
			}

			log.LogAttrs(c.Request().Context(), level, "http request",
				slog.String("request_id", reqID),
				slog.String("method", req.Method),
				slog.String("path", path),
				slog.String("op", op),
				slog.Int("status", status),
				slog.Int64("latency_ms", latencyMs),
				slog.String("tenant_id", tenantID),
				slog.String("store_id", storeID),
			)
			return err
		}
	}
}

// sanitizeRequestID 只接受长度不超过 64 的安全 ASCII 标识符（字母、数字、点、横线、下划线），防日志注入与超长头。
func sanitizeRequestID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxRequestIDLen {
		return ""
	}
	for i := range len(s) {
		ch := s[i]
		ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.'
		if !ok {
			return ""
		}
	}
	return s
}

func sseStreamKind(path string) string {
	if path == storeai.InboxStreamPath {
		return "inbox"
	}
	if strings.HasPrefix(path, "/api/ai/conversations/") && strings.HasSuffix(path, "/stream") {
		return "chat"
	}
	return ""
}
