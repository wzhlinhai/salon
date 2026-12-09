package aiusage

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// limitRefresh 是每日上限缓存最久用多久才重新查库：本店当前营业日已花的钱、上限设置都按这个间隔刷新，
// 所以上限最多被并发调用超出「一分钟内别处记的量」，设置改动最多一分钟后生效。
const limitRefresh = time.Minute

// Limiter 是每日 AI 花费上限的检查（工单 #463）：每次调模型前问它本店当前营业日的估算花费到没到上限设置，
// 到了就返回 ai.DailyLimitError，模型不调。已花的钱按门店缓存在进程内，不扫全天明细：
// 缓存超过一分钟、或跨过营业日终点时用一条聚合查询刷新，每次调用成功后把这次的花费加上去。
// 口径同用量页：营业日起止照 settings.BusinessDayDeadlines，花费照 Prices.Cost，没配单价的模型不计入。
type Limiter struct {
	prices Prices
	now    func() time.Time

	mu     sync.Mutex
	stores map[uuid.UUID]*dayUsage
}

// dayUsage 是一家门店当前营业日的缓存。
type dayUsage struct {
	mu          sync.Mutex
	loaded      bool
	refreshedAt time.Time
	limitYuan   int
	day         time.Time
	start, end  time.Time
	// spent 是已花的估算花费，1e-10 元为单位（同 Prices.Cost）。
	spent int64
}

// NewLimiter 返回按 prices 估算花费的上限检查；now 是它的时钟（生产传 time.Now，测试传假时钟）。
func NewLimiter(prices Prices, now func() time.Time) *Limiter {
	return &Limiter{prices: prices, now: now, stores: map[uuid.UUID]*dayUsage{}}
}

// Model 返回 inner 的包装：每次 Chat 前先检查上限，到了就返回 ai.DailyLimitError、不调 inner；
// 调用成功后把这次的估算花费加进缓存。inner 为 nil 时返回 nil。tx 是读设置和用量用的租户事务。
func (l *Limiter) Model(inner ai.Model, tx Tx, storeID uuid.UUID) ai.Model {
	if inner == nil {
		return nil
	}
	return gatedModel{inner: inner, limiter: l, tx: tx, storeID: storeID}
}

type gatedModel struct {
	inner   ai.Model
	limiter *Limiter
	tx      Tx
	storeID uuid.UUID
}

// Chat 先过上限检查再调内部模型。
func (g gatedModel) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	if err := g.limiter.check(ctx, g.tx, g.storeID); err != nil {
		return ai.Message{}, err
	}
	message, err := g.inner.Chat(ctx, messages, tools)
	if err == nil {
		g.limiter.add(g.storeID, ai.ModelName(g.inner), message.Usage)
	}
	return message, err
}

// ModelName 返回内部模型的名字，让用量记录认得出它。
func (g gatedModel) ModelName() string { return ai.ModelName(g.inner) }

func (l *Limiter) usage(storeID uuid.UUID) *dayUsage {
	l.mu.Lock()
	defer l.mu.Unlock()
	u := l.stores[storeID]
	if u == nil {
		u = &dayUsage{}
		l.stores[storeID] = u
	}
	return u
}

// check 在缓存过期或跨过营业日终点时刷新，已花的钱到上限就返回 *ai.DailyLimitError；上限为 0 不拦。
func (l *Limiter) check(ctx context.Context, tx Tx, storeID uuid.UUID) error {
	u := l.usage(storeID)
	u.mu.Lock()
	defer u.mu.Unlock()
	now := l.now()
	if !u.loaded || now.Sub(u.refreshedAt) >= limitRefresh || now.Before(u.refreshedAt) || !now.Before(u.end) || now.Before(u.start) {
		if err := u.refresh(ctx, tx, storeID, now, l.prices); err != nil {
			return err
		}
	}
	if u.limitYuan > 0 && u.spent >= int64(u.limitYuan)*costScale {
		return &ai.DailyLimitError{LimitYuan: u.limitYuan, Day: u.day}
	}
	return nil
}

// add 把一次成功调用的估算花费加进缓存；缓存还没载入、没配单价时不加（载入时会从库里算）。
func (l *Limiter) add(storeID uuid.UUID, model string, usage *ai.Usage) {
	cost, ok := l.prices.Cost(model, callTokens(usage))
	if !ok {
		return
	}
	u := l.usage(storeID)
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.loaded {
		u.spent += cost
	}
}

// CostPerCent 是 1 分钱对应的花费整数（Prices.Cost 的单位 1e-10 元）：运行预算按分设置，换成花费整数再比。
const CostPerCent = costScale / 100

