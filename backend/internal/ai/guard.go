package ai

import (
	"context"
	"sync"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 软收尾的原因（Guard.Reason）：时间快到了、同样的查询在打转、这次的花费预算用完了。
const (
	WrapUpTime   = "time"
	WrapUpLoop   = "loop"
	WrapUpBudget = "budget"
)

// NoticePrefix 是运行自己追加给模型的提醒（user 消息）的固定开头：数轮次、认出「这不是要办的事」时据此判断。
const NoticePrefix = "【提醒】"

const (
	// CycleWindow 是找来回打转时看最近几次调用：A,B,A,B（周期 2）和 A,B,C,A,B,C（周期 3）都正好落在 6 次里。
	CycleWindow = 6
	// MaxReadRepeats 是同一个只读调用（工具名加参数）在一次运行里最多几次不算打转：第 2 次不执行、直接给上次的结果，第 3 次进软收尾。
	MaxReadRepeats = 3
	// RepeatedReadNotice 接在重复的只读调用返回的上次结果后面，告诉模型没有重新查。
	RepeatedReadNotice = "（这个刚查过，结果同上）"
	// WrapUpMarginCap 是员工对话的收尾余量上限：对话总期限只有 AskTimeout，余量不能占掉一半以上。
	WrapUpMarginCap = 30 * time.Second
)

// GuardConfig 是一次运行的护栏参数；零值表示都不查。
type GuardConfig struct {
	// Margin 是收尾余量：离运行期限不到这么久就进软收尾；0 表示不按时间收尾。
	Margin time.Duration
	// Budget 是这次运行的花费预算，单位同 Cost（1e-10 元）；0 表示不查预算。
	Budget int64
	// Cost 把一次模型调用的用量换成花费；没配单价的模型返回 false（不计入，没配单价就不查预算）。
	Cost func(model string, usage *Usage) (cost int64, ok bool)
	// Clock 是算剩余时间用的时钟，nil 表示 time.Now；测试注入假时钟，不真等。
	Clock func() time.Time
	// ReadOnly 报告一个工具是不是只读工具：只读调用重复时返回上次结果，写和起草工具不缓存。
	ReadOnly func(name string) bool
	// Mutates 报告一个工具成功后会不会改变之后读到的数据（写、起草、写记忆）：会就让已存的只读结果作废；nil 表示所有非只读工具都算。
	Mutates func(name string) bool
	// NoLoopCheck 关掉来回打转检测和重复只读调用的拦截（loop-guard 约束被关）：BeforeCall 什么都不记、不拦；时间和花费的收尾照旧。
	NoLoopCheck bool
}

// Guard 是一次运行（或一个子运行）的护栏状态：软收尾的原因、花费累计、只读调用的结果缓存和来回打转的检测。
// 它不结束循环，也不设次数上限：进了软收尾由调用方决定怎么让模型收尾（只给收尾工具、追加提醒）。
// 所有方法都容忍 nil，没有护栏的调用方（评测、测试）照常跑。
type Guard struct {
	cfg GuardConfig

	mu           sync.Mutex
	reason       string
	noticed      bool
	loopDetected bool
	spent        int64
	cache        map[string]string
	counts       map[string]int
	recent       []string
}

// NewGuard 按 cfg 新建一个护栏。
func NewGuard(cfg GuardConfig) *Guard {
	return &Guard{cfg: cfg, cache: map[string]string{}, counts: map[string]int{}}
}

// Reason 返回进软收尾的原因（WrapUpTime、WrapUpLoop、WrapUpBudget）；还没进返回空。
func (g *Guard) Reason() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reason
}

// LoopDetected 报告本次运行期间是否触发过来回打转或重复只读调用上限。
func (g *Guard) LoopDetected() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.loopDetected || g.reason == WrapUpLoop
}

// Enter 进软收尾；已经进了就保持第一个原因。
func (g *Guard) Enter(reason string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reason == "" {
		g.reason = reason
	}
}

// Spent 返回这次运行已经花的估算花费（含子运行），单位同 GuardConfig.Cost。
func (g *Guard) Spent() int64 {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.spent
}

// Margin 返回收尾余量。
func (g *Guard) Margin() time.Duration {
	if g == nil {
		return 0
	}
	return g.cfg.Margin
}

// Now 返回护栏用的时钟的当前时刻。
func (g *Guard) Now() time.Time {
	if g == nil || g.cfg.Clock == nil {
		return time.Now() //nolint:forbidigo // 比较的是 ctx 的真实期限，不是业务时刻。
	}
	return g.cfg.Clock()
}

// Remaining 返回离 ctx 期限还有多久；ctx 没有期限时 ok 为 false。
func (g *Guard) Remaining(ctx context.Context) (time.Duration, bool) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0, false
	}
	return deadline.Sub(g.Now()), true
}

// Recorder 包一层记账函数：每次成功带用量的调用先按单价累计到这次运行的花费，再交给 next（可以为 nil）。
// 子运行的调用经父运行的记账函数记，所以也累计进父运行。
func (g *Guard) Recorder(next CallRecorder) CallRecorder {
	if g == nil || g.cfg.Cost == nil {
		return next
	}
	return func(ctx context.Context, call ModelCall) {
		if call.OK && call.Usage != nil {
			if cost, ok := g.cfg.Cost(call.Model, call.Usage); ok {
				g.mu.Lock()
				g.spent += cost
				g.mu.Unlock()
			}
		}
		if next != nil {
			next(ctx, call)
		}
	}
}

