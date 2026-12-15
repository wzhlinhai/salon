package storeai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 在线抽样评测环境变量与默认值（默认全部关闭，零额外开销）。
const (
	AIOnlineEvalSampleRateEnv   = "AI_ONLINE_EVAL_SAMPLE_RATE"
	AIOnlineEvalDailyCapEnv     = "AI_ONLINE_EVAL_DAILY_CAP"
	AIOnlineEvalJudgeEnabledEnv = "AI_ONLINE_EVAL_JUDGE_ENABLED"
	AIOnlineEvalJudgeModelEnv   = "AI_ONLINE_EVAL_JUDGE_MODEL"
	LangfuseHostEnv             = "LANGFUSE_HOST"

	defaultOnlineEvalDailyCap     = 100
	defaultOnlineEvalQueueSize    = 256
	defaultOnlineEvalWorkers      = 2
	defaultOnlineEvalJobTimeout   = 20 * time.Second
	defaultOnlineEvalJudgeTimeout = 15 * time.Second
	langfuseScoreHTTPTimeout      = 5 * time.Second

	onlineEvalMaxPromptRunes  = 2000
	onlineEvalMaxContextRunes = 4000
	onlineEvalMaxAnswerRunes  = 2000
)

// 在线抽样评测来源与裁判状态枚举（与迁移 00113 约束一致）。
const (
	OnlineEvalSourceChat     = "chat"
	OnlineEvalSourceStoreRun = "store_run"
	OnlineEvalSourceStaffRun = "staff_run"

	OnlineEvalJudgeSkipped = "skipped"
	OnlineEvalJudgeOK      = "ok"
	OnlineEvalJudgeError   = "error"
)

// OnlineEvalConfig 是线上抽样评测的开关、采样率、每日上限与裁判配置。
type OnlineEvalConfig struct {
	SampleRate   float64
	DailyCap     int
	JudgeEnabled bool
	JudgeModel   string
	QueueSize    int
	Workers      int
}

// Enabled 报告在线抽样评测是否已启用（采样率大于 0）。
func (c OnlineEvalConfig) Enabled() bool {
	return c.SampleRate > 0
}

// OnlineEvalConfigFromEnv 从环境变量解析在线抽样评测配置；非法数值返回错误。
func OnlineEvalConfigFromEnv(getenv func(string) string) (OnlineEvalConfig, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	cfg := OnlineEvalConfig{
		SampleRate:   0,
		DailyCap:     defaultOnlineEvalDailyCap,
		JudgeEnabled: false,
		JudgeModel:   strings.TrimSpace(getenv(AIOnlineEvalJudgeModelEnv)),
		QueueSize:    defaultOnlineEvalQueueSize,
		Workers:      defaultOnlineEvalWorkers,
	}
	if raw := strings.TrimSpace(getenv(AIOnlineEvalSampleRateEnv)); raw != "" {
		rate, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 || rate > 1 {
			return OnlineEvalConfig{}, fmt.Errorf("%s must be a float between 0.0 and 1.0 (got %q)", AIOnlineEvalSampleRateEnv, raw)
		}
		cfg.SampleRate = rate
	}
	if raw := strings.TrimSpace(getenv(AIOnlineEvalDailyCapEnv)); raw != "" {
		capVal, err := strconv.Atoi(raw)
		if err != nil || capVal < 0 {
			return OnlineEvalConfig{}, fmt.Errorf("%s must be a non-negative integer (got %q)", AIOnlineEvalDailyCapEnv, raw)
		}
		cfg.DailyCap = capVal
	}
	if raw := strings.TrimSpace(getenv(AIOnlineEvalJudgeEnabledEnv)); raw != "" {
		switch strings.ToLower(raw) {
		case "on":
			cfg.JudgeEnabled = true
		case "off":
			cfg.JudgeEnabled = false
		default:
			return OnlineEvalConfig{}, fmt.Errorf("%s must be 'on' or 'off' (got %q)", AIOnlineEvalJudgeEnabledEnv, raw)
		}
	}
	return cfg, nil
}

// OnlineScore 表示一条推送给外部追踪平台的零隐私评分。
type OnlineScore struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

// OnlineScoreSink 把在线抽样评测产出的零隐私评分推送到外部追踪平台（如 Langfuse）。
type OnlineScoreSink interface {
	PushScores(ctx context.Context, traceID string, scores []OnlineScore) error
}

