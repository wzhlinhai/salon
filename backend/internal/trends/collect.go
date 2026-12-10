package trends

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// 调用结果（trend_calls.outcome）。
const (
	OutcomeOK           = "ok"
	OutcomeLoginExpired = "login_expired"
	OutcomeError        = "error"
)

const (
	// LoopInterval 是采集循环的检查间隔：每次检查都看「本周有没有采过」，所以重启或停机后下一轮就补上。
	LoopInterval = 10 * time.Minute
	// callTimeout 是向来源发一次请求最多等多久。
	callTimeout = 2 * time.Minute
	// storeTimeout 是一家门店一轮采集的总期限。
	storeTimeout = 2 * time.Hour
)

// RunLoop 启动采集循环：立刻检查一轮，之后每 LoopInterval 一轮，直到 ctx 结束。没配来源（Service 为 nil）时不做任何事。
func RunLoop(ctx context.Context, s *Service, pool *pgxpool.Pool, now func() time.Time, logger *slog.Logger) {
	if !s.Enabled() {
		return
	}
	s.CollectAll(ctx, pool, now(), logger)
	ticker := time.NewTicker(LoopInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.CollectAll(ctx, pool, now(), logger)
		}
	}
}

// CollectAll 对全部门店做一轮；一家门店出错只记日志，不影响别的门店。
func (s *Service) CollectAll(ctx context.Context, pool *pgxpool.Pool, now time.Time, logger *slog.Logger) {
	if !s.Enabled() {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	stores, err := dbgen.New(pool).ListStoreTenants(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			logger.Error("trends: list stores", "err", err)
		}
		return
	}
	for _, store := range stores {
		if ctx.Err() != nil {
			return
		}
		if err := s.collectStoreSafely(ctx, pool, store.TenantID, store.ID, now, logger); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("trends: collect", "tenant_id", store.TenantID, "store_id", store.ID, "err", err)
		}
	}
}

func (s *Service) collectStoreSafely(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID, now time.Time, logger *slog.Logger) (err error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return s.CollectStore(ctx, pool, tenantID, storeID, now, logger)
}

// round 是一家门店一轮采集的状态。
type round struct {
	pool     *pgxpool.Pool
	tenantID uuid.UUID
	storeID  uuid.UUID
	now      time.Time
	week     time.Time
	since    time.Time
	until    time.Time
	logger   *slog.Logger
	// used 是本月已发的请求数（含这一轮已发的），limit 是上限。
	used, limit int64
	capped      bool
	claimed     bool
	expired     map[Platform]bool
	// called 是本周已经向来源发过的目标（平台/目标）：上一轮没采完被接手时，这些不再调。
	called map[string]bool
}

// CollectStore 采一家门店本周的数据：本周还没采过、名单不空才采。
// 单个词失败只记这一次、接着采下一个；登录失效记「要重新登录」并跳过这个平台的其余词，不重试；本月调用次数到上限就停。
// 采集只在这个后台函数里调外部来源，门店 AI 的运行里没有任何调用外部来源的路径。
func (s *Service) CollectStore(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID, now time.Time, logger *slog.Logger) error {
	if !s.Enabled() {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	week, since := CollectionWeek(now)
	r := &round{pool: pool, tenantID: tenantID, storeID: storeID, now: now, week: week, since: since, until: WeekEnd(since), logger: logger, limit: int64(s.Limit()), expired: map[Platform]bool{}, called: map[string]bool{}}
	var keywords, accounts []string
	err := db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		kw, err := q.ListTrendKeywords(ctx, storeID)
		if err != nil {
			return err
		}
		ac, err := q.ListTrendAccounts(ctx, storeID)
		if err != nil {
			return err
		}
		if len(kw) == 0 && len(ac) == 0 {
			return nil
		}
		from, to := MonthRange(now)
		if r.used, err = q.CountTrendCalls(ctx, dbgen.CountTrendCallsParams{StoreID: storeID, FromAt: pgTime(from), ToAt: pgTime(to)}); err != nil {
			return err
		}
		if r.used >= r.limit {
			// 本月额度已满：不占位，免得一周的采集白白占住；下个月（或调高上限后）下一轮照常采本周。
			r.capped = true
			return nil
		}
		// 没占过就新占；占过但没采完、占位已超过一轮的总期限（进程中途退出）就重新接手，已调过的词不再调。
		claimed, err := q.ClaimTrendCollection(ctx, dbgen.ClaimTrendCollectionParams{TenantID: tenantID, StoreID: storeID, WeekStart: PgDate(week), StartedAt: pgTime(now), StaleBefore: pgTime(now.Add(-storeTimeout))})
		if err != nil || claimed == 0 {
			return err
		}
		r.claimed = true
		done, err := q.ListTrendCallsSince(ctx, dbgen.ListTrendCallsSinceParams{StoreID: storeID, Since: pgTime(since)})
		if err != nil {
			return err
		}
		for _, c := range done {
			r.called[c.Platform+"/"+c.Target] = true
			r.expired[Platform(c.Platform)] = c.Outcome == OutcomeLoginExpired
		}
		for _, k := range kw {
			keywords = append(keywords, k.Keyword)
		}
		for _, a := range ac {
			accounts = append(accounts, a.Name)
		}
		return nil
	})
	if err != nil || !r.claimed {
		return err
	}
	for _, source := range s.Keyword {
		for _, keyword := range keywords {
			if err := r.keyword(ctx, source, keyword); err != nil {
				return err
			}
		}
	}
	if s.Articles != nil {
		for _, account := range accounts {
			if err := r.account(ctx, s.Articles, account); err != nil {
				return err
			}
		}
	}
	if r.capped {
		logger.Warn("trends: monthly call limit reached", "store_id", storeID, "limit", r.limit)
	}
	// 采完（含到月上限停下）才记完成；中途出错或退出没记的，过了期限由下一轮接手。
	return db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		return q.FinishTrendCollection(ctx, dbgen.FinishTrendCollectionParams{StoreID: storeID, WeekStart: PgDate(week), FinishedAt: pgTime(now)})
	})
}

