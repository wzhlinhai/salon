package eval

import (
	"slices"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

// Percentiles 是一组数的 p50 和 p90（最近秩法，结果一定是样本里的某个值）；Cases 是参与计算的用例数。
type Percentiles struct {
	P50   int64 `json:"p50"`
	P90   int64 `json:"p90"`
	Cases int   `json:"cases"`
}

// LatencyReport 是一组用例的延迟聚合。每一项只算有数的用例，一条都没有时该项缺省；
// 离线回放没有真实耗时，首个回复和总时长缺省，模型调用次数是录像里的真实次数。
type LatencyReport struct {
	FirstReplyMS *Percentiles `json:"first_reply_ms,omitempty"`
	TotalMS      *Percentiles `json:"latency_ms,omitempty"`
	ModelCalls   *Percentiles `json:"model_calls,omitempty"`
}

// percentiles 返回 values 的 p50 和 p90；没有数时返回 nil。
func percentiles(values []int64) *Percentiles {
	if len(values) == 0 {
		return nil
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := func(p int) int64 {
		i := (p*len(sorted)+99)/100 - 1
		return sorted[max(i, 0)]
	}
	return &Percentiles{P50: rank(50), P90: rank(90), Cases: len(sorted)}
}

// casesLatency 汇总 results 的延迟；三项都没有数时返回 nil。
func casesLatency(results []CaseResult) *LatencyReport {
	var first, total, calls []int64
	for _, result := range results {
		if result.FirstReplyMS != nil {
			first = append(first, *result.FirstReplyMS)
		}
		if result.LatencyMS != nil {
			total = append(total, *result.LatencyMS)
		}
		if result.ModelCalls > 0 {
			calls = append(calls, int64(result.ModelCalls))
		}
	}
	out := LatencyReport{FirstReplyMS: percentiles(first), TotalMS: percentiles(total), ModelCalls: percentiles(calls)}
	if out == (LatencyReport{}) {
		return nil
	}
	return &out
}

// replyTimer 量一次对话的首个回复时间：第一段非空的流式回复文字到达的时刻；流重置后前面的文字作废，取重发后的第一段。
type replyTimer struct {
	now     func() time.Time
	started time.Time
	first   *time.Time
}

func newReplyTimer(now func() time.Time) *replyTimer {
	return &replyTimer{now: now, started: now()}
}

// Event 接收对话的流式事件，挂在 Chat.WithStream 上。
func (r *replyTimer) Event(event ai.StreamEvent) {
	switch event.Kind {
	case ai.StreamDelta:
		if r.first == nil && event.Text != "" {
			at := r.now()
			r.first = &at
		}
	case ai.StreamReset:
		r.first = nil
	case ai.StreamTool:
	}
}

// Finish 返回整次时长和首个回复时间；没有流式文字（模型不流式，或回复只在最后一次整段返回）时首个回复等于整次时长。
func (r *replyTimer) Finish() (total, first int64) {
	end := r.now()
	total = end.Sub(r.started).Milliseconds()
	first = total
	if r.first != nil {
		first = r.first.Sub(r.started).Milliseconds()
	}
	return total, first
}
