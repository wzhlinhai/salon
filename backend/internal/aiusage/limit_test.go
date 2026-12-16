package aiusage_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 单价 10 元/百万 token（输入和输出）：输入 100 万 token 的一次调用花 10 元。
const limitModel = "limit-model"

func limitPrices(t *testing.T) aiusage.Prices {
	t.Helper()
	prices, err := aiusage.ParsePrices(limitModel + "=10,0,10")
	if err != nil {
		t.Fatal(err)
	}
	return prices
}

// namedModel 是有名字、按脚本回复固定用量的假模型，记下被调用的次数。
type namedModel struct {
	name  string
	input int64
	calls int
}

func (m *namedModel) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	m.calls++
	return ai.Message{Role: ai.RoleAssistant, Content: "好", Usage: &ai.Usage{InputTokens: &m.input}}, nil
}

func (m *namedModel) ModelName() string { return m.name }

type limitFixture struct {
	shop    *optest.Shop
	now     time.Time
	limiter *aiusage.Limiter
}

// newLimitFixture 开一家店并设每日上限为 yuan 元；返回的 now 是限制器的时钟，测试直接改它来推进时间。
func newLimitFixture(t *testing.T, yuan int) *limitFixture {
	t.Helper()
	f := &limitFixture{shop: optest.OpenShop(t), now: optest.At("2026-11-27", 10, 0)}
	f.shop.SetNow(f.now)
	f.shop.Call(t, f.shop.Owner, "change_setting", map[string]any{"key": "ai_daily_cost_limit_yuan", "value": yuan, "effective_from": "2026-11-27"}, 200)
	f.limiter = aiusage.NewLimiter(limitPrices(t), func() time.Time { return f.now })
	return f
}

func (f *limitFixture) model(inner ai.Model) ai.Model {
	tx := func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
		return db.InTenant(ctx, f.shop.Pool, f.shop.Res.TenantID, fn)
	}
	return f.limiter.Model(inner, tx, f.shop.Res.StoreID)
}

// spend 在库里直接记一笔 yuan 元（limitModel 的单价）的调用，模拟别处记的账。
func (f *limitFixture) spend(t *testing.T, calledAt time.Time, model string, yuan int64) {
	t.Helper()
	insert(t, f.shop, ai.ModelCall{Model: model, CalledAt: calledAt, OK: true, Usage: &ai.Usage{InputTokens: ptr(yuan * 100_000)}})
}

func requireDailyLimit(t *testing.T, err error, yuan int) {
	t.Helper()
	var limit *ai.DailyLimitError
	if !errors.As(err, &limit) || !errors.Is(err, ai.ErrDailyLimit) || limit.LimitYuan != yuan {
		t.Fatalf("err = %v, want the daily limit of %d yuan", err, yuan)
	}
}

