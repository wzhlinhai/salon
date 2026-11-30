package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// ErrNoTenant 表示调用方没有提供租户。
var ErrNoTenant = errors.New("tenant id is required")

// InTenant 在一个事务中以 salon_app 角色、指定租户的上下文执行 fn。
// 事务内的所有查询都受行级安全约束，只能读写该租户的数据。
// fn 返回错误时事务回滚，否则提交。
func InTenant(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, fn func(q *dbgen.Queries) error) error {
	return inTenant(ctx, pool, tenantID, pgx.TxOptions{}, fn)
}

// InTenantReadOnly 在可重复读的只读事务中执行 fn；任何写入都会被 PostgreSQL 拒绝。
func InTenantReadOnly(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, fn func(q *dbgen.Queries) error) error {
	return inTenant(ctx, pool, tenantID, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

// InTenantSnapshot 在可重复读事务中读取同一租户的一致快照。
func InTenantSnapshot(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, fn func(q *dbgen.Queries) error) error {
	return inTenant(ctx, pool, tenantID, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, fn)
}

func inTenant(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, options pgx.TxOptions, fn func(q *dbgen.Queries) error) error {
	return inTenantOn(ctx, pool, tenantID, options, fn)
}

// ErrPoolBusy 表示等了 wait 还借不到连接。
var ErrPoolBusy = errors.New("db: connection pool busy")

// InTenantWithin 同 InTenant，但借连接最多等 wait：已经占着一条连接的调用者再借第二条时用它，
// 连接池被并发的同类调用占满时就不会互相等到整个请求超时。借不到返回 ErrPoolBusy。
func InTenantWithin(ctx context.Context, pool *pgxpool.Pool, wait time.Duration, tenantID uuid.UUID, fn func(q *dbgen.Queries) error) error {
	acquire, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	conn, err := pool.Acquire(acquire)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return ErrPoolBusy
		}
		return err
	}
	defer conn.Release()
	return inTenantOn(ctx, conn, tenantID, pgx.TxOptions{}, fn)
}

func inTenantOn(ctx context.Context, db txBeginner, tenantID uuid.UUID, options pgx.TxOptions, fn func(q *dbgen.Queries) error) error {
	if tenantID == uuid.Nil {
		return ErrNoTenant
	}
	return pgx.BeginTxFunc(ctx, db, options, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE salon_app"); err != nil {
			return fmt.Errorf("set role: %w", err)
		}
		if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantID.String()); err != nil {
			return fmt.Errorf("set tenant: %w", err)
		}
		return fn(dbgen.New(tx))
	})
}

// txBeginner 是连接池和单条连接共有的开事务方法。
type txBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}