// LangfuseScoreSink 通过 Langfuse Public Scores REST API（POST /api/public/scores）上报在线评分；零新增外部依赖，绝不记录密钥。
type LangfuseScoreSink struct {
	endpoint    string
	redactedURL string
	authHeader  string
	client      *http.Client
	logger      *slog.Logger
}

// NewLangfuseScoreSink 构造 Langfuse 评分上报客户端；host 或密钥对均为空时返回 (nil, nil)。
func NewLangfuseScoreSink(rawHost, publicKey, secretKey string, logger *slog.Logger) (*LangfuseScoreSink, error) {
	host := strings.TrimSpace(rawHost)
	pk := strings.TrimSpace(publicKey)
	sk := strings.TrimSpace(secretKey)
	if (pk == "") != (sk == "") {
		return nil, errors.New("LANGFUSE_PUBLIC_KEY and LANGFUSE_SECRET_KEY must both be set or both be empty")
	}
	if host == "" || pk == "" {
		return nil, nil
	}
	u, err := url.Parse(host)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("LANGFUSE_HOST must be a valid http(s) URL")
	}
	if logger == nil {
		logger = slog.Default()
	}
	basePath := strings.TrimRight(u.Path, "/")
	cred := base64.StdEncoding.EncodeToString([]byte(pk + ":" + sk))
	return &LangfuseScoreSink{
		endpoint:    fmt.Sprintf("%s://%s%s/api/public/scores", u.Scheme, u.Host, basePath),
		redactedURL: fmt.Sprintf("%s://%s", u.Scheme, u.Host),
		authHeader:  "Basic " + cred,
		client:      &http.Client{Timeout: langfuseScoreHTTPTimeout},
		logger:      logger,
	}, nil
}

// NewLangfuseScoreSinkFromEnv 按环境变量构造 Langfuse 评分上报客户端。
func NewLangfuseScoreSinkFromEnv(getenv func(string) string, logger *slog.Logger) (*LangfuseScoreSink, error) {
	if getenv == nil {
		return nil, nil
	}
	if err := aitrace.ValidateLangfuseKeys(getenv); err != nil {
		return nil, err
	}
	return NewLangfuseScoreSink(
		getenv(LangfuseHostEnv),
		getenv(aitrace.LangfusePublicKeyEnv),
		getenv(aitrace.LangfuseSecretKeyEnv),
		logger,
	)
}

// RedactedURL 返回脱敏后的目标地址（仅 scheme://host，不含凭据和路径查询串）。
func (s *LangfuseScoreSink) RedactedURL() string {
	if s == nil {
		return ""
	}
	return s.redactedURL
}

// PushScores 把零隐私分数逐条上报到 Langfuse 对应的 trace；错误只带状态码，绝不泄漏密钥。
func (s *LangfuseScoreSink) PushScores(ctx context.Context, traceID string, scores []OnlineScore) error {
	if s == nil || strings.TrimSpace(traceID) == "" || len(scores) == 0 {
		return nil
	}
	var firstErr error
	for _, sc := range scores {
		payload, err := json.Marshal(struct {
			TraceID  string  `json:"traceId"`
			Name     string  `json:"name"`
			Value    float64 `json:"value"`
			DataType string  `json:"dataType"`
		}{
			TraceID:  traceID,
			Name:     sc.Name,
			Value:    sc.Value,
			DataType: "NUMERIC",
		})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		reqCtx, cancel := context.WithTimeout(ctx, langfuseScoreHTTPTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, s.endpoint, bytes.NewReader(payload))
		if err != nil {
			cancel()
			if firstErr == nil {
				firstErr = fmt.Errorf("langfuse score request failed")
			}
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", s.authHeader)
		resp, err := s.client.Do(req)
		if err != nil {
			cancel()
			if firstErr == nil {
				firstErr = fmt.Errorf("langfuse score push failed: network error")
			}
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		cancel()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if firstErr == nil {
				firstErr = fmt.Errorf("langfuse score push returned status %d", resp.StatusCode)
			}
		}
	}
	return firstErr
}

// OnlineEvalTrajectory 是一次 AI 轮次的确定性轨迹健康指标（零模型调用开销）。
type OnlineEvalTrajectory struct {
	StepCount             int
	ToolErrorCount        int
	LoopDetected          bool
	ContextUtilizationPct float64
}

// AnalyzeOnlineTrajectory 从轮次消息轨迹中提取步数、工具报错数、重复工具调用循环与上下文占用率。
func AnalyzeOnlineTrajectory(messages []ai.Message, contextWindow int) OnlineEvalTrajectory {
	if contextWindow <= 0 {
		contextWindow = ai.DefaultContextWindow
	}
	var out OnlineEvalTrajectory
	seenCalls := map[string]int{}
	totalRunes := 0
	for _, m := range messages {
		totalRunes += utf8.RuneCountInString(m.Content)
		if m.Role == ai.RoleAssistant {
			out.StepCount++
		}
		if m.Role == ai.RoleTool && m.Failed {
			out.ToolErrorCount++
		}
		for _, call := range m.ToolCalls {
			totalRunes += utf8.RuneCountInString(call.Name) + utf8.RuneCountInString(call.Arguments)
			key := call.Name + "\x00" + canonicalToolArgs(call.Arguments)
			seenCalls[key]++
			if seenCalls[key] >= 2 {
				out.LoopDetected = true
			}
		}
	}
	pct := (float64(totalRunes) / float64(contextWindow)) * 100
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	out.ContextUtilizationPct = math.Round(pct*100) / 100
	return out
}

// canonicalToolArgs 把工具参数规整为稳定字符串，便于识别键序不同的重复相同调用。
func canonicalToolArgs(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return trimmed
	}
	normalized, err := json.Marshal(parsed)
	if err != nil {
		return trimmed
	}
	return string(normalized)
}

