package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/devclock"
	"github.com/wzhlinhai/salon/backend/internal/httpapi"
	"github.com/wzhlinhai/salon/backend/internal/logging"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
	"github.com/wzhlinhai/salon/backend/internal/trends"
)

const minJWTSecretBytes = 32

type checkResult struct {
	name   string
	status string // PASS, FAIL, SKIP
	detail string
}

// runCheck 执行启动前自检：校验环境变量、JWT 密钥强度、数据库连接、迁移一致性、AI 约束、边车 socket 与 OTLP 地址，
// 将脱敏诊断输出到 out（绝不打印任何密钥、密码或扩展头值），存在任一失败项时返回非 nil 错误。
func runCheck(ctx context.Context, getenv func(string) string, out io.Writer) error {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	results := make([]checkResult, 0, 14)
	add := func(name, status, detail string) {
		results = append(results, checkResult{name: name, status: status, detail: detail})
	}

	// 1. 日志配置
	if cfg, err := logging.ParseConfig(getenv); err != nil {
		add("log_config", "FAIL", err.Error())
	} else {
		add("log_config", "PASS", fmt.Sprintf("format=%s level=%s", cfg.Format, cfg.Level))
	}

	// 2. 开发开关与开发时钟护栏
	if err := checkDevOnlyFlags(getenv); err != nil {
		add("dev_flags", "FAIL", err.Error())
	} else if _, err := devclock.FromEnv(getenv, time.Now); err != nil {
		add("dev_flags", "FAIL", err.Error())
	} else if getenv(devModeEnv) == "1" {
		add("dev_flags", "PASS", "DEV_MODE=1")
	} else {
		add("dev_flags", "PASS", "production mode (dev-only flags disabled)")
	}

	// 3. JWT 密钥强度（只报告长度或拒绝原因，绝不打印密钥本身）
	jwtSecret := getenv("JWT_SECRET")
	if len(jwtSecret) < minJWTSecretBytes {
		add("jwt_secret", "FAIL", fmt.Sprintf("JWT_SECRET must be at least %d bytes (got %d)", minJWTSecretBytes, len(jwtSecret)))
	} else if reason := validateSecretStrength(jwtSecret, true); reason != "" {
		add("jwt_secret", "FAIL", fmt.Sprintf("JWT_SECRET %s", reason))
	} else {
		add("jwt_secret", "PASS", fmt.Sprintf("configured (%d bytes)", len(jwtSecret)))
	}

	// 4. TOKEN_TTL
	if rawTTL := strings.TrimSpace(getenv("TOKEN_TTL")); rawTTL == "" {
		add("token_ttl", "PASS", "default (12h)")
	} else if d, err := time.ParseDuration(rawTTL); err != nil || d <= 0 {
		add("token_ttl", "FAIL", fmt.Sprintf("invalid TOKEN_TTL %q", rawTTL))
	} else {
		add("token_ttl", "PASS", d.String())
	}

	// 5. 停机超时与排空配置
	if sc, err := shutdownConfigFromEnv(getenv); err != nil {
		add("shutdown_config", "FAIL", err.Error())
	} else {
		add("shutdown_config", "PASS", fmt.Sprintf("timeout=%s drain_delay=%s", sc.Timeout, sc.DrainDelay))
	}

	// 6. 数据库连接池配置
	poolCfg, poolCfgErr := db.PoolConfigFromEnv(getenv)
	if poolCfgErr != nil {
		add("db_pool_config", "FAIL", poolCfgErr.Error())
	} else {
		add("db_pool_config", "PASS", fmt.Sprintf("max=%d min=%d lifetime=%s idle=%s health=%s",
			poolCfg.MaxConns, poolCfg.MinConns, poolCfg.MaxConnLifetime, poolCfg.MaxConnIdleTime, poolCfg.HealthCheckPeriod))
	}

	// 7. 数据库可达性与迁移一致性（脱敏：只打印 host/database，绝不打印口令）
	var pool *pgxpool.Pool
	dsn := strings.TrimSpace(getenv("DATABASE_URL"))
	switch {
	case dsn == "":
		add("database", "FAIL", "DATABASE_URL is required")
		add("migrations", "SKIP", "database not configured")
	case poolCfgErr != nil:
		add("database", "SKIP", "db_pool_config invalid")
		add("migrations", "SKIP", "db_pool_config invalid")
	default:
		target := redactDatabaseURL(dsn)
		p, err := db.NewPoolFromEnv(ctx, dsn, getenv)
		if err != nil {
			add("database", "FAIL", fmt.Sprintf("invalid DATABASE_URL (%s)", target))
			add("migrations", "SKIP", "database connection failed")
		} else {
			pool = p
			defer pool.Close()
			pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := pool.Ping(pingCtx)
			cancel()
			if err != nil {
				add("database", "FAIL", fmt.Sprintf("unreachable (%s)", target))
				add("migrations", "SKIP", "database unreachable")
			} else {
				add("database", "PASS", fmt.Sprintf("reachable (%s)", target))
				migCtx, mCancel := context.WithTimeout(ctx, 5*time.Second)
				pending, mErr := db.PendingMigrations(migCtx, pool)
				mCancel()
				if mErr != nil {
					add("migrations", "FAIL", mErr.Error())
				} else if len(pending) > 0 {
					add("migrations", "FAIL", fmt.Sprintf("%d pending migration(s) (first: %d)", len(pending), pending[0]))
				} else {
					add("migrations", "PASS", "up to date")
				}
			}
		}
	}

	// 8. AI 约束、上下文窗口、单价、模型与 MCP 配置（不泄漏密钥和扩展头）
	if off, err := ai.ConstraintsOffFromEnv(getenv); err != nil {
		add("ai_constraints", "FAIL", err.Error())
	} else if names := off.Names(); len(names) > 0 {
		add("ai_constraints", "PASS", "off="+strings.Join(names, ","))
	} else {
		add("ai_constraints", "PASS", "all enabled")
	}

	if err := checkAIEnvConfig(); err != nil {
		add("ai_config", "FAIL", err.Error())
	} else if aiKey := strings.TrimSpace(getenv("AI_API_KEY")); aiKey == "" {
		add("ai_config", "SKIP", "AI_API_KEY unset (AI disabled)")
	} else if reason := validateSecretStrength(aiKey, false); reason != "" {
		add("ai_config", "FAIL", fmt.Sprintf("AI_API_KEY %s", reason))
	} else if prices, err := aiusage.ParsePrices(getenv(aiusage.PricesEnv)); err != nil {
		add("ai_config", "FAIL", err.Error())
	} else if err := checkRequiredModelPrices(getenv, prices); err != nil {
		add("ai_config", "FAIL", err.Error())
	} else {
		add("ai_config", "PASS", fmt.Sprintf("enabled (model=%s)", envOrDefault(getenv, "AI_MODEL", ai.DefaultModel)))
	}

	// 9. 微信登录配置
	if p, err := wechatLoginProvider(getenv); err != nil {
		add("wechat", "FAIL", err.Error())
	} else if p == nil {
		add("wechat", "SKIP", "unconfigured")
	} else if strings.TrimSpace(getenv(wechatFakeEnv)) == "1" {
		add("wechat", "PASS", "fake (DEV_MODE=1)")
	} else {
		add("wechat", "PASS", "configured")
	}

	// 10. 商家后台连接与行业趋势配置
	if _, err := platformconn.FromEnv(getenv, pool); err != nil {
		add("platform_conn", "FAIL", err.Error())
	} else if strings.TrimSpace(getenv("PLATFORM_CONN_KEY")) == "" && strings.TrimSpace(getenv(browserSocketEnv)) == "" {
		add("platform_conn", "SKIP", "unconfigured")
	} else {
		add("platform_conn", "PASS", "configured")
	}
	if ts, err := trends.FromEnv(getenv); err != nil {
		add("trends", "FAIL", err.Error())
	} else if !ts.Enabled() {
		add("trends", "SKIP", "unconfigured")
	} else {
		add("trends", "PASS", "configured")
	}

	// 11. OTLP 追踪地址、Langfuse 密钥对与外部告警 Webhook 校验（全部脱敏，绝不输出密钥原文）
	if status, detail := checkOTLPEndpoint(getenv); status != "" {
		add("otel", status, detail)
	}
	if status, detail := checkLangfuseKeys(getenv); status != "" {
		add("langfuse", status, detail)
	}
	if status, detail := checkAlertWebhook(getenv); status != "" {
		add("alert_webhook", status, detail)
	}
	if status, detail := checkOnlineEval(getenv); status != "" {
		add("online_eval", status, detail)
	}

	// 12. 可选边车 Unix socket 探测
	checkSidecar(ctx, "sidecar_analysis", strings.TrimSpace(getenv(analysisSocketEnv)), add)
	checkSidecar(ctx, "sidecar_browser", strings.TrimSpace(getenv(browserSocketEnv)), add)

	failures := 0
	for _, r := range results {
		if r.status == "FAIL" {
			failures++
		}
		_, _ = fmt.Fprintf(out, "[%s] %-18s %s\n", r.status, r.name, r.detail)
	}
	if failures > 0 {
		_, _ = fmt.Fprintf(out, "check failed: %d/%d check(s) failed\n", failures, len(results))
		return fmt.Errorf("preflight check failed (%d failure(s))", failures)
	}
	_, _ = fmt.Fprintf(out, "check passed: %d check(s) evaluated\n", len(results))
	return nil
}