func TestLimiterAllowsCallsUnderTheLimit(t *testing.T) {
	f := newLimitFixture(t, 100)
	inner := &namedModel{name: limitModel, input: 1_000_000}
	model := f.model(inner)
	f.spend(t, f.now.Add(-time.Hour), limitModel, 50)
	for range 3 {
		if _, err := model.Chat(context.Background(), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if inner.calls != 3 {
		t.Fatalf("model calls = %d, want 3 (50 + 30 yuan is under 100)", inner.calls)
	}
}

// 记账后已用量立刻增加：不用等一分钟的刷新，刚花掉的钱下一次检查就算进去。
func TestLimiterCountsASpentCallAtOnce(t *testing.T) {
	f := newLimitFixture(t, 25)
	inner := &namedModel{name: limitModel, input: 1_000_000}
	model := f.model(inner)
	for i := range 3 {
		if _, err := model.Chat(context.Background(), nil, nil); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	// 3 次共 30 元，超过 25：同一秒、缓存没刷新，第 4 次已经被拦。
	_, err := model.Chat(context.Background(), nil, nil)
	requireDailyLimit(t, err, 25)
	if inner.calls != 3 {
		t.Fatalf("model calls = %d, want 3", inner.calls)
	}
}

func TestLimiterBlocksBeforeCallingTheModel(t *testing.T) {
	f := newLimitFixture(t, 10)
	f.spend(t, f.now.Add(-time.Minute), limitModel, 10)
	inner := &namedModel{name: limitModel, input: 1_000_000}
	_, err := f.model(inner).Chat(context.Background(), nil, nil)
	requireDailyLimit(t, err, 10)
	if inner.calls != 0 {
		t.Fatalf("a call at the limit reached the model %d times", inner.calls)
	}
}

func TestLimiterZeroMeansUnlimited(t *testing.T) {
	f := newLimitFixture(t, 0)
	f.spend(t, f.now.Add(-time.Minute), limitModel, 100000)
	inner := &namedModel{name: limitModel, input: 1_000_000}
	model := f.model(inner)
	for range 3 {
		if _, err := model.Chat(context.Background(), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if inner.calls != 3 {
		t.Fatalf("model calls = %d, want 3 with no limit", inner.calls)
	}
}

// 没配单价的模型不计入：库里的旧账和刚发生的调用都一样。
func TestLimiterIgnoresModelsWithoutAPrice(t *testing.T) {
	f := newLimitFixture(t, 10)
	f.spend(t, f.now.Add(-time.Minute), "other-model", 100000)
	inner := &namedModel{name: "other-model", input: 1_000_000_000}
	model := f.model(inner)
	for range 3 {
		if _, err := model.Chat(context.Background(), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if inner.calls != 3 {
		t.Fatalf("model calls = %d, want 3: unpriced usage must not count", inner.calls)
	}
}

// 跨过营业日终点重新计：昨天花满不影响今天；今天的账从营业日起点算。缓存不到一分钟，也必须因跨日而刷新。
func TestLimiterStartsOverEachBusinessDay(t *testing.T) {
	f := newLimitFixture(t, 10)
	f.now = optest.At("2026-11-27", 23, 59).Add(50 * time.Second)
	f.spend(t, f.now.Add(-time.Minute), limitModel, 10)
	inner := &namedModel{name: limitModel, input: 1_000_000}
	model := f.model(inner)
	if _, err := model.Chat(context.Background(), nil, nil); err == nil {
		t.Fatal("the limit was reached but the call went through")
	}
	f.now = optest.At("2026-11-28", 0, 0).Add(5 * time.Second) // 15 秒后：缓存没过期，但已跨过营业日终点（默认 00:00）
	if _, err := model.Chat(context.Background(), nil, nil); err != nil {
		t.Fatalf("a new business day must count from zero: %v", err)
	}
	if inner.calls != 1 {
		t.Fatalf("model calls = %d, want 1", inner.calls)
	}
	// 这一天自己花满了，照样被拦。
	_, err := model.Chat(context.Background(), nil, nil)
	requireDailyLimit(t, err, 10)
}

// 缓存最多用一分钟：别处记的账（库里新增的行）不到一分钟看不见，到了一分钟刷新就算进去。
func TestLimiterRefreshesAfterAMinute(t *testing.T) {
	f := newLimitFixture(t, 10)
	inner := &namedModel{name: limitModel, input: 1}
	model := f.model(inner)
	if _, err := model.Chat(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
	f.spend(t, f.now, limitModel, 10)
	f.now = f.now.Add(59 * time.Second)
	if _, err := model.Chat(context.Background(), nil, nil); err != nil {
		t.Fatalf("the cache is younger than a minute and must not be refreshed: %v", err)
	}
	f.now = f.now.Add(time.Second)
	_, err := model.Chat(context.Background(), nil, nil)
	requireDailyLimit(t, err, 10)
}

// 新建的限制器（模拟进程重启）从库里把当天已花的钱算回来。
func TestLimiterLoadsTheDaysSpendFromTheDatabase(t *testing.T) {
	f := newLimitFixture(t, 10)
	f.spend(t, optest.At("2026-11-27", 0, 0), limitModel, 6)
	f.spend(t, f.now.Add(-time.Minute), limitModel, 4)
	_, err := f.model(&namedModel{name: limitModel}).Chat(context.Background(), nil, nil)
	requireDailyLimit(t, err, 10)
	// 昨天的账不算今天。
	f2 := newLimitFixture(t, 10)
	f2.spend(t, optest.At("2026-11-26", 23, 59), limitModel, 1000)
	if _, err := f2.model(&namedModel{name: limitModel}).Chat(context.Background(), nil, nil); err != nil {
		t.Fatalf("yesterday's spend counted today: %v", err)
	}
}

// Cost 按单价算一次调用的估算花费，给运行预算用：没配单价的模型算不出来、没有用量的调用花费为 0；没有限制器时都算不出来。
func TestLimiterCostPricesOneCall(t *testing.T) {
	limiter := aiusage.NewLimiter(limitPrices(t), time.Now)
	input, output := int64(1_000_000), int64(500_000)
	cost, ok := limiter.Cost(limitModel, &ai.Usage{InputTokens: &input, OutputTokens: &output})
	// 输入 1 百万 token 10 元，输出 0.5 百万 token 5 元：共 15 元。
	if !ok || cost != 1500*aiusage.CostPerCent {
		t.Fatalf("cost = %d ok=%v, want 15 yuan = %d", cost, ok, 1500*aiusage.CostPerCent)
	}
	if _, ok := limiter.Cost("other-model", &ai.Usage{InputTokens: &input}); ok {
		t.Fatal("a model without a price has no cost")
	}
	if cost, _ := limiter.Cost(limitModel, nil); cost != 0 {
		t.Fatalf("a call without usage costs nothing, got %d", cost)
	}
	var none *aiusage.Limiter
	if _, ok := none.Cost(limitModel, &ai.Usage{InputTokens: &input}); ok {
		t.Fatal("no limiter has no cost")
	}
}
