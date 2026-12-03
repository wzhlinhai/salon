package drafts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// ExpiryInterval 是后台草稿过期扫描的间隔。
const ExpiryInterval = time.Hour

// ExpiryStoreTimeout 是单家门店一轮扫描的时限。
const ExpiryStoreTimeout = 5 * time.Minute

// markExpired 把一张到期仍待确认的草稿标成 expired、写 expired 事件，并通过结果出口（outcome=expired）通知起草方。
// 懒过期（确认、修改、拒绝、起草时）和后台扫描都走它，状态只变一次，所以通知只发一次。
// 事件的操作人是当前登录人；没有登录人（后台扫描）时记草稿的发起人。
func (s service) markExpired(ctx context.Context, env ops.Env, d dbgen.AiDraft) (dbgen.AiDraft, error) {
	actor := env.Caller.StaffID
	if actor == uuid.Nil {
		actor = d.Initiator
	}
	d.Status = "expired"
	d.DecidedAt = stamp(env.Now)
	d, err := save(ctx, env, d)
	if err != nil {
		return d, err
	}
	if err := eventBy(ctx, env, d, "expired", d.Params, &d.Summary, actor); err != nil {
		return d, err
	}
	return d, s.registry.DraftResolved(ctx, env, d.ID, "expired", "")
}

// expireDue 在锁内把本店所有到期仍待确认的草稿逐张标过期并通知。
func (s service) expireDue(ctx context.Context, env ops.Env) error {
	due, err := env.Q.ListDueDrafts(ctx, dbgen.ListDueDraftsParams{StoreID: env.Caller.StoreID, Now: stamp(env.Now)})
	if err != nil {
		return err
	}
	for _, d := range due {
		if _, err := s.markExpired(ctx, env, d); err != nil {
			return err
		}
	}
	return nil
}

// RunExpiry 立即执行一轮草稿过期扫描，之后每 ExpiryInterval 一轮，直到 ctx 结束。
func RunExpiry(ctx context.Context, pool *pgxpool.Pool, registry *ops.Registry, now func() time.Time, logger *slog.Logger) {
	ExpireOnce(ctx, pool, registry, now(), logger)
	ticker := time.NewTicker(ExpiryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ExpireOnce(ctx, pool, registry, now(), logger)
		}
	}
}

// ExpireOnce 对全部门店执行一轮草稿过期扫描；一家门店出错只记日志，不影响其他门店。
func ExpireOnce(ctx context.Context, pool *pgxpool.Pool, registry *ops.Registry, now time.Time, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	// 选店只需要租户和门店标识，在 InTenant 之外用服务连接的数据库属主角色读取。
	stores, err := dbgen.New(pool).ListStoreTenants(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			logger.Error("draft expiry: list stores", "err", err)
		}
		return
	}
	for _, store := range stores {
		if ctx.Err() != nil {
			return
		}
		if err := expireStoreSafely(ctx, registry, store.TenantID, store.ID, now); err != nil {
			if !errors.Is(err, context.Canceled) {
				logger.Error("draft expiry", "tenant_id", store.TenantID, "store_id", store.ID, "err", err)
			}
		}
	}
}

// expireStoreSafely 给一家门店加超时和 panic 恢复，失败只影响这一家。
func expireStoreSafely(ctx context.Context, registry *ops.Registry, tenantID, storeID uuid.UUID, now time.Time) (err error) {
	ctx, cancel := context.WithTimeout(ctx, ExpiryStoreTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return ExpireStore(ctx, registry, tenantID, storeID, now)
}

// ExpireStore 在一个独立事务里把一家门店到期仍待确认的草稿标成 expired、写 expired 事件并通知起草方；已处理的草稿不动，重复执行是安全的。
func ExpireStore(ctx context.Context, registry *ops.Registry, tenantID, storeID uuid.UUID, now time.Time) error {
	return registry.RunCommitted(ctx, ops.Caller{TenantID: tenantID, StoreID: storeID}, now, func(ctx context.Context, env ops.Env) error {
		return service{registry: registry}.expireDue(ctx, env)
	})
}