func checkRequiredModelPrices(getenv func(string) string, prices aiusage.Prices) error {
	mainModel := envOrDefault(getenv, "AI_MODEL", ai.DefaultModel)
	models := []string{mainModel}
	for _, envName := range []string{"AI_CLASSIFIER_MODEL", "AI_ONLINE_EVAL_JUDGE_MODEL", "AI_JUDGE_MODEL"} {
		if m := strings.TrimSpace(getenv(envName)); m != "" {
			models = append(models, m)
		}
	}
	var missing []string
	seen := map[string]bool{}
	for _, name := range models {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if _, ok := prices[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("模型 %s 未在 %s 中配置单价，费用上限没有生效", strings.Join(missing, ", "), aiusage.PricesEnv)
	}
	return nil
}

func checkAIEnvConfig() error {
	if _, err := ai.OpenAIConfigFromEnv(); err != nil {
		return err
	}
	if _, err := ai.CompactConfigFromEnv(); err != nil {
		return err
	}
	if _, err := aiusage.PricesFromEnv(); err != nil {
		return err
	}
	if _, err := ai.MCPFromEnv(); err != nil {
		return err
	}
	return nil
}

func checkSidecar(ctx context.Context, name, socketPath string, add func(name, status, detail string)) {
	if socketPath == "" {
		add(name, "SKIP", "unconfigured")
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := httpapi.CheckUnixSocketHealth(probeCtx, socketPath); err != nil {
		add(name, "FAIL", fmt.Sprintf("unreachable (%s): %v", socketPath, err))
		return
	}
	add(name, "PASS", fmt.Sprintf("reachable (%s)", socketPath))
}

func checkOTLPEndpoint(getenv func(string) string) (status, detail string) {
	raw := strings.TrimSpace(getenv(aitrace.TracesEndpointEnv))
	envName := aitrace.TracesEndpointEnv
	if raw == "" {
		raw = strings.TrimSpace(getenv(aitrace.EndpointEnv))
		envName = aitrace.EndpointEnv
	}
	if raw == "" {
		return "SKIP", "unconfigured"
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "FAIL", fmt.Sprintf("%s must be a valid http(s) URL", envName)
	}
	return "PASS", fmt.Sprintf("%s://%s", u.Scheme, u.Host)
}

func checkLangfuseKeys(getenv func(string) string) (status, detail string) {
	if err := aitrace.ValidateLangfuseKeys(getenv); err != nil {
		return "FAIL", err.Error()
	}
	pk := strings.TrimSpace(getenv(aitrace.LangfusePublicKeyEnv))
	sk := strings.TrimSpace(getenv(aitrace.LangfuseSecretKeyEnv))
	encKey := strings.TrimSpace(getenv("LANGFUSE_ENCRYPTION_KEY"))
	if pk != "" {
		if reason := validateSecretStrength(pk, false); reason != "" {
			return "FAIL", "LANGFUSE_PUBLIC_KEY " + reason
		}
	}
	if sk != "" {
		if reason := validateSecretStrength(sk, false); reason != "" {
			return "FAIL", "LANGFUSE_SECRET_KEY " + reason
		}
	}
	if encKey != "" {
		if reason := validateSecretStrength(encKey, true); reason != "" {
			return "FAIL", "LANGFUSE_ENCRYPTION_KEY " + reason
		}
	}
	if pk == "" {
		return "SKIP", "unconfigured"
	}
	return "PASS", "configured (keys redacted)"
}

const (
	minSecretDistinctRunes = 10
	minSecretEntropyBits   = 3.2
)

// validateSecretStrength 拒绝模板占位值、全 0 值及（当 checkEntropy 为 true 时）明显低熵的密钥。
// 返回的错误原因绝不包含密钥原文。
func validateSecretStrength(raw string, checkEntropy bool) string {
	trimmed := strings.TrimSpace(raw)
	upper := strings.ToUpper(trimmed)
	if strings.Contains(upper, "CHANGE_ME") || strings.Contains(upper, "CHANGE-ME") {
		return "must not contain placeholder CHANGE_ME"
	}
	if isAllZeroOrSeparator(trimmed) {
		return "must not be all zeros"
	}
	counts := make(map[rune]int)
	for _, r := range trimmed {
		counts[r]++
	}
	if len(counts) <= 1 {
		return "has insufficient entropy (repeated character)"
	}
	if checkEntropy {
		total := float64(utf8.RuneCountInString(trimmed))
		if len(counts) < minSecretDistinctRunes || shannonEntropy(counts, total) < minSecretEntropyBits {
			return "has insufficient entropy"
		}
	}
	return ""
}

func isAllZeroOrSeparator(s string) bool {
	hasZero := false
	for _, r := range s {
		switch r {
		case '0':
			hasZero = true
		case '-', '_', ' ':
		default:
			return false
		}
	}
	return hasZero
}

func shannonEntropy(counts map[rune]int, total float64) float64 {
	var entropy float64
	for _, c := range counts {
		p := float64(c) / total
		entropy -= p * math.Log2(p)
	}
	return entropy
}

func checkAlertWebhook(getenv func(string) string) (status, detail string) {
	wh, err := storeobs.NewAlertWebhookFromEnv(getenv, nil)
	if err != nil {
		return "FAIL", err.Error()
	}
	if wh == nil {
		return "SKIP", "unconfigured"
	}
	return "PASS", wh.RedactedURL()
}

func checkOnlineEval(getenv func(string) string) (status, detail string) {
	cfg, err := storeobs.OnlineEvalConfigFromEnv(getenv)
	if err != nil {
		return "FAIL", err.Error()
	}
	sink, err := storeobs.NewLangfuseScoreSinkFromEnv(getenv, nil)
	if err != nil {
		return "FAIL", err.Error()
	}
	if !cfg.Enabled() {
		return "SKIP", "disabled (AI_ONLINE_EVAL_SAMPLE_RATE=0)"
	}
	judge := "off"
	if cfg.JudgeEnabled {
		judge = "on"
	}
	if sink != nil {
		return "PASS", fmt.Sprintf("sample_rate=%.2f daily_cap=%d judge=%s langfuse=%s", cfg.SampleRate, cfg.DailyCap, judge, sink.RedactedURL())
	}
	return "PASS", fmt.Sprintf("sample_rate=%.2f daily_cap=%d judge=%s", cfg.SampleRate, cfg.DailyCap, judge)
}

// redactDatabaseURL 只保留 host 与库名，绝不暴露用户名、密码或查询参数。
func redactDatabaseURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "redacted"
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	if dbName == "" {
		return u.Host
	}
	return u.Host + "/" + dbName
}

func envOrDefault(getenv func(string) string, key, fallback string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return fallback
}