// take 占一次本月调用额度；不够就记下「到上限」，本轮不再调任何来源。
func (r *round) take(platform Platform) bool {
	if r.capped || r.expired[platform] {
		return false
	}
	if r.used >= r.limit {
		r.capped = true
		return false
	}
	r.used++
	return true
}

func (r *round) keyword(ctx context.Context, source KeywordSource, keyword string) error {
	platform := source.Platform()
	if r.called[string(platform)+"/"+keyword] || !r.take(platform) {
		return nil
	}
	result, err := callSource(ctx, func(ctx context.Context) (SearchResult, error) { return source.Search(ctx, keyword, r.since, r.until) })
	outcome := classify(err)
	if outcome != OutcomeOK {
		return r.record(ctx, platform, "keyword", keyword, outcome, err, nil)
	}
	snap := BuildSnapshot(result, r.since, r.until)
	return r.record(ctx, platform, "keyword", keyword, OutcomeOK, nil, func(q *dbgen.Queries) error {
		_, err := q.InsertTrendSnapshot(ctx, dbgen.InsertTrendSnapshotParams{
			TenantID: r.tenantID, StoreID: r.storeID, Platform: string(platform), Keyword: keyword, WeekStart: PgDate(r.week),
			SampleCount: int32(snap.SampleCount), InteractionTotal: snap.InteractionTotal, InteractionMedian: snap.InteractionMedian,
			HotCount: int32(snap.HotCount), PlatformIndex: snap.Index, Top: snap.topJSON(), CreatedAt: pgTime(r.now),
		})
		return err
	})
}

func (r *round) account(ctx context.Context, source ArticleSource, account string) error {
	if r.called[string(Wechat)+"/"+account] || !r.take(Wechat) {
		return nil
	}
	articles, err := callSource(ctx, func(ctx context.Context) ([]Article, error) { return source.Articles(ctx, account, r.since, r.until) })
	outcome := classify(err)
	if outcome != OutcomeOK {
		return r.record(ctx, Wechat, "account", account, outcome, err, nil)
	}
	return r.record(ctx, Wechat, "account", account, OutcomeOK, nil, func(q *dbgen.Queries) error {
		for _, a := range articles {
			key := a.Key
			if key == "" {
				key = a.URL
			}
			if key == "" || a.PublishedAt.Before(r.since) || !a.PublishedAt.Before(r.until) {
				continue
			}
			url := a.URL
			if len([]rune(url)) > MaxURLRunes {
				url = ""
			}
			// 同一篇（key）每店只存一次：重复的行被唯一约束挡掉。
			if _, err := q.InsertTrendArticle(ctx, dbgen.InsertTrendArticleParams{
				TenantID: r.tenantID, StoreID: r.storeID, ArticleKey: key, Account: account, Title: Clip(a.Title, MaxTitleRunes), Summary: Clip(a.Summary, MaxSummaryRunes),
				Url: url, PublishedAt: pgTime(a.PublishedAt), WeekStart: PgDate(r.week), CreatedAt: pgTime(r.now),
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// record 在一个事务里记这次调用，成功时一并写结果；失败的调用只记录，不影响后面的词。
func (r *round) record(ctx context.Context, platform Platform, kind, target, outcome string, callErr error, store func(*dbgen.Queries) error) error {
	if outcome == OutcomeLoginExpired {
		r.expired[platform] = true
	}
	if callErr != nil {
		r.logger.Warn("trends: source call failed", "store_id", r.storeID, "platform", platform, "kind", kind, "outcome", outcome, "err", callErr)
	}
	return db.InTenant(ctx, r.pool, r.tenantID, func(q *dbgen.Queries) error {
		if err := q.InsertTrendCall(ctx, dbgen.InsertTrendCallParams{
			TenantID: r.tenantID, StoreID: r.storeID, Platform: string(platform), Kind: kind, Target: target, Outcome: outcome, CalledAt: pgTime(r.now),
		}); err != nil {
			return err
		}
		if store != nil {
			return store(q)
		}
		return nil
	})
}

// classify 把来源的错误分成两类：登录失效（要人重新登录）和其他错误。
func classify(err error) string {
	switch {
	case err == nil:
		return OutcomeOK
	case errors.Is(err, ErrLoginExpired):
		return OutcomeLoginExpired
	default:
		return OutcomeError
	}
}

// callSource 带期限地调一次来源；来源 panic 也当作这一次的「其他错误」，不带垮整轮。
func callSource[T any](ctx context.Context, call func(context.Context) (T, error)) (out T, err error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("source panic: %v", r)
		}
	}()
	return call(ctx)
}

func pgTime(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