// Check 在每次调模型前看时间和预算：离期限不到余量、花费到了预算就进软收尾；返回当前的原因（可能早就进了）。
func (g *Guard) Check(ctx context.Context) string {
	if g == nil {
		return ""
	}
	if g.cfg.Margin > 0 {
		if left, ok := g.Remaining(ctx); ok && left < g.cfg.Margin {
			g.Enter(WrapUpTime)
		}
	}
	if g.cfg.Budget > 0 && g.cfg.Cost != nil && g.Spent() >= g.cfg.Budget {
		g.Enter(WrapUpBudget)
	}
	return g.Reason()
}

// Notice 返回进软收尾后要追加给模型的提醒（文字由 text 按原因给）；每次软收尾只返回一次，没进或已提醒过返回 false。
func (g *Guard) Notice(text func(reason string) string) (string, bool) {
	if g == nil {
		return "", false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reason == "" || g.noticed {
		return "", false
	}
	g.noticed = true
	return text(g.reason), true
}

// BeforeCall 在执行一次工具调用前调用：先把它记进最近的调用，来回打转就进软收尾（loop）；
// 只读调用在这次运行里第 2 次出现且上次成功了，返回上次的结果（replay 为 true，调用方不再执行）；第 3 次起进软收尾（loop）。
func (g *Guard) BeforeCall(call ToolCall) (text string, replay bool) {
	if g == nil || g.cfg.NoLoopCheck {
		return "", false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	key := CallKey(call)
	g.recent = append(g.recent, key)
	if len(g.recent) > CycleWindow {
		g.recent = g.recent[len(g.recent)-CycleWindow:]
	}
	if cyclic(g.recent) {
		g.loopDetected = true
		if g.reason == "" {
			g.reason = WrapUpLoop
		}
	}
	if !g.readOnly(call.Name) {
		return "", false
	}
	g.counts[key]++
	if g.counts[key] >= MaxReadRepeats {
		g.loopDetected = true
		if g.reason == "" {
			g.reason = WrapUpLoop
		}
	}
	if g.counts[key] >= 2 {
		if previous, ok := g.cache[key]; ok {
			return previous + RepeatedReadNotice, true
		}
	}
	return "", false
}

// AfterCall 在每个调用有了结果后调用：执行成功的只读调用把结果存下（给重复的调用返回）；
// 执行成功的写和起草调用让之前存的结果、计数和最近的调用作废（数据变了，再读一次是正当的，之前的调用序列也不算打转）。
func (g *Guard) AfterCall(call ToolCall, result *ToolResult) {
	if g == nil || result.Blocked || result.Err != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.readOnly(call.Name) {
		g.cache[CallKey(call)] = result.Text
		return
	}
	if g.cfg.Mutates != nil && !g.cfg.Mutates(call.Name) {
		return
	}
	clear(g.cache)
	clear(g.counts)
	g.recent = nil
}

// Reset 清掉只读结果缓存、重复计数和最近的调用：上下文压缩后旧结果已不在模型眼前，再查一次是正当的。
func (g *Guard) Reset() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.cache)
	clear(g.counts)
	g.recent = nil
}

func (g *Guard) readOnly(name string) bool {
	return g.cfg.ReadOnly != nil && g.cfg.ReadOnly(name)
}

// cyclic 报告最近的调用是不是正好重复了两遍同一段（周期 2 或 3，段里至少两种不同的调用）：A,B,A,B 或 A,B,C,A,B,C。
func cyclic(recent []string) bool {
	for period := 2; period <= CycleWindow/2; period++ {
		if len(recent) < 2*period {
			continue
		}
		tail := recent[len(recent)-2*period:]
		same, distinct := true, false
		for i := 0; i < period; i++ {
			if tail[i] != tail[i+period] {
				same = false
				break
			}
			if tail[i] != tail[0] {
				distinct = true
			}
		}
		if same && distinct {
			return true
		}
	}
	return false
}

// EndingFilter 返回只留下名字在 keep 里的工具；软收尾后发给模型的工具列表就是它。
func EndingFilter(tools []ops.Tool, keep map[string]bool) []ops.Tool {
	out := make([]ops.Tool, 0, len(keep))
	for _, tool := range tools {
		if keep[tool.Name] {
			out = append(out, tool)
		}
	}
	return out
}

// WrapUpReasonText 是进软收尾的原因写给模型看的短句。
func WrapUpReasonText(reason string) string {
	switch reason {
	case WrapUpLoop:
		return "同样的查询在打转"
	case WrapUpBudget:
		return "这次的花费预算用完了"
	default:
		return "时间快到了"
	}
}

// ConversationWrapUpNotice 是员工对话进软收尾后追加给模型的提醒：对话没有结束工具，只能直接回复，开头标明没查完。
func ConversationWrapUpNotice(reason string) string {
	return NoticePrefix + WrapUpReasonText(reason) + "，现在收尾：不要再调工具，直接用平实的话回复，开头写「" + ConversationIncompletePrefix + "」，接着说已经查到的。"
}

// ConversationIncompletePrefix 是员工对话进软收尾后回复的开头。
const ConversationIncompletePrefix = "这次没查完，先说到这里："

// WrapUpToolBlocked 是软收尾后模型还调了收尾工具以外的工具时，这次调用的结果。
const WrapUpToolBlocked = "已经在收尾，这个工具不能再用"