// OnlineEvalJob 描述一条异步在线抽样评测任务。
type OnlineEvalJob struct {
	TenantID      uuid.UUID
	StoreID       uuid.UUID
	BusinessDate  time.Time
	Now           time.Time
	TraceID       string
	Source        string
	Messages      []ai.Message
	ContextWindow int
}

// OnlineEvalTxFunc 在租户隔离事务内执行数据库访问。
type OnlineEvalTxFunc func(ctx context.Context, tenantID uuid.UUID, fn func(*dbgen.Queries) error) error

// OnlineEvaluator 管理有界异步队列与后台工作协程，在绝不阻塞对话和运行的前提下执行在线抽样评测。
type OnlineEvaluator struct {
	cfg        OnlineEvalConfig
	tx         OnlineEvalTxFunc
	judgeModel func() ai.Model
	limit      *aiusage.Limiter
	sink       OnlineScoreSink
	logger     *slog.Logger
	randFloat  func() float64

	queue     chan OnlineEvalJob
	startOnce sync.Once
	mu        sync.RWMutex
	closed    bool
	wg        sync.WaitGroup
	dropped   atomic.Int64
	enqueued  atomic.Int64
	processed atomic.Int64
}

// NewOnlineEvaluator 构造在线抽样评测器；cfg 未启用（采样率为 0）时返回 nil。
func NewOnlineEvaluator(cfg OnlineEvalConfig, pool *pgxpool.Pool, judgeModel func() ai.Model, sink OnlineScoreSink, logger *slog.Logger) *OnlineEvaluator {
	if !cfg.Enabled() || pool == nil {
		return nil
	}
	txFn := func(ctx context.Context, tenantID uuid.UUID, fn func(*dbgen.Queries) error) error {
		return db.InTenant(ctx, pool, tenantID, fn)
	}
	return NewOnlineEvaluatorWithTx(cfg, txFn, judgeModel, sink, logger)
}

