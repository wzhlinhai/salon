package db_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

// versions 是迁移文件编号的升序列表。编号可能因并行分支预留而暂时不连续。
var versions = func() []int64 {
	files, err := filepath.Glob("migrations/*.sql")
	if err != nil || len(files) == 0 {
		panic(fmt.Sprintf("no migrations found: %v", err))
	}
	out := make([]int64, 0, len(files))
	for _, f := range files {
		n, err := strconv.ParseInt(strings.SplitN(filepath.Base(f), "_", 2)[0], 10, 64)
		if err != nil {
			panic(fmt.Sprintf("migration %s: %v", f, err))
		}
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}()

// latest 是最新的迁移版本：migrations 目录里最大的文件编号。
var latest = versions[len(versions)-1]

func tableExists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var ok bool
	err := pool.QueryRow(context.Background(),
		"SELECT to_regclass('public.' || $1) IS NOT NULL", name).Scan(&ok)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func version(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	v, err := db.MigrationVersion(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMigrationsUpDownUp(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewEmptyPool(t)

	if err := db.MigrateUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if v := version(t, pool); v != latest {
		t.Fatalf("version after up = %d, want %d", v, latest)
	}
	for _, table := range []string{"tenants", "stores", "staff", "roles"} {
		if !tableExists(t, pool, table) {
			t.Fatalf("table %s missing after up", table)
		}
	}

	// 逐步回滚到 0；每步回到文件列表中的前一个版本，允许预留编号造成空档。
	for i := len(versions) - 1; i >= 1; i-- {
		if err := db.MigrateDown(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if v := version(t, pool); v != versions[i-1] {
			t.Fatalf("version after down = %d, want %d", v, versions[i-1])
		}
	}
	if err := db.MigrateDown(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if v := version(t, pool); v != 0 {
		t.Fatalf("version after final down = %d, want 0", v)
	}
	for _, table := range []string{"tenants", "stores", "staff", "roles"} {
		if tableExists(t, pool, table) {
			t.Fatalf("table %s still exists after rollback", table)
		}
	}

	// 回滚后可以再次向前执行。
	if err := db.MigrateUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if v := version(t, pool); v != latest {
		t.Fatalf("version after re-up = %d, want %d", v, latest)
	}
}

func TestMigrateReset(t *testing.T) {
	pool := dbtest.NewPool(t)
	if err := db.MigrateReset(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	if v := version(t, pool); v != 0 {
		t.Fatalf("version after reset = %d, want 0", v)
	}
}

func TestMigrateUpConcurrentSafe(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewEmptyPool(t)

	const workers = 4
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			<-start
			errs <- db.MigrateUp(ctx, pool)
		})
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent MigrateUp failed: %v", err)
		}
	}
	if v := version(t, pool); v != latest {
		t.Fatalf("version after concurrent up = %d, want %d", v, latest)
	}
}

func TestPendingMigrations(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewEmptyPool(t)

	pending, err := db.PendingMigrations(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pending, versions) {
		t.Fatalf("empty db pending = %d items, want %d", len(pending), len(versions))
	}
	if tableExists(t, pool, "goose_db_version") {
		t.Fatal("PendingMigrations must not create goose_db_version on an empty database")
	}

	if err := db.MigrateUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
	pending, err = db.PendingMigrations(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("migrated db pending = %v, want empty", pending)
	}

	if err := db.MigrateDown(ctx, pool); err != nil {
		t.Fatal(err)
	}
	pending, err = db.PendingMigrations(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pending, []int64{latest}) {
		t.Fatalf("after one down, pending = %v, want [%d]", pending, latest)
	}
}

func TestPoolConfigFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	def, err := db.PoolConfigFromEnv(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if def.MaxConns != db.DefaultMaxConns() || def.MaxConns < 20 || def.MinConns != 2 ||
		def.MaxConnLifetime != 30*time.Minute || def.MaxConnIdleTime != 5*time.Minute || def.HealthCheckPeriod != 30*time.Second {
		t.Fatalf("unexpected defaults: %+v", def)
	}

	custom, err := db.PoolConfigFromEnv(env(map[string]string{
		db.MaxConnsEnv:          "32",
		db.MinConnsEnv:          "4",
		db.MaxConnLifetimeEnv:   "1h",
		db.MaxConnIdleTimeEnv:   "10m",
		db.HealthCheckPeriodEnv: "15s",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if custom.MaxConns != 32 || custom.MinConns != 4 || custom.MaxConnLifetime != time.Hour ||
		custom.MaxConnIdleTime != 10*time.Minute || custom.HealthCheckPeriod != 15*time.Second {
		t.Fatalf("unexpected custom config: %+v", custom)
	}

	clamped, err := db.PoolConfigFromEnv(env(map[string]string{db.MaxConnsEnv: "1"}))
	if err != nil {
		t.Fatal(err)
	}
	if clamped.MaxConns != 1 || clamped.MinConns != 1 {
		t.Fatalf("expected MinConns clamped to 1 when DB_MIN_CONNS unset, got %+v", clamped)
	}

	for _, tc := range []struct {
		name string
		vars map[string]string
		want string
	}{
		{"bad max conns", map[string]string{db.MaxConnsEnv: "0"}, db.MaxConnsEnv},
		{"non-int max conns", map[string]string{db.MaxConnsEnv: "abc"}, db.MaxConnsEnv},
		{"negative min conns", map[string]string{db.MinConnsEnv: "-1"}, db.MinConnsEnv},
		{"min > max", map[string]string{db.MaxConnsEnv: "4", db.MinConnsEnv: "5"}, db.MinConnsEnv},
		{"bad lifetime", map[string]string{db.MaxConnLifetimeEnv: "0s"}, db.MaxConnLifetimeEnv},
		{"bad idle time", map[string]string{db.MaxConnIdleTimeEnv: "nope"}, db.MaxConnIdleTimeEnv},
		{"bad health check", map[string]string{db.HealthCheckPeriodEnv: "-5s"}, db.HealthCheckPeriodEnv},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.PoolConfigFromEnv(env(tc.vars))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestNewPoolFromEnvAppliesConfig(t *testing.T) {
	pool, err := db.NewPoolFromEnv(context.Background(), dbtest.DSN(t), func(k string) string {
		if k == db.MaxConnsEnv {
			return "24"
		}
		if k == db.MinConnsEnv {
			return "3"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	cfg := pool.Config()
	if cfg.MaxConns != 24 || cfg.MinConns != 3 || cfg.MaxConnLifetime != 30*time.Minute {
		t.Fatalf("applied pool config = max:%d min:%d lifetime:%s", cfg.MaxConns, cfg.MinConns, cfg.MaxConnLifetime)
	}
}
