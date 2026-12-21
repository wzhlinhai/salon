package db_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

func checkRLSPolicies(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) []string {
	rows, err := q.Query(ctx, `
		SELECT c.relname,
		       p.polname,
		       p.polcmd::text,
		       COALESCE(pg_get_expr(p.polqual, p.polrelid), ''),
		       COALESCE(pg_get_expr(p.polwithcheck, p.polrelid), '')
		FROM pg_policy p
		JOIN pg_class c ON c.oid = p.polrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND c.relname <> 'goose_db_version'
		ORDER BY c.relname, p.polname`)
	if err != nil {
		return []string{fmt.Sprintf("query pg_policy: %v", err)}
	}
	defer rows.Close()

	var problems []string
	seen := 0
	for rows.Next() {
		var table, polname, polcmd, qual, withCheck string
		if err := rows.Scan(&table, &polname, &polcmd, &qual, &withCheck); err != nil {
			return []string{fmt.Sprintf("scan pg_policy: %v", err)}
		}
		seen++
		if polcmd != "*" {
			problems = append(problems, fmt.Sprintf("%s.%s: polcmd=%q, want '*'", table, polname, polcmd))
		}
		for kind, expr := range map[string]string{"USING": qual, "WITH CHECK": withCheck} {
			trimmed := strings.TrimSpace(strings.ToLower(expr))
			if trimmed == "" || trimmed == "true" || !strings.Contains(trimmed, "app.tenant_id") {
				problems = append(problems, fmt.Sprintf("%s.%s: %s=%q must scope by app.tenant_id (not true)", table, polname, kind, expr))
			}
		}
	}
	if err := rows.Err(); err != nil {
		return []string{fmt.Sprintf("iterate pg_policy: %v", err)}
	}
	if seen == 0 {
		return []string{"no RLS policies found in public"}
	}
	return problems
}

