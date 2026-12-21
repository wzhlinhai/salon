package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// AssertNonPrivilegedRole 校验当前连接角色既不是 superuser 也没有 BYPASSRLS。
func AssertNonPrivilegedRole(ctx context.Context, pool *pgxpool.Pool) error {
	var role string
	var isSuper, bypassRLS bool
	err := pool.QueryRow(ctx, `
		SELECT current_user, rolsuper, rolbypassrls
		FROM pg_roles
		WHERE rolname = current_user
	`).Scan(&role, &isSuper, &bypassRLS)
	if err != nil {
		return fmt.Errorf("check db role privileges: %w", err)
	}
	if isSuper || bypassRLS {
		return fmt.Errorf("db role %q is privileged (rolsuper=%v, rolbypassrls=%v); use a non-privileged login role", role, isSuper, bypassRLS)
	}
	return nil
}
