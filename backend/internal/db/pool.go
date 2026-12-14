package db

import (
	"context"
	"fmt"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/storetime"
)

// 数据库连接池调优的环境变量名。
const (
	MaxConnsEnv          = "DB_MAX_CONNS"
	MinConnsEnv          = "DB_MIN_CONNS"
	MaxConnLifetimeEnv   = "DB_MAX_CONN_LIFETIME"
	MaxConnIdleTimeEnv   = "DB_MAX_CONN_IDLE_TIME"
	HealthCheckPeriodEnv = "DB_HEALTH_CHECK_PERIOD"
)

// 连接池默认参数。
const (
	DefaultMinConns          int32         = 2
	DefaultMaxConnLifetime   time.Duration = 30 * time.Minute
	DefaultMaxConnIdleTime   time.Duration = 5 * time.Minute
	DefaultHealthCheckPeriod time.Duration = 30 * time.Second
)

// PoolConfig 是生产数据库连接池的容量和生命周期参数。
type PoolConfig struct {
	MaxConns          int32
	MinConns          int32
	MaxConnLifetime   time.Duration
	MaxConnIdleTime   time.Duration
	HealthCheckPeriod time.Duration
}

// DefaultMaxConns 返回默认最大连接数：至少 20，或 4 倍 CPU 核数。
func DefaultMaxConns() int32 {
	return max(int32(20), int32(4*runtime.NumCPU()))
}

// PoolConfigFromEnv 从环境变量解析并校验数据库连接池参数；未设置项使用生产安全默认值。
func PoolConfigFromEnv(getenv func(string) string) (PoolConfig, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	cfg := PoolConfig{
		MaxConns:          DefaultMaxConns(),
		MinConns:          DefaultMinConns,
		MaxConnLifetime:   DefaultMaxConnLifetime,
		MaxConnIdleTime:   DefaultMaxConnIdleTime,
		HealthCheckPeriod: DefaultHealthCheckPeriod,
	}

	if raw := strings.TrimSpace(getenv(MaxConnsEnv)); raw != "" {
		v, err := parseInt32Env(MaxConnsEnv, raw, 1)
		if err != nil {
			return PoolConfig{}, err
		}
		cfg.MaxConns = v
	}

	minSet := false
	if raw := strings.TrimSpace(getenv(MinConnsEnv)); raw != "" {
		v, err := parseInt32Env(MinConnsEnv, raw, 0)
		if err != nil {
			return PoolConfig{}, err
		}
		cfg.MinConns = v
		minSet = true
	}

	if cfg.MinConns > cfg.MaxConns {
		if minSet {
			return PoolConfig{}, fmt.Errorf("%s (%d) cannot exceed %s (%d)", MinConnsEnv, cfg.MinConns, MaxConnsEnv, cfg.MaxConns)
		}
		cfg.MinConns = cfg.MaxConns
	}

	if raw := strings.TrimSpace(getenv(MaxConnLifetimeEnv)); raw != "" {
		d, err := parsePositiveDurationEnv(MaxConnLifetimeEnv, raw)
		if err != nil {
			return PoolConfig{}, err
		}
		cfg.MaxConnLifetime = d
	}
	if raw := strings.TrimSpace(getenv(MaxConnIdleTimeEnv)); raw != "" {
		d, err := parsePositiveDurationEnv(MaxConnIdleTimeEnv, raw)
		if err != nil {
			return PoolConfig{}, err
		}
		cfg.MaxConnIdleTime = d
	}
	if raw := strings.TrimSpace(getenv(HealthCheckPeriodEnv)); raw != "" {
		d, err := parsePositiveDurationEnv(HealthCheckPeriodEnv, raw)
		if err != nil {
			return PoolConfig{}, err
		}
		cfg.HealthCheckPeriod = d
	}

	return cfg, nil
}

func parseInt32Env(name, raw string, minVal int32) (int32, error) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < int64(minVal) || n > math.MaxInt32 {
		return 0, fmt.Errorf("%s: invalid value %q (must be integer >= %d)", name, raw, minVal)
	}
	return int32(n), nil
}

func parsePositiveDurationEnv(name, raw string) (time.Duration, error) {
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s: invalid duration %q (must be > 0)", name, raw)
	}
	return d, nil
}

// ApplyPoolConfig 将连接池参数写入 pgxpool.Config。
func ApplyPoolConfig(cfg *pgxpool.Config, pc PoolConfig) {
	cfg.MaxConns = pc.MaxConns
	cfg.MinConns = pc.MinConns
	cfg.MaxConnLifetime = pc.MaxConnLifetime
	cfg.MaxConnIdleTime = pc.MaxConnIdleTime
	cfg.HealthCheckPeriod = pc.HealthCheckPeriod
}

// NewPool 解析 DSN、按进程环境变量调优连接池参数，并返回按门店时区扫描 timestamptz 的连接池。
func NewPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	return NewPoolFromEnv(ctx, dsn, os.Getenv)
}

// NewPoolFromEnv 解析 DSN 并使用 getenv 提供的连接池参数创建连接池。
func NewPoolFromEnv(ctx context.Context, dsn string, getenv func(string) string) (*pgxpool.Pool, error) {
	pc, err := PoolConfigFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	ApplyPoolConfig(cfg, pc)
	return NewPoolWithConfig(ctx, cfg)
}

// NewPoolWithConfig 在已解析的连接池配置上注册门店时区并创建连接池。
func NewPoolWithConfig(ctx context.Context, cfg *pgxpool.Config) (*pgxpool.Pool, error) {
	useStoreTimeZone(cfg)
	return pgxpool.NewWithConfig(ctx, cfg)
}

// Connect 打开一条按门店时区扫描 timestamptz 的连接。
func Connect(ctx context.Context, dsn string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	registerStoreTimeZone(conn)
	return conn, nil
}

func useStoreTimeZone(cfg *pgxpool.Config) {
	previous := cfg.AfterConnect
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if previous != nil {
			if err := previous(ctx, conn); err != nil {
				return err
			}
		}
		registerStoreTimeZone(conn)
		return nil
	}
}

func registerStoreTimeZone(conn *pgx.Conn) {
	conn.TypeMap().RegisterType(&pgtype.Type{
		Name:  "timestamptz",
		OID:   pgtype.TimestamptzOID,
		Codec: &pgtype.TimestamptzCodec{ScanLocation: storetime.Location},
	})
}
