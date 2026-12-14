// Package db 负责数据库连接、迁移和租户上下文。
package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

// migrateLockKey 是迁移串行化使用的 PostgreSQL 会话级咨询锁编号（"salonmig"）。
const migrateLockKey int64 = 0x73616c6f6e6d6967

// newProvider 返回迁移 provider 和关闭它所用连接的函数。关闭失败不影响迁移结果，因此忽略。
func newProvider(pool *pgxpool.Pool) (*goose.Provider, func(), error) {
	dir, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, nil, err
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, dir,
		goose.WithDisableGlobalRegistry(true))
	if err != nil {
		_ = sqlDB.Close()
		return nil, nil, fmt.Errorf("create migration provider: %w", err)
	}
	return p, func() { _ = sqlDB.Close() }, nil
}

// withMigrateLock 在独立连接上获取会话级 PostgreSQL 咨询锁，执行 fn 后通过 defer 释放并关闭连接。
// 使用独立连接而非从 pool 借出，确保 pool.MaxConns == 1（如测试模板迁移）时不会与 goose 互锁。
func withMigrateLock(ctx context.Context, pool *pgxpool.Pool, fn func() error) error {
	lockConn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
	if err != nil {
		return fmt.Errorf("connect for migration lock: %w", err)
	}
	defer func() { _ = lockConn.Close(context.WithoutCancel(ctx)) }()

	if _, err := lockConn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrateLockKey); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		_, _ = lockConn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", migrateLockKey)
	}()

	return fn()
}

// MigrateUp 在咨询锁保护下执行全部未执行的迁移，防止多副本并发启动时竞态冲突。
func MigrateUp(ctx context.Context, pool *pgxpool.Pool) error {
	return withMigrateLock(ctx, pool, func() error {
		p, closeDB, err := newProvider(pool)
		if err != nil {
			return err
		}
		defer closeDB()
		if _, err := p.Up(ctx); err != nil {
			return fmt.Errorf("migrate up: %w", err)
		}
		return nil
	})
}

// MigrateDown 回滚最近一次迁移。
func MigrateDown(ctx context.Context, pool *pgxpool.Pool) error {
	return withMigrateLock(ctx, pool, func() error {
		p, closeDB, err := newProvider(pool)
		if err != nil {
			return err
		}
		defer closeDB()
		if _, err := p.Down(ctx); err != nil {
			return fmt.Errorf("migrate down: %w", err)
		}
		return nil
	})
}

// MigrateReset 回滚全部迁移。
func MigrateReset(ctx context.Context, pool *pgxpool.Pool) error {
	return withMigrateLock(ctx, pool, func() error {
		p, closeDB, err := newProvider(pool)
		if err != nil {
			return err
		}
		defer closeDB()
		if _, err := p.DownTo(ctx, 0); err != nil {
			return fmt.Errorf("migrate reset: %w", err)
		}
		return nil
	})
}

// MigrationVersion 返回当前已执行到的迁移版本。
func MigrationVersion(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	p, closeDB, err := newProvider(pool)
	if err != nil {
		return 0, err
	}
	defer closeDB()
	return p.GetDBVersion(ctx)
}

// PendingMigrations 以只读方式返回二进制内嵌但数据库尚未执行的迁移版本号（升序）。
// 空库（尚未建 goose_db_version 表）不写入表，直接返回全部内嵌迁移版本号。
func PendingMigrations(ctx context.Context, pool *pgxpool.Pool) ([]int64, error) {
	p, closeDB, err := newProvider(pool)
	if err != nil {
		return nil, err
	}
	defer closeDB()

	var exists bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass('public.goose_db_version') IS NOT NULL").Scan(&exists); err != nil {
		return nil, fmt.Errorf("check migration table: %w", err)
	}
	if !exists {
		sources := p.ListSources()
		pending := make([]int64, 0, len(sources))
		for _, s := range sources {
			pending = append(pending, s.Version)
		}
		slices.Sort(pending)
		return pending, nil
	}

	statuses, err := p.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("migration status: %w", err)
	}
	var pending []int64
	for _, s := range statuses {
		if s.State == goose.StatePending {
			pending = append(pending, s.Source.Version)
		}
	}
	slices.Sort(pending)
	return pending, nil
}