// CallCost 返回一次模型调用的估算花费（1e-10 元），口径同每日上限和用量页；没配单价的模型返回 false。
func (p Prices) CallCost(model string, usage *ai.Usage) (int64, bool) {
	return p.Cost(model, callTokens(usage))
}

// Cost 返回一次模型调用的估算花费（1e-10 元）；没配单价的模型返回 false。单次运行的预算（ai.Guard）用它累计花费。
func (l *Limiter) Cost(model string, usage *ai.Usage) (int64, bool) {
	if l == nil {
		return 0, false
	}
	return l.prices.CallCost(model, usage)
}

// callTokens 把一次调用的用量换成和记账、汇总一致的口径：未知项当 0，缓存命中只在输入已知时算且不超过输入。
func callTokens(usage *ai.Usage) Tokens {
	var t Tokens
	if usage == nil {
		return t
	}
	input, cached, output := nonNegative(usage.InputTokens), nonNegative(usage.CachedInputTokens), nonNegative(usage.OutputTokens)
	if input != nil {
		t.Input = *input
		if cached != nil {
			t.Cached = min(*cached, *input)
		}
	}
	if output != nil {
		t.Output = *output
	}
	return t
}

// dayFigures 是一家门店当前营业日的上限设置、起止和已花的估算花费。
type dayFigures struct {
	limitYuan  int
	day        time.Time
	start, end time.Time
	// spent 同 dayUsage.spent；上限为 0 时不查，是 0。
	spent int64
}

// readDay 读 now 所在营业日的上限设置、起止和已花的钱；上限为 0 时不查用量。
// 每日上限检查（refresh）和周期告警（SpentToday）读同一份，口径只有一处。
func readDay(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, prices Prices) (dayFigures, error) {
	var out dayFigures
	day, rules, err := settings.CurrentRules(ctx, q, storeID, now)
	if err != nil {
		return out, err
	}
	out.day, out.limitYuan = day, rules.AIDailyCostLimitYuan()
	// 营业日 D 从 D-1 的结束时刻起、到 D 的结束时刻止，同用量页。
	deadlines, err := settings.BusinessDayDeadlines(ctx, q, storeID, []time.Time{day.AddDate(0, 0, -1), day})
	if err != nil {
		return out, err
	}
	out.start, out.end = deadlines[0], deadlines[1]
	if out.limitYuan == 0 {
		return out, nil
	}
	out.spent, err = spentBetween(ctx, q, prices, storeID, out.start, out.end)
	return out, err
}

// refresh 重新读上限设置、当前营业日起止和已花的钱；上限为 0 时不查用量。出错时缓存保持原样。
func (u *dayUsage) refresh(ctx context.Context, tx Tx, storeID uuid.UUID, now time.Time, prices Prices) error {
	var figures dayFigures
	err := tx(ctx, func(q *dbgen.Queries) error {
		var err error
		figures, err = readDay(ctx, q, storeID, now, prices)
		return err
	})
	if err != nil {
		return err
	}
	u.loaded, u.refreshedAt, u.limitYuan, u.day, u.start, u.end, u.spent = true, now, figures.limitYuan, figures.day, figures.start, figures.end, figures.spent
	return nil
}

// SpentToday 返回本店 now 所在营业日的每日上限设置（元，0 为不限）和已花的估算花费（1e-10 元），口径同上限检查；
// 周期告警（storeai 的 AI 告警检查）用它。l 为 nil（没配单价、没有上限检查）时 priced 为 false；上限为 0 时不查用量，spent 是 0。
func (l *Limiter) SpentToday(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (limitYuan int, spent int64, priced bool, err error) {
	if l == nil {
		return 0, 0, false, nil
	}
	figures, err := readDay(ctx, q, storeID, now, l.prices)
	return figures.limitYuan, figures.spent, true, err
}

func spentBetween(ctx context.Context, q *dbgen.Queries, prices Prices, storeID uuid.UUID, start, end time.Time) (int64, error) {
	rows, err := q.AIUsageByModelBetween(ctx, dbgen.AIUsageByModelBetweenParams{
		StoreID: storeID, Starts: pgtype.Timestamptz{Time: start, Valid: true}, Ends: pgtype.Timestamptz{Time: end, Valid: true},
	})
	if err != nil {
		return 0, err
	}
	var spent int64
	for _, row := range rows {
		if cost, ok := prices.Cost(row.Model, Tokens{Input: row.InputTokens, Cached: row.CachedInputTokens, Output: row.OutputTokens}); ok {
			spent += cost
		}
	}
	return spent, nil
}
