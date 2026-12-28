// Package metrics 提供零外部依赖的内部 Prometheus/OpenMetrics 指标采集与暴露器，
// 仅挂载在独立的 METRICS_ADDR 内部地址，绝不暴露于公网 HTTP 端口，所有标签低基数且零隐私。
package metrics

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const contentTypePrometheus = "text/plain; version=0.0.4; charset=utf-8"

var safeToolPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]{0,63}$`)

// maxToolLabelSeries 是进程内工具调用计数器的标签序列上限；超过后退化到 other，不能随模型输出无限增长。
const maxToolLabelSeries = 256

// PoolStats 表示数据库连接池的一组实时统计快照。
type PoolStats struct {
	AcquiredConns int32
	IdleConns     int32
	TotalConns    int32
	MaxConns      int32
}

type httpReqKey struct {
	method      string
	route       string
	statusClass string
}

type httpDurKey struct {
	method string
	route  string
}

type httpDurAgg struct {
	sumSeconds float64
	count      uint64
}

type toolCallKey struct {
	tool      string
	channel   string
	ok        string
	errorKind string
}

// Registry 保存进程内所有内部观测指标并输出 Prometheus 文本格式。
type Registry struct {
	mu              sync.RWMutex
	httpRequests    map[httpReqKey]uint64
	httpDurations   map[httpDurKey]*httpDurAgg
	sseStreams      map[string]int64
	sseEvictions    map[string]uint64
	sseSlowDrops    map[string]uint64
	toolCalls       map[toolCallKey]uint64
	aiCircuitState  map[string]int
	aiCircuitTrips  map[string]uint64
	aiCircuitReject map[string]uint64
	poolStats       func() PoolStats
	inboxQueueDepth atomic.Int64
	leaseLosses     atomic.Uint64
}

// New 创建一组独立的指标注册表（便于测试隔离）。
func New() *Registry {
	return &Registry{
		httpRequests:    map[httpReqKey]uint64{},
		httpDurations:   map[httpDurKey]*httpDurAgg{},
		sseStreams:      map[string]int64{},
		sseEvictions:    map[string]uint64{},
		sseSlowDrops:    map[string]uint64{},
		toolCalls:       map[toolCallKey]uint64{},
		aiCircuitState:  map[string]int{},
		aiCircuitTrips:  map[string]uint64{},
		aiCircuitReject: map[string]uint64{},
	}
}

var defaultRegistry = New()

// Default 返回进程默认的内部指标注册表。
func Default() *Registry { return defaultRegistry }

// SetDBPool 注册 pgxpool 连接池以实时导出连接池指标；传 nil 清除。
func (r *Registry) SetDBPool(pool *pgxpool.Pool) {
	if pool == nil {
		r.SetPoolStatsFunc(nil)
		return
	}
	r.SetPoolStatsFunc(func() PoolStats {
		st := pool.Stat()
		return PoolStats{
			AcquiredConns: st.AcquiredConns(),
			IdleConns:     st.IdleConns(),
			TotalConns:    st.TotalConns(),
			MaxConns:      st.MaxConns(),
		}
	})
}

// SetPoolStatsFunc 注册自定义连接池统计来源（测试可注入无数据库替身）。
func (r *Registry) SetPoolStatsFunc(fn func() PoolStats) {
	r.mu.Lock()
	r.poolStats = fn
	r.mu.Unlock()
}

// ObserveHTTP 记录一次 HTTP 请求的次数与耗时（RED 指标），路径自动归一化以防高基数和隐私泄漏。
func (r *Registry) ObserveHTTP(method, path string, status int, duration time.Duration) {
	m := normalizeMethod(method)
	route := NormalizeRoute(path, status)
	sc := statusClass(status)
	sec := duration.Seconds()
	if sec < 0 {
		sec = 0
	}

	r.mu.Lock()
	r.httpRequests[httpReqKey{method: m, route: route, statusClass: sc}]++
	dk := httpDurKey{method: m, route: route}
	agg := r.httpDurations[dk]
	if agg == nil {
		agg = &httpDurAgg{}
		r.httpDurations[dk] = agg
	}
	agg.sumSeconds += sec
	agg.count++
	r.mu.Unlock()
}

// IncSSEStream 将指定类型的活跃 SSE 连接数加一。
func (r *Registry) IncSSEStream(stream string) {
	s := normalizeStream(stream)
	r.mu.Lock()
	r.sseStreams[s]++
	r.mu.Unlock()
}

// DecSSEStream 将指定类型的活跃 SSE 连接数减一（不低于 0）。
func (r *Registry) DecSSEStream(stream string) {
	s := normalizeStream(stream)
	r.mu.Lock()
	if r.sseStreams[s] > 0 {
		r.sseStreams[s]--
	}
	r.mu.Unlock()
}

// IncSSEEviction 将指定类型 SSE 流因单 key 超限触发的最老连接驱逐次数加一。
func (r *Registry) IncSSEEviction(stream string) {
	s := normalizeStream(stream)
	r.mu.Lock()
	r.sseEvictions[s]++
	r.mu.Unlock()
}

// IncSSESlowDrop 将指定类型 SSE 流因慢消费者缓冲满被丢弃断开的次数加一。
func (r *Registry) IncSSESlowDrop(stream string) {
	s := normalizeStream(stream)
	r.mu.Lock()
	r.sseSlowDrops[s]++
	r.mu.Unlock()
}

// SetStoreAIInboxQueueDepth 更新最近一轮扫描看到的待处理收件箱队列深度。
func (r *Registry) SetStoreAIInboxQueueDepth(depth int64) {
	if depth < 0 {
		depth = 0
	}
	r.inboxQueueDepth.Store(depth)
}

// IncStoreAILeaseLoss 将 storeai 收件箱租约丢失计数加一。
func (r *Registry) IncStoreAILeaseLoss() {
	r.leaseLosses.Add(1)
}

// SetAICircuitState 更新指定上游 AI 模型熔断器的当前状态（0=closed, 1=half_open, 2=open）。
func (r *Registry) SetAICircuitState(name string, state int) {
	n := normalizeCircuitName(name)
	if state < 0 {
		state = 0
	} else if state > 2 {
		state = 2
	}
	r.mu.Lock()
	r.aiCircuitState[n] = state
	r.mu.Unlock()
}

// IncAICircuitTrip 将指定上游 AI 模型熔断器的触发熔断次数加一。
func (r *Registry) IncAICircuitTrip(name string) {
	n := normalizeCircuitName(name)
	r.mu.Lock()
	r.aiCircuitTrips[n]++
	r.mu.Unlock()
}

// IncAICircuitRejected 将指定上游 AI 模型熔断器的快速失败拒绝次数加一。
func (r *Registry) IncAICircuitRejected(name string) {
	n := normalizeCircuitName(name)
	r.mu.Lock()
	r.aiCircuitReject[n]++
	r.mu.Unlock()
}

// ObserveToolCall 记录一次 AI 工具调用的成功/失败和错误分类计数。
func (r *Registry) ObserveToolCall(tool, channel string, ok bool, errorKind string) {
	t := sanitizeToolName(tool)
	ch := normalizeChannel(channel)
	okStr := "false"
	ek := normalizeErrorKind(errorKind)
	if ok {
		okStr = "true"
		ek = "none"
	}
	r.mu.Lock()
	key := toolCallKey{tool: t, channel: ch, ok: okStr, errorKind: ek}
	if _, exists := r.toolCalls[key]; !exists && len(r.toolCalls) >= maxToolLabelSeries {
		key = toolCallKey{tool: "other", channel: ch, ok: okStr, errorKind: ek}
		if _, exists := r.toolCalls[key]; !exists && len(r.toolCalls) >= maxToolLabelSeries {
			r.mu.Unlock()
			return
		}
	}
	r.toolCalls[key]++
	r.mu.Unlock()
}

// Handler 返回暴露 Prometheus 文本格式的 http.Handler（仅允许 GET/HEAD）。
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", contentTypePrometheus)
		w.WriteHeader(http.StatusOK)
		if req.Method == http.MethodHead {
			return
		}
		_ = r.WritePrometheus(w)
	})
}

// WritePrometheus 以 Prometheus 0.0.4 文本格式写出全部当前指标（按键排序，确定性输出）。
func (r *Registry) WritePrometheus(w io.Writer) error {
	var b strings.Builder

	// Snapshot mutable maps under read lock.
	r.mu.RLock()
	httpReqs := make([]struct {
		k httpReqKey
		v uint64
	}, 0, len(r.httpRequests))
	for k, v := range r.httpRequests {
		httpReqs = append(httpReqs, struct {
			k httpReqKey
			v uint64
		}{k: k, v: v})
	}
	httpDurs := make([]struct {
		k httpDurKey
		v httpDurAgg
	}, 0, len(r.httpDurations))
	for k, v := range r.httpDurations {
		httpDurs = append(httpDurs, struct {
			k httpDurKey
			v httpDurAgg
		}{k: k, v: *v})
	}
	sseKeys := make([]string, 0, len(r.sseStreams))
	sseVals := make(map[string]int64, len(r.sseStreams))
	for k, v := range r.sseStreams {
		sseKeys = append(sseKeys, k)
		sseVals[k] = v
	}
	sseEvictKeys := make([]string, 0, len(r.sseEvictions))
	sseEvictVals := make(map[string]uint64, len(r.sseEvictions))
	for k, v := range r.sseEvictions {
		sseEvictKeys = append(sseEvictKeys, k)
		sseEvictVals[k] = v
	}
	sseDropKeys := make([]string, 0, len(r.sseSlowDrops))
	sseDropVals := make(map[string]uint64, len(r.sseSlowDrops))
	for k, v := range r.sseSlowDrops {
		sseDropKeys = append(sseDropKeys, k)
		sseDropVals[k] = v
	}
	toolRows := make([]struct {
		k toolCallKey
		v uint64
	}, 0, len(r.toolCalls))
	for k, v := range r.toolCalls {
		toolRows = append(toolRows, struct {
			k toolCallKey
			v uint64
		}{k: k, v: v})
	}
	circuitStateKeys := make([]string, 0, len(r.aiCircuitState))
	circuitStateVals := make(map[string]int, len(r.aiCircuitState))
	for k, v := range r.aiCircuitState {
		circuitStateKeys = append(circuitStateKeys, k)
		circuitStateVals[k] = v
	}
	circuitTripKeys := make([]string, 0, len(r.aiCircuitTrips))
	circuitTripVals := make(map[string]uint64, len(r.aiCircuitTrips))
	for k, v := range r.aiCircuitTrips {
		circuitTripKeys = append(circuitTripKeys, k)
		circuitTripVals[k] = v
	}
	circuitRejectKeys := make([]string, 0, len(r.aiCircuitReject))
	circuitRejectVals := make(map[string]uint64, len(r.aiCircuitReject))
	for k, v := range r.aiCircuitReject {
		circuitRejectKeys = append(circuitRejectKeys, k)
		circuitRejectVals[k] = v
	}
	poolFn := r.poolStats
	r.mu.RUnlock()

	sort.Slice(httpReqs, func(i, j int) bool {
		a, c := httpReqs[i].k, httpReqs[j].k
		if a.method != c.method {
			return a.method < c.method
		}
		if a.route != c.route {
			return a.route < c.route
		}
		return a.statusClass < c.statusClass
	})
	sort.Slice(httpDurs, func(i, j int) bool {
		a, c := httpDurs[i].k, httpDurs[j].k
		if a.method != c.method {
			return a.method < c.method
		}
		return a.route < c.route
	})
	slices.Sort(sseKeys)
	slices.Sort(sseEvictKeys)
	slices.Sort(sseDropKeys)
	slices.Sort(circuitStateKeys)
	slices.Sort(circuitTripKeys)
	slices.Sort(circuitRejectKeys)
	sort.Slice(toolRows, func(i, j int) bool {
		a, c := toolRows[i].k, toolRows[j].k
		if a.tool != c.tool {
			return a.tool < c.tool
		}
		if a.channel != c.channel {
			return a.channel < c.channel
		}
		if a.ok != c.ok {
			return a.ok < c.ok
		}
		return a.errorKind < c.errorKind
	})

	// 1. HTTP RED counters & duration sums
	b.WriteString("# HELP salon_http_requests_total Total HTTP requests handled by salon-backend.\n")
	b.WriteString("# TYPE salon_http_requests_total counter\n")
	for _, row := range httpReqs {
		fmt.Fprintf(&b, "salon_http_requests_total{method=\"%s\",route=\"%s\",status_class=\"%s\"} %d\n",
			escapeLabel(row.k.method), escapeLabel(row.k.route), escapeLabel(row.k.statusClass), row.v)
	}

	b.WriteString("# HELP salon_http_request_duration_seconds_sum Cumulative HTTP request duration in seconds.\n")
	b.WriteString("# TYPE salon_http_request_duration_seconds_sum counter\n")
	for _, row := range httpDurs {
		fmt.Fprintf(&b, "salon_http_request_duration_seconds_sum{method=\"%s\",route=\"%s\"} %s\n",
			escapeLabel(row.k.method), escapeLabel(row.k.route), strconv.FormatFloat(row.v.sumSeconds, 'f', 6, 64))
	}

	b.WriteString("# HELP salon_http_request_duration_seconds_count Total HTTP requests observed for duration.\n")
	b.WriteString("# TYPE salon_http_request_duration_seconds_count counter\n")
	for _, row := range httpDurs {
		fmt.Fprintf(&b, "salon_http_request_duration_seconds_count{method=\"%s\",route=\"%s\"} %d\n",
			escapeLabel(row.k.method), escapeLabel(row.k.route), row.v.count)
	}

	// 2. pgxpool gauges
	var ps PoolStats
	if poolFn != nil {
		ps = poolFn()
	}
	b.WriteString("# HELP salon_db_pool_acquired_conns Currently acquired pgxpool connections.\n")
	b.WriteString("# TYPE salon_db_pool_acquired_conns gauge\n")
	fmt.Fprintf(&b, "salon_db_pool_acquired_conns %d\n", ps.AcquiredConns)

	b.WriteString("# HELP salon_db_pool_idle_conns Currently idle pgxpool connections.\n")
	b.WriteString("# TYPE salon_db_pool_idle_conns gauge\n")
	fmt.Fprintf(&b, "salon_db_pool_idle_conns %d\n", ps.IdleConns)

	b.WriteString("# HELP salon_db_pool_total_conns Total pgxpool connections.\n")
	b.WriteString("# TYPE salon_db_pool_total_conns gauge\n")
	fmt.Fprintf(&b, "salon_db_pool_total_conns %d\n", ps.TotalConns)

	b.WriteString("# HELP salon_db_pool_max_conns Configured maximum pgxpool connections.\n")
	b.WriteString("# TYPE salon_db_pool_max_conns gauge\n")
	fmt.Fprintf(&b, "salon_db_pool_max_conns %d\n", ps.MaxConns)

	// 3. Active SSE streams, evictions & slow drops
	b.WriteString("# HELP salon_sse_active_streams Currently active SSE streams.\n")
	b.WriteString("# TYPE salon_sse_active_streams gauge\n")
	for _, k := range sseKeys {
		fmt.Fprintf(&b, "salon_sse_active_streams{stream=\"%s\"} %d\n", escapeLabel(k), sseVals[k])
	}

	b.WriteString("# HELP salon_sse_evictions_total Total SSE connections evicted due to per-key limit.\n")
	b.WriteString("# TYPE salon_sse_evictions_total counter\n")
	for _, k := range sseEvictKeys {
		fmt.Fprintf(&b, "salon_sse_evictions_total{stream=\"%s\"} %d\n", escapeLabel(k), sseEvictVals[k])
	}

	b.WriteString("# HELP salon_sse_slow_drops_total Total slow SSE consumers dropped due to full buffer.\n")
	b.WriteString("# TYPE salon_sse_slow_drops_total counter\n")
	for _, k := range sseDropKeys {
		fmt.Fprintf(&b, "salon_sse_slow_drops_total{stream=\"%s\"} %d\n", escapeLabel(k), sseDropVals[k])
	}

	// 4. StoreAI queue depth & lease losses
	b.WriteString("# HELP salon_storeai_inbox_queue_depth Inboxes with pending storeai events observed in the latest round.\n")
	b.WriteString("# TYPE salon_storeai_inbox_queue_depth gauge\n")
	fmt.Fprintf(&b, "salon_storeai_inbox_queue_depth %d\n", r.inboxQueueDepth.Load())

	b.WriteString("# HELP salon_storeai_lease_losses_total Total storeai inbox lease loss occurrences.\n")
	b.WriteString("# TYPE salon_storeai_lease_losses_total counter\n")
	fmt.Fprintf(&b, "salon_storeai_lease_losses_total %d\n", r.leaseLosses.Load())

	// 5. AI tool calls & error counters
	b.WriteString("# HELP salon_ai_tool_calls_total Total AI tool invocations partitioned by tool, channel, ok, and error_kind.\n")
	b.WriteString("# TYPE salon_ai_tool_calls_total counter\n")
	for _, row := range toolRows {
		fmt.Fprintf(&b, "salon_ai_tool_calls_total{channel=\"%s\",error_kind=\"%s\",ok=\"%s\",tool=\"%s\"} %d\n",
			escapeLabel(row.k.channel), escapeLabel(row.k.errorKind), escapeLabel(row.k.ok), escapeLabel(row.k.tool), row.v)
	}

	// 6. AI upstream circuit breaker state & counters
	b.WriteString("# HELP salon_ai_circuit_state Current AI upstream circuit breaker state (0=closed, 1=half_open, 2=open).\n")
	b.WriteString("# TYPE salon_ai_circuit_state gauge\n")
	for _, k := range circuitStateKeys {
		fmt.Fprintf(&b, "salon_ai_circuit_state{name=\"%s\"} %d\n", escapeLabel(k), circuitStateVals[k])
	}

	b.WriteString("# HELP salon_ai_circuit_trips_total Total times the AI upstream circuit breaker opened.\n")
	b.WriteString("# TYPE salon_ai_circuit_trips_total counter\n")
	for _, k := range circuitTripKeys {
		fmt.Fprintf(&b, "salon_ai_circuit_trips_total{name=\"%s\"} %d\n", escapeLabel(k), circuitTripVals[k])
	}

	b.WriteString("# HELP salon_ai_circuit_rejected_total Total AI model calls fast-failed by the circuit breaker.\n")
	b.WriteString("# TYPE salon_ai_circuit_rejected_total counter\n")
	for _, k := range circuitRejectKeys {
		fmt.Fprintf(&b, "salon_ai_circuit_rejected_total{name=\"%s\"} %d\n", escapeLabel(k), circuitRejectVals[k])
	}

	_, err := io.WriteString(w, b.String())
	return err
}

// NormalizeRoute 将请求路径折叠为低基数、零隐私的指标路由标签：
// 未知 404 路径折叠为 "other"；路径中的 UUID 段折叠为 ":id"。
func NormalizeRoute(path string, status int) string {
	if status == http.StatusNotFound {
		return "other"
	}
	switch path {
	case "/livez", "/readyz", "/healthz", "/openapi.json", "/dev/clock",
		"/api/auth/login", "/api/customer/login", "/api/ai/inbox/stream":
		return path
	}
	if strings.HasPrefix(path, "/api/ops/") {
		op := strings.TrimPrefix(path, "/api/ops/")
		if safeToolPattern.MatchString(op) {
			return "/api/ops/" + op
		}
		return "/api/ops/:invalid"
	}
	if strings.HasPrefix(path, "/api/") {
		parts := strings.Split(path, "/")
		for i, p := range parts {
			if _, err := uuid.Parse(p); err == nil {
				parts[i] = ":id"
			} else if len(p) > 32 {
				parts[i] = ":param"
			}
		}
		return strings.Join(parts, "/")
	}
	return "other"
}

func normalizeMethod(method string) string {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
		return strings.ToUpper(strings.TrimSpace(method))
	default:
		return "OTHER"
	}
}

func statusClass(status int) string {
	switch {
	case status >= 200 && status < 300:
		return "2xx"
	case status >= 300 && status < 400:
		return "3xx"
	case status >= 400 && status < 500:
		return "4xx"
	case status >= 500 && status < 600:
		return "5xx"
	default:
		return "other"
	}
}

func normalizeStream(stream string) string {
	switch stream {
	case "inbox", "chat":
		return stream
	default:
		return "other"
	}
}

func normalizeCircuitName(name string) string {
	switch name {
	case "primary", "judge":
		return name
	default:
		return "other"
	}
}

func normalizeChannel(ch string) string {
	switch ch {
	case "ai_chat", "storeai":
		return ch
	default:
		return "other"
	}
}

func normalizeErrorKind(kind string) string {
	switch kind {
	case "none", "rule", "validation", "permission", "timeout", "internal":
		return kind
	default:
		return "internal"
	}
}

func sanitizeToolName(tool string) string {
	if safeToolPattern.MatchString(tool) {
		return tool
	}
	return "other"
}

func escapeLabel(v string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return r.Replace(v)
}