// NewOnlineEvaluatorWithTx 使用自定义租户事务函数构造在线抽样评测器（便于单元测试注入）。
func NewOnlineEvaluatorWithTx(cfg OnlineEvalConfig, tx OnlineEvalTxFunc, judgeModel func() ai.Model, sink OnlineScoreSink, logger *slog.Logger) *OnlineEvaluator {
	if !cfg.Enabled() || tx == nil {
		return nil
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultOnlineEvalQueueSize
	}
	if cfg.Workers <= 0 {
		cfg.Workers = defaultOnlineEvalWorkers
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &OnlineEvaluator{
		cfg:        cfg,
		tx:         tx,
		judgeModel: judgeModel,
		sink:       sink,
		logger:     logger,
		randFloat:  rand.Float64,
		queue:      make(chan OnlineEvalJob, cfg.QueueSize),
	}
}

// SetLimiter 设置裁判模型使用的每日 AI 花费限制器；应与主模型共用同一实例，必须在 Start 之前调用。
func (e *OnlineEvaluator) SetLimiter(limit *aiusage.Limiter) {
	if e != nil {
		e.limit = limit
	}
}

// SetRandFloat 注入采样随机数源（测试用，必须在 Start 之前调用）。
func (e *OnlineEvaluator) SetRandFloat(fn func() float64) {
	if e == nil || fn == nil {
		return
	}
	e.randFloat = fn
}

// Start 启动后台评测协程（幂等）。
func (e *OnlineEvaluator) Start() {
	if e == nil {
		return
	}
	e.startOnce.Do(func() {
		for range e.cfg.Workers {
			e.wg.Add(1)
			go func() {
				defer e.wg.Done()
				for job := range e.queue {
					e.processJob(job)
				}
			}()
		}
	})
}

// Shutdown 关闭入队通道并等待队列中已入队的评测任务排空（受 ctx 超时限制）。
func (e *OnlineEvaluator) Shutdown(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	if !e.closed {
		e.closed = true
		close(e.queue)
	}
	e.mu.Unlock()

	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Dropped 返回因队列满或已关闭而丢弃的采样任务总数。
func (e *OnlineEvaluator) Dropped() int64 {
	if e == nil {
		return 0
	}
	return e.dropped.Load()
}

// Processed 返回已完成处理的采样任务总数。
func (e *OnlineEvaluator) Processed() int64 {
	if e == nil {
		return 0
	}
	return e.processed.Load()
}

// SampleAndEnqueue 按采样率决定是否抽样，命中后非阻塞入队；队列满时静默计数丢弃，绝不阻塞主流程。
func (e *OnlineEvaluator) SampleAndEnqueue(job OnlineEvalJob) bool {
	if e == nil || !e.cfg.Enabled() {
		return false
	}
	if e.cfg.SampleRate < 1.0 && e.randFloat() >= e.cfg.SampleRate {
		return false
	}
	// 拷贝消息切片，避免与主流程并发读写。
	job.Messages = slices.Clone(job.Messages)
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.closed {
		e.dropped.Add(1)
		return false
	}
	select {
	case e.queue <- job:
		e.enqueued.Add(1)
		return true
	default:
		e.dropped.Add(1)
		return false
	}
}

func (e *OnlineEvaluator) processJob(job OnlineEvalJob) {
	defer e.processed.Add(1)
	ctx, cancel := context.WithTimeout(context.Background(), defaultOnlineEvalJobTimeout)
	defer cancel()

	traj := AnalyzeOnlineTrajectory(job.Messages, job.ContextWindow)
	bdate := job.BusinessDate
	var judgedToday int64
	if err := e.tx(ctx, job.TenantID, func(q *dbgen.Queries) error {
		if bdate.IsZero() {
			day, err := settings.BusinessDate(ctx, q, job.StoreID, job.Now)
			if err != nil {
				return err
			}
			bdate = day
		}
		if e.cfg.JudgeEnabled {
			count, err := q.CountAIOnlineEvalsJudgedForDay(ctx, dbgen.CountAIOnlineEvalsJudgedForDayParams{
				StoreID:      job.StoreID,
				BusinessDate: pgtype.Date{Time: bdate, Valid: true},
			})
			if err != nil {
				return err
			}
			judgedToday = count
		}
		return nil
	}); err != nil {
		e.logger.Warn("store ai: online eval precheck failed", "store_id", job.StoreID, "err", err)
		return
	}

	var (
		faithfulness    *float64
		answerRelevancy *float64
		judgeModelName  string
		judgeStatus     = OnlineEvalJudgeSkipped
	)
	if e.cfg.JudgeEnabled && judgedToday < int64(e.cfg.DailyCap) && e.judgeModel != nil {
		if rawModel := e.judgeModel(); rawModel != nil {
			judgeModelName = e.cfg.JudgeModel
			if judgeModelName == "" {
				judgeModelName = ai.ModelName(rawModel)
			}
			scores, err := e.runJudge(ctx, job, rawModel)
			if err != nil {
				if errors.Is(err, ai.ErrDailyLimit) {
					judgeStatus = OnlineEvalJudgeSkipped
				} else {
					judgeStatus = OnlineEvalJudgeError
					e.logger.Warn("store ai: online eval judge failed", "store_id", job.StoreID, "source", job.Source, "err", err)
				}
			} else {
				judgeStatus = OnlineEvalJudgeOK
				faithfulness = &scores.Faithfulness
				answerRelevancy = &scores.AnswerRelevancy
			}
		}
	}

	if err := e.tx(ctx, job.TenantID, func(q *dbgen.Queries) error {
		return q.InsertAIOnlineEval(ctx, dbgen.InsertAIOnlineEvalParams{
			TenantID:              job.TenantID,
			StoreID:               job.StoreID,
			BusinessDate:          pgtype.Date{Time: bdate, Valid: true},
			TraceID:               job.TraceID,
			Source:                normalizeOnlineEvalSource(job.Source),
			SampleRate:            e.cfg.SampleRate,
			StepCount:             int32(traj.StepCount),
			ToolErrorCount:        int32(traj.ToolErrorCount),
			LoopDetected:          traj.LoopDetected,
			ContextUtilizationPct: traj.ContextUtilizationPct,
			Faithfulness:          faithfulness,
			AnswerRelevancy:       answerRelevancy,
			JudgeModel:            judgeModelName,
			JudgeStatus:           judgeStatus,
			CreatedAt:             timestamp(job.Now),
		})
	}); err != nil {
		e.logger.Warn("store ai: insert online eval failed", "store_id", job.StoreID, "err", err)
		return
	}

	if e.sink != nil && job.TraceID != "" && judgeStatus == OnlineEvalJudgeOK && faithfulness != nil && answerRelevancy != nil {
		scores := []OnlineScore{
			{Name: "faithfulness", Value: *faithfulness},
			{Name: "answer_relevancy", Value: *answerRelevancy},
		}
		if err := e.sink.PushScores(ctx, job.TraceID, scores); err != nil {
			e.logger.Warn("store ai: push online eval scores failed", "store_id", job.StoreID, "err", err)
		}
	}
}

type onlineJudgeScores struct {
	Faithfulness    float64
	AnswerRelevancy float64
}

// runJudge 严格先经 ai.Deidentify(exempt=nil) 去标识再调用裁判模型，确保顾客姓名、别名和手机号绝不离开本机。
func (e *OnlineEvaluator) runJudge(ctx context.Context, job OnlineEvalJob, rawModel ai.Model) (onlineJudgeScores, error) {
	book := onlineEvalCodeBook{
		tx:       e.tx,
		tenantID: job.TenantID,
		storeID:  job.StoreID,
	}
	// 硬护栏：exempt 必须为 nil，所有进入裁判模型的消息（含用户提问、工具结果与最终回复）一律强制去标识与手机号打码。
	safeModel := ai.Deidentify(rawModel, book, nil)
	tx := func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
		return e.tx(ctx, job.TenantID, fn)
	}
	judge := safeModel
	if e.limit != nil {
		judge = e.limit.Model(judge, tx, job.StoreID)
	}
	recorder := aiusage.TxRecorder(tx, e.logger)

	prompt := buildOnlineJudgePrompt(job.Messages)
	judgeCtx, cancel := context.WithTimeout(ai.WithJSONMode(ctx), defaultOnlineEvalJudgeTimeout)
	defer cancel()

	reply, err := ai.ChatRecorded(judgeCtx, judge, []ai.Message{
		{Role: ai.RoleSystem, Content: onlineJudgeSystemPrompt},
		{Role: ai.RoleUser, Content: prompt},
	}, nil, ai.ModelCall{
		TenantID: job.TenantID, StoreID: job.StoreID, RunKind: ai.RunKindOnlineEval, CalledAt: job.Now,
	}, recorder)
	if err != nil {
		return onlineJudgeScores{}, err
	}
	return parseOnlineJudgeScores(reply.Content)
}

const onlineJudgeSystemPrompt = `你是门店 AI 回答质量的离线评测裁判。根据给定的「用户请求」「工具返回上下文」和「AI 最终回答」，分别从 0.0 到 1.0 打分：
1. faithfulness（忠实度）：最终回答中的事实、数字和结论是否忠实于工具返回的上下文，没有编造未出现的信息；如果无需工具上下文即可回答且未编造，给 1.0。
2. answer_relevancy（回答相关性）：最终回答是否直接、清晰、完整地回应了用户的请求。

只输出合法的 JSON 对象，不要包含任何解释或多余文字，格式严格为：
{"faithfulness": 0.95, "answer_relevancy": 0.90}`

func buildOnlineJudgePrompt(messages []ai.Message) string {
	var userParts []string
	var contextParts []string
	var finalAnswer string
	for _, m := range messages {
		switch m.Role {
		case ai.RoleUser:
			if strings.HasPrefix(m.Content, aiconversations.EventPrefix) ||
				strings.HasPrefix(m.Content, aiconversations.PagePrefix) ||
				strings.HasPrefix(m.Content, ai.SummaryPrefix) {
				continue
			}
			if trimmed := strings.TrimSpace(m.Content); trimmed != "" {
				userParts = append(userParts, trimmed)
			}
		case ai.RoleTool:
			if trimmed := strings.TrimSpace(m.Content); trimmed != "" {
				contextParts = append(contextParts, trimmed)
			}
		case ai.RoleAssistant:
			if trimmed := strings.TrimSpace(m.Content); trimmed != "" {
				finalAnswer = trimmed
			}
		}
	}
	userText := truncateRunes(strings.Join(userParts, "\n"), onlineEvalMaxPromptRunes)
	ctxText := truncateRunes(strings.Join(contextParts, "\n---\n"), onlineEvalMaxContextRunes)
	ansText := truncateRunes(finalAnswer, onlineEvalMaxAnswerRunes)
	if userText == "" {
		userText = "（无用户文本）"
	}
	if ctxText == "" {
		ctxText = "（无工具返回上下文）"
	}
	if ansText == "" {
		ansText = "（无最终回答）"
	}
	return fmt.Sprintf("【用户请求】\n%s\n\n【工具返回上下文】\n%s\n\n【AI 最终回答】\n%s", userText, ctxText, ansText)
}

func parseOnlineJudgeScores(raw string) (onlineJudgeScores, error) {
	cleaned := strings.TrimSpace(raw)
	if strings.HasPrefix(cleaned, "```") {
		if idx := strings.IndexByte(cleaned, '\n'); idx >= 0 {
			cleaned = cleaned[idx+1:]
		}
		if end := strings.LastIndex(cleaned, "```"); end >= 0 {
			cleaned = cleaned[:end]
		}
		cleaned = strings.TrimSpace(cleaned)
	}
	var parsed struct {
		Faithfulness    *float64 `json:"faithfulness"`
		AnswerRelevancy *float64 `json:"answer_relevancy"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return onlineJudgeScores{}, fmt.Errorf("parse online judge json: %w", err)
	}
	if parsed.Faithfulness == nil || parsed.AnswerRelevancy == nil {
		return onlineJudgeScores{}, errors.New("online judge response missing faithfulness or answer_relevancy")
	}
	f, r := *parsed.Faithfulness, *parsed.AnswerRelevancy
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 1 ||
		math.IsNaN(r) || math.IsInf(r, 0) || r < 0 || r > 1 {
		return onlineJudgeScores{}, fmt.Errorf("online judge scores out of [0,1] range: faithfulness=%v relevancy=%v", f, r)
	}
	return onlineJudgeScores{
		Faithfulness:    math.Round(f*10000) / 10000,
		AnswerRelevancy: math.Round(r*10000) / 10000,
	}, nil
}

// onlineEvalCodeBook 是面向在线评测裁判的只读去标识账本：实现 ai.CodeBook 和 ai.StaffNameBook，
// 只查询本店顾客姓名、别名和员工名单并按确定性顺序分配临时代号，不写入 ai_customer_codes。
type onlineEvalCodeBook struct {
	tx       OnlineEvalTxFunc
	tenantID uuid.UUID
	storeID  uuid.UUID
}

func (b onlineEvalCodeBook) Resolve(ctx context.Context, ids []uuid.UUID, text string) ([]ai.CustomerCode, error) {
	var out []ai.CustomerCode
	err := b.tx(ctx, b.tenantID, func(q *dbgen.Queries) error {
		seen := make(map[uuid.UUID]bool, len(ids))
		var candidateIDs []uuid.UUID
		addID := func(id uuid.UUID) {
			if id == uuid.Nil || seen[id] {
				return
			}
			seen[id] = true
			candidateIDs = append(candidateIDs, id)
		}
		for _, id := range ids {
			addID(id)
		}
		named, err := q.ListCustomersNamedInText(ctx, dbgen.ListCustomersNamedInTextParams{StoreID: b.storeID, Body: text})
		if err != nil {
			return err
		}
		for _, row := range named {
			if row.Name != nil && ai.NameInText(text, *row.Name) {
				addID(row.ID)
			}
		}
		staffNames, err := q.ListStaffNames(ctx, b.storeID)
		if err != nil {
			return err
		}
		staffSet := make(map[string]bool, len(staffNames))
		for _, n := range staffNames {
			staffSet[strings.ToLower(strings.TrimSpace(n))] = true
		}
		aliased, err := q.ListCustomersAliasedInText(ctx, dbgen.ListCustomersAliasedInTextParams{StoreID: b.storeID, Body: text})
		if err != nil {
			return err
		}
		for _, row := range aliased {
			if !staffSet[strings.ToLower(row.Alias)] && ai.NameInText(text, row.Alias) {
				addID(row.CustomerID)
			}
		}
		if len(candidateIDs) == 0 {
			return nil
		}
		slices.SortFunc(candidateIDs, func(a, c uuid.UUID) int { return bytes.Compare(a[:], c[:]) })
		nameRows, err := q.ListCustomerNamesByIDs(ctx, dbgen.ListCustomerNamesByIDsParams{StoreID: b.storeID, Ids: candidateIDs})
		if err != nil {
			return err
		}
		names := make(map[uuid.UUID]string, len(nameRows))
		for _, row := range nameRows {
			if row.Name != nil {
				names[row.ID] = *row.Name
			} else {
				names[row.ID] = ""
			}
		}
		aliasRows, err := q.ListCustomerAliasesByIDs(ctx, dbgen.ListCustomerAliasesByIDsParams{StoreID: b.storeID, Ids: candidateIDs})
		if err != nil {
			return err
		}
		aliases := map[uuid.UUID][]string{}
		for _, row := range aliasRows {
			if staffSet[strings.ToLower(row.Alias)] {
				continue
			}
			aliases[row.CustomerID] = append(aliases[row.CustomerID], row.Alias)
		}
		idx := 0
		for _, id := range candidateIDs {
			name, ok := names[id]
			if !ok {
				continue
			}
			idx++
			out = append(out, ai.CustomerCode{
				ID:      id,
				Code:    ai.CustomerCodeFor(idx),
				Name:    name,
				Aliases: aliases[id],
			})
		}
		return nil
	})
	return out, err
}

func (b onlineEvalCodeBook) StaffNames(ctx context.Context) ([]string, error) {
	var names []string
	err := b.tx(ctx, b.tenantID, func(q *dbgen.Queries) error {
		var err error
		names, err = q.ListStaffNames(ctx, b.storeID)
		return err
	})
	return names, err
}

func normalizeOnlineEvalSource(source string) string {
	switch source {
	case OnlineEvalSourceChat, OnlineEvalSourceStoreRun, OnlineEvalSourceStaffRun:
		return source
	default:
		return OnlineEvalSourceChat
	}
}

func traceIDFromContext(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return sc.TraceID().String()
}

// chatTraceWithOnlineEval 复用原有对话追踪写入，并在轮次结束时非阻塞触发在线抽样评测。
func (r *Runner) chatTraceWithOnlineEval(ctx context.Context, in RunInput, conversationID uuid.UUID) ai.TraceFunc {
	base := r.chatTrace(in, conversationID)
	traceID := traceIDFromContext(ctx)
	return func(traceCtx context.Context, messages []ai.Message, runErr error) {
		base(traceCtx, messages, runErr)
		if r.OnlineEval == nil {
			return
		}
		r.OnlineEval.SampleAndEnqueue(OnlineEvalJob{
			TenantID:      in.TenantID,
			StoreID:       in.StoreID,
			Now:           in.Now,
			TraceID:       traceID,
			Source:        OnlineEvalSourceChat,
			Messages:      messages,
			ContextWindow: r.Compaction.Window,
		})
	}
}

// enqueueOnlineEvalRun 在后台运行（store_run / staff_run）结束后非阻塞触发在线抽样评测。
func (r *Runner) enqueueOnlineEvalRun(ctx context.Context, in RunInput, storeRun bool, businessDate time.Time, messages []ai.Message) {
	if r.OnlineEval == nil {
		return
	}
	source := OnlineEvalSourceStaffRun
	if storeRun {
		source = OnlineEvalSourceStoreRun
	}
	r.OnlineEval.SampleAndEnqueue(OnlineEvalJob{
		TenantID:      in.TenantID,
		StoreID:       in.StoreID,
		BusinessDate:  businessDate,
		Now:           in.Now,
		TraceID:       traceIDFromContext(ctx),
		Source:        source,
		Messages:      messages,
		ContextWindow: r.Compaction.Window,
	})
}
