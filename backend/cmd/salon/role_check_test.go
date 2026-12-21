package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

func TestCheckServeDBRole(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPool(t)

	// 1. 默认单 DSN 开发模式下仅警告，不阻断既有开发/测试流程。
	if err := checkServeDBRole(ctx, pool, func(string) string { return "" }); err != nil {
		t.Fatalf("expected warn-only fallback in single-DSN mode, got: %v", err)
	}

	// 2. 显式要求 DB_REQUIRE_NONPRIV=1 时拒绝 superuser。
	if err := checkServeDBRole(ctx, pool, func(k string) string {
		if k == "DB_REQUIRE_NONPRIV" {
			return "1"
		}
		return ""
	}); err == nil {
		t.Fatal("expected DB_REQUIRE_NONPRIV=1 to reject privileged role")
	}

	// 3. 非开发模式下配置 MIGRATE_DATABASE_URL（分离迁移连接）时同样拒绝 superuser。
	if err := checkServeDBRole(ctx, pool, func(k string) string {
		if k == "MIGRATE_DATABASE_URL" {
			return "postgres://migrator@localhost/salon"
		}
		return ""
	}); err == nil {
		t.Fatal("expected split MIGRATE_DATABASE_URL in non-dev mode to reject privileged serve role")
	}

	// 4. 低权限登录角色通过校验。
	role := "salon_serve_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	pass := "testpass-" + uuid.NewString()
	ident := pgx.Identifier{role}.Sanitize()
	if _, err := pool.Exec(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE", ident, pass)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), fmt.Sprintf("DROP ROLE IF EXISTS %s", ident))
	})

	cfg := pool.Config().Copy()
	cfg.ConnConfig.User = role
	cfg.ConnConfig.Password = pass
	lowPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer lowPool.Close()

	if err := checkServeDBRole(ctx, lowPool, func(k string) string {
		if k == "DB_REQUIRE_NONPRIV" {
			return "1"
		}
		return ""
	}); err != nil {
		t.Fatalf("expected non-privileged role to pass, got: %v", err)
	}
}
