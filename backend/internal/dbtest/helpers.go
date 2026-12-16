package dbtest

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db"
)

// QueryCounter 记录连接池上执行的查询次数，可选地按每次查询触发回调。
type QueryCounter struct {
	all     atomic.Int64
	onStart func(pgx.TraceQueryStartData)
}

func (c *QueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.all.Add(1)
	if c.onStart != nil {
		c.onStart(data)
	}
	return ctx
}

func (*QueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Reset 清零累计查询次数。
func (c *QueryCounter) Reset() { c.all.Store(0) }

// Count 返回当前累计查询次数。
func (c *QueryCounter) Count() int64 { return c.all.Load() }

// TracedPool 基于 base 创建一个挂有 tracer 的新连接池，并确认连通。
func TracedPool(t testing.TB, base *pgxpool.Pool, tracer pgx.QueryTracer) *pgxpool.Pool {
	t.Helper()
	cfg := base.Config().Copy()
	cfg.ConnConfig.Tracer = tracer
	pool, err := db.NewPoolWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	return pool
}

// CountingPool 基于 base 创建一个带查询计数器的连接池。
func CountingPool(t testing.TB, base *pgxpool.Pool, onStart ...func(pgx.TraceQueryStartData)) (*pgxpool.Pool, *QueryCounter) {
	t.Helper()
	c := &QueryCounter{}
	if len(onStart) > 0 {
		c.onStart = onStart[0]
	}
	return TracedPool(t, base, c), c
}

// ExecTenant 在租户事务里执行一条 SQL 并提交。
func ExecTenant(t testing.TB, pool *pgxpool.Pool, tenantID uuid.UUID, sql string, args ...any) {
	t.Helper()
	tx := AppTx(t, pool, tenantID)
	Exec(t, tx, sql, args...)
	Commit(t, tx)
}

// QueryScalar 在租户事务里查询单个标量值并立即回滚释放连接。
func QueryScalar[T any](t testing.TB, pool *pgxpool.Pool, tenantID uuid.UUID, sql string, args ...any) T {
	t.Helper()
	tx := AppTx(t, pool, tenantID)
	var v T
	err := tx.QueryRow(context.Background(), sql, args...).Scan(&v)
	Rollback(t, tx)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// QueryRow 在租户事务里查询单行多列并立即回滚释放连接。
func QueryRow(t testing.TB, pool *pgxpool.Pool, tenantID uuid.UUID, sql string, args []any, dest ...any) {
	t.Helper()
	tx := AppTx(t, pool, tenantID)
	err := tx.QueryRow(context.Background(), sql, args...).Scan(dest...)
	Rollback(t, tx)
	if err != nil {
		t.Fatal(err)
	}
}

// Count 在租户事务里统计表中满足条件的行数（where 为空时统计全表）。
func Count(t testing.TB, pool *pgxpool.Pool, tenantID uuid.UUID, table, where string, args ...any) int {
	t.Helper()
	q := "SELECT count(*) FROM " + pgx.Identifier{table}.Sanitize()
	if where != "" {
		q += " WHERE " + where
	}
	return QueryScalar[int](t, pool, tenantID, q, args...)
}

// Exec 在测试事务里执行 SQL，错误直接归因于调用处。
func Exec(t testing.TB, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// Commit 提交测试事务。
func Commit(t testing.TB, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Rollback 回滚测试事务。
func Rollback(t testing.TB, tx interface{ Rollback(context.Context) error }) {
	t.Helper()
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Snapshot 在租户事务中读取表快照，固定行顺序，读取后立即释放连接。
func Snapshot(t testing.TB, pool *pgxpool.Pool, tenantID uuid.UUID, tables ...string) string {
	t.Helper()
	tx := AppTx(t, pool, tenantID)
	out := SnapshotTx(t, tx, tables...)
	Rollback(t, tx)
	return out
}

// SnapshotTx 在已有事务中读取表快照；按整行 JSON 排序，支持没有 id 列的关联表。
func SnapshotTx(t testing.TB, tx pgx.Tx, tables ...string) string {
	t.Helper()
	parts := make([]string, len(tables))
	for i, table := range tables {
		parts[i] = "(SELECT coalesce(jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r)::text COLLATE \"C\"),'[]'::jsonb) FROM " + pgx.Identifier{table}.Sanitize() + " r)"
	}
	var out string
	if err := tx.QueryRow(context.Background(), "SELECT jsonb_build_array("+strings.Join(parts, ",")+")::text").Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// MigrateUp 将测试数据库迁移到最新版本，失败时终止测试。
func MigrateUp(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	if err := db.MigrateUp(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
}

// AssertSQLState 断言数据库错误带指定的 PostgreSQL SQLSTATE 码。
func AssertSQLState(t testing.TB, err error, code string) {
	t.Helper()
	var pg interface{ SQLState() string }
	if !errors.As(err, &pg) || pg.SQLState() != code {
		t.Fatalf("got err %v, want SQLSTATE %s", err, code)
	}
}

// ExpectSQLState 在租户事务中执行 SQL、立即回滚并断言返回指定 SQLSTATE 码。
func ExpectSQLState(t testing.TB, pool *pgxpool.Pool, tenantID uuid.UUID, code, sql string, args ...any) {
	t.Helper()
	tx := AppTx(t, pool, tenantID)
	_, err := tx.Exec(context.Background(), sql, args...)
	Rollback(t, tx)
	AssertSQLState(t, err, code)
}

// MigrateDownTo 将测试数据库回滚到指定迁移版本，越过目标或迁移失败时终止测试。
func MigrateDownTo(t testing.TB, pool *pgxpool.Pool, version int64) {
	t.Helper()
	for {
		current, err := db.MigrationVersion(context.Background(), pool)
		if err != nil {
			t.Fatal(err)
		}
		if current < version {
			t.Fatalf("migration version %d is below target %d", current, version)
		}
		if current == version {
			return
		}
		if err := db.MigrateDown(context.Background(), pool); err != nil {
			t.Fatal(err)
		}
	}
}
