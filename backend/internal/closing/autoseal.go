package closing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/closingguard"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// AutoSealInterval 是后台自动封账循环的间隔。
const AutoSealInterval = time.Hour

// AutoSealStoreTimeout 是单家门店一轮自动封账的时限。
const AutoSealStoreTimeout = time.Minute

// RunAutoSeal 立即执行一轮自动封账，之后每 AutoSealInterval 一轮，直到 ctx 结束。
func RunAutoSeal(ctx context.Context, pool *pgxpool.Pool, now func() time.Time, logger *slog.Logger) {
	AutoSealOnce(ctx, pool, now(), logger)
	ticker := time.NewTicker(AutoSealInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			AutoSealOnce(ctx, pool, now(), logger)
		}
	}
}

// AutoSealOnce 对全部门店执行一轮自动封账；一家门店出错只记日志，不影响其他门店。
func AutoSealOnce(ctx context.Context, pool *pgxpool.Pool, now time.Time, logger *slog.Logger) {
	// 选店只需要租户和门店标识，在 InTenant 之外用服务连接的数据库属主角色读取。
	stores, err := dbgen.New(pool).ListStoreTenants(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			logger.Error("auto seal: list stores", "err", err)
		}
		return
	}
	for _, store := range stores {
		if ctx.Err() != nil {
			return
		}
		if err := autoSealStoreSafely(ctx, pool, store.TenantID, store.ID, now); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("auto seal", "tenant_id", store.TenantID, "store_id", store.ID, "err", err)
		}
	}
}

// autoSealStoreSafely 给一家门店加超时和 panic 恢复，失败只影响这一家。
func autoSealStoreSafely(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID, now time.Time) (err error) {
	ctx, cancel := context.WithTimeout(ctx, AutoSealStoreTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return AutoSealStore(ctx, pool, tenantID, storeID, now)
}

// AutoSealStore 对一家门店执行一轮自动封账：在一个事务里从上次封账日的下一天起逐日封到期的营业日。
// 不要求先日结；遇到未结挂单停在它的前一天。从没封过账的门店第一次直接封到最后一个到期日，和手动首次封账一样。
func AutoSealStore(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID, now time.Time) error {
	return db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		if err := q.LockClosing(ctx, storeID); err != nil {
			return err
		}
		env := ops.Env{Now: now, Caller: ops.Caller{TenantID: tenantID, StoreID: storeID}, Q: q}
		plan, err := loadAutoSeal(ctx, env)
		if err != nil {
			return err
		}
		through, due := plan.through()
		if !due {
			return nil
		}
		sealed, day := plan.sealed, through
		if sealed != nil {
			day = sealed.AddDate(0, 0, 1)
		} else {
			store, err := q.GetStore(ctx, storeID)
			if err != nil {
				return err
			}
			opened, err := settings.BusinessDate(ctx, q, storeID, store.CreatedAt.Time)
			if err != nil {
				return err
			}
			// 开店日到期之前不封，留出时间导入开店前的数据（历史欠款按发生日查封账）。
			if through.Before(opened) {
				return nil
			}
		}
		for ; !day.After(through); day = day.AddDate(0, 0, 1) {
			if _, err := recordSeal(ctx, env, day, sealed, nil); err != nil {
				return fmt.Errorf("seal %s: %w", day.Format(settings.DateLayout), err)
			}
			sealed = new(day)
		}
		return nil
	})
}

// autoSealPlan 是判断自动封账所需的门店状态；后台循环和日结列表共用同一份规则。
type autoSealPlan struct {
	today     time.Time
	days      int
	sealed    *time.Time // 当前封到哪天
	resumesOn *time.Time // 撤销封账后暂停到哪个营业日
	openOrder *time.Time // 最早未结挂单的营业日
}

func loadAutoSeal(ctx context.Context, env ops.Env) (autoSealPlan, error) {
	storeID := env.Caller.StoreID
	today, rules, err := settings.CurrentRules(ctx, env.Q, storeID, env.Now)
	if err != nil {
		return autoSealPlan{}, err
	}
	plan := autoSealPlan{today: today, days: rules.AutoSealDays()}
	if plan.sealed, err = closingguard.SealedThrough(ctx, env.Q, storeID); err != nil {
		return autoSealPlan{}, err
	}
	last, err := env.Q.LatestClosingEvent(ctx, storeID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return autoSealPlan{}, err
	}
	// 撤销封账是为了改那天的账：从撤销那天起重新等同样的天数，不在下一轮马上封回去。
	if err == nil && last.Kind == "unseal" {
		unsealed, err := settings.BusinessDate(ctx, env.Q, storeID, last.At.Time)
		if err != nil {
			return autoSealPlan{}, err
		}
		if resumes := unsealed.AddDate(0, 0, plan.days+1); resumes.After(today) {
			plan.resumesOn = &resumes
		}
	}
	open, err := env.Q.EarliestOpenOrderDate(ctx, storeID)
	if err != nil {
		return autoSealPlan{}, err
	}
	if open.Valid {
		plan.openOrder = &open.Time
	}
	return plan, nil
}

// through 返回现在应该自动封到哪个营业日；没有到期的日子或正在暂停时 due 为 false。
func (p autoSealPlan) through() (day time.Time, due bool) {
	if p.resumesOn != nil {
		return time.Time{}, false
	}
	day = p.today.AddDate(0, 0, -p.days-1)
	if p.openOrder != nil && !day.Before(*p.openOrder) {
		day = p.openOrder.AddDate(0, 0, -1)
	}
	return day, p.sealed == nil || day.After(*p.sealed)
}

func (p autoSealPlan) view() AutoSealStatus {
	return AutoSealStatus{Days: p.days, ResumesOn: dateValue(p.resumesOn), OpenOrderDate: dateValue(p.openOrder)}
}