// TestEveryRLSPolicyScopesTenant 断言 public 下每张表的 RLS 策略都是 polcmd='*'，
// 且 USING 和 WITH CHECK 都基于 app.tenant_id，不存在 USING (true)。
func TestEveryRLSPolicyScopesTenant(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPool(t)

	if problems := checkRLSPolicies(ctx, pool); len(problems) > 0 {
		t.Fatalf("RLS policy violations:\n%s", strings.Join(problems, "\n"))
	}

	// 反向验证：把一张表的策略改成 USING (true) 时，检查必须变红（事务内回滚不影响其他测试）。
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var polname string
	if err := tx.QueryRow(ctx, `
		SELECT p.polname
		FROM pg_policy p
		JOIN pg_class c ON c.oid = p.polrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relname = 'customers'
		LIMIT 1`).Scan(&polname); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER POLICY %s ON customers USING (true) WITH CHECK (true)`, pgx.Identifier{polname}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	if problems := checkRLSPolicies(ctx, tx); len(problems) == 0 {
		t.Fatal("expected checkRLSPolicies to fail when customers policy is USING (true)")
	}
}

// TestAuthFindLoginReturnsMinimalColumns 验证 auth_find_login 只返回 staff_id 和 tenant_id（P2-23）。
func TestAuthFindLoginReturnsMinimalColumns(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPool(t)

	var sig string
	if err := pool.QueryRow(ctx, `SELECT pg_get_function_result('public.auth_find_login(text)'::regprocedure)`).Scan(&sig); err != nil {
		t.Fatal(err)
	}
	want := "TABLE(staff_id uuid, tenant_id uuid)"
	if sig != want {
		t.Fatalf("auth_find_login result = %q, want %q", sig, want)
	}
}

// TestAssertNonPrivilegedRole 验证启动角色校验拒绝 superuser/BYPASSRLS，允许低权限登录角色。
func TestAssertNonPrivilegedRole(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPool(t)

	if err := db.AssertNonPrivilegedRole(ctx, pool); err == nil {
		t.Fatal("expected privileged test pool role to be rejected")
	}

	role := "salon_nonpriv_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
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

	if err := db.AssertNonPrivilegedRole(ctx, lowPool); err != nil {
		t.Fatalf("expected non-privileged role to pass, got: %v", err)
	}
}

// TestUndoImportBatchTenantScoped 投毒测试：租户 A 的 import_batch_records 被伪造指向租户 B 的顾客、卡、流水时，
// 租户 A 撤销批次不得读取或删除租户 B 的任何行。
func TestUndoImportBatchTenantScoped(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPool(t)

	seed := func(tag string) (tenantID, storeID, staffID, custID, cardID, ledgerID, batchID uuid.UUID) {
		t.Helper()
		tenantID = uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $2)`, tenantID, "t-"+tag); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO stores (tenant_id, name) VALUES ($1, $2) RETURNING id`, tenantID, "s-"+tag).Scan(&storeID); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO staff (tenant_id, store_id, name, number) VALUES ($1, $2, $3, '001') RETURNING id`, tenantID, storeID, "st-"+tag).Scan(&staffID); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO customers (tenant_id, store_id, name, phone, created_by) VALUES ($1, $2, $3, '13900000001', $4) RETURNING id`, tenantID, storeID, "c-"+tag, staffID).Scan(&custID); err != nil {
			t.Fatal(err)
		}
		var cardTypeID uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO card_types (tenant_id, store_id, name, kind, validity_kind) VALUES ($1, $2, '储值卡', 'stored_value', 'none') RETURNING id`, tenantID, storeID).Scan(&cardTypeID); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO cards (tenant_id, store_id, customer_id, card_type_id, opened_at, created_by) VALUES ($1, $2, $3, $4, now(), $5) RETURNING id`, tenantID, storeID, custID, cardTypeID, staffID).Scan(&cardID); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO card_ledger (tenant_id, store_id, card_id, kind, principal_before, principal_delta, principal_after, bonus_before, bonus_delta, bonus_after, business_date, actor_id) VALUES ($1, $2, $3, 'open', 0, 100, 100, 0, 0, 0, '2026-10-01', $4) RETURNING id`, tenantID, storeID, cardID, staffID).Scan(&ledgerID); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO import_batches (tenant_id, store_id, file_name, status, created_by, committed_by, committed_at) VALUES ($1, $2, 'a.csv', 'committed', $3, $3, now()) RETURNING id`, tenantID, storeID, staffID).Scan(&batchID); err != nil {
			t.Fatal(err)
		}
		return
	}

	tenantA, storeA, _, _, _, _, batchA := seed("A")
	tenantB, _, _, custB, cardB, ledgerB, _ := seed("B")

	// 投毒：往租户 A 的批次记录里写入租户 B 的顾客、卡、流水 ID。
	for _, rec := range []struct {
		kind string
		id   uuid.UUID
	}{
		{"customer", custB},
		{"card", cardB},
		{"card_ledger", ledgerB},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO import_batch_records (tenant_id, store_id, batch_id, kind, entity_id, created) VALUES ($1, $2, $3, $4, $5, true)`, tenantA, storeA, batchA, rec.kind, rec.id); err != nil {
			t.Fatal(err)
		}
	}

	tx := dbtest.AppTx(t, pool, tenantA)
	var refs []string
	if err := tx.QueryRow(ctx, `SELECT undo_import_batch($1, $2)`, batchA, storeA).Scan(&refs); err != nil {
		t.Fatalf("undo_import_batch failed: %v", err)
	}
	if len(refs) != 0 {
		t.Fatalf("undo_import_batch returned refs %v, want empty (must ignore tenant B rows)", refs)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// 确认租户 B 的顾客、卡、流水均完好无损。
	for _, check := range []struct {
		table string
		id    uuid.UUID
	}{
		{"customers", custB},
		{"cards", cardB},
		{"card_ledger", ledgerB},
	} {
		var exists bool
		if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %s WHERE tenant_id = $1 AND id = $2)`, check.table), tenantB, check.id).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatalf("tenant B %s %s was deleted by tenant A undo_import_batch", check.table, check.id)
		}
	}
}
