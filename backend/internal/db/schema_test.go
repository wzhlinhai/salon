package db_test

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

// 租户和门店本身是结构表，用 id 而不是 tenant_id/store_id 标识自己。
var structuralTables = map[string]bool{"tenants": true, "stores": true}

// TestEveryTableIsTenantIsolated 检查 public 下的每张表：
// 都启用了行级安全并有策略；业务表都有 tenant_id、store_id，
// 并用 (tenant_id, store_id) 复合外键引用 stores，保证门店属于同一租户。
func TestEveryTableIsTenantIsolated(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPool(t)

	rows, err := pool.Query(ctx, `
		SELECT c.relname,
		       c.relrowsecurity,
		       EXISTS (SELECT 1 FROM pg_policy p WHERE p.polrelid = c.oid),
		       EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'tenant_id' AND NOT a.attisdropped),
		       EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'store_id' AND NOT a.attisdropped),
		       EXISTS (
		           SELECT 1 FROM pg_constraint k
		           WHERE k.conrelid = c.oid AND k.contype = 'f'
		             AND k.confrelid = 'public.stores'::regclass
		             AND (SELECT array_agg(a.attname ORDER BY a.attname) FROM pg_attribute a
		                  WHERE a.attrelid = c.oid AND a.attnum = ANY (k.conkey)) = ARRAY['store_id', 'tenant_id']::name[]
		       )
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND c.relname <> 'goose_db_version'
		ORDER BY c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	seen := 0
	for rows.Next() {
		var name string
		var rls, policy, tenantCol, storeCol, storeFK bool
		if err := rows.Scan(&name, &rls, &policy, &tenantCol, &storeCol, &storeFK); err != nil {
			t.Fatal(err)
		}
		seen++
		if !rls || !policy {
			t.Errorf("%s: row level security enabled=%v, has policy=%v; want both", name, rls, policy)
		}
		if structuralTables[name] {
			continue
		}
		if !tenantCol || !storeCol {
			t.Errorf("%s: has tenant_id=%v, store_id=%v; business tables need both", name, tenantCol, storeCol)
		}
		if !storeFK {
			t.Errorf("%s: missing FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("no tables found")
	}
}

// TestBusinessForeignKeysIncludeTenant 检查业务外键按列位置将 tenant_id 引用到 tenant_id。
func TestBusinessForeignKeysIncludeTenant(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPool(t)

	exceptions := map[string]string{
		"card_count_ledger_card_id_item_id_fkey": "card_count_ledger 和 card_items 都通过 (tenant_id, card_id) → cards 和 (tenant_id, item_id) → items 将两列绑定到本租户",
	}
	rows, err := pool.Query(ctx, `
		SELECT src.relname, k.conname, dst.relname,
		       string_agg(sa.attname, ', ' ORDER BY cols.position),
		       string_agg(da.attname, ', ' ORDER BY cols.position),
		       bool_or(sa.attname = 'tenant_id' AND da.attname = 'tenant_id')
		FROM pg_constraint k
		JOIN pg_class src ON src.oid = k.conrelid
		JOIN pg_namespace sn ON sn.oid = src.relnamespace
		JOIN pg_class dst ON dst.oid = k.confrelid
		JOIN pg_namespace dn ON dn.oid = dst.relnamespace
		CROSS JOIN LATERAL unnest(k.conkey, k.confkey) WITH ORDINALITY AS cols(srcnum, dstnum, position)
		JOIN pg_attribute sa ON sa.attrelid = src.oid AND sa.attnum = cols.srcnum
		JOIN pg_attribute da ON da.attrelid = dst.oid AND da.attnum = cols.dstnum
		WHERE k.contype = 'f' AND sn.nspname = 'public' AND dn.nspname = 'public'
		GROUP BY src.relname, k.oid, k.conname, dst.relname
		ORDER BY src.relname, k.conname`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	seen := 0
	for rows.Next() {
		var table, constraint, target, columns, targetColumns string
		var tenantPaired bool
		if err := rows.Scan(&table, &constraint, &target, &columns, &targetColumns, &tenantPaired); err != nil {
			t.Fatal(err)
		}
		reason, exception := exceptions[constraint]
		exception = exception && table == "card_count_ledger"
		if structuralTables[table] || (structuralTables[target] && target != "stores" && !exception) {
			continue
		}
		seen++
		t.Logf("%s: %s (%s) → %s (%s); tenant paired=%v", table, constraint, columns, target, targetColumns, tenantPaired)
		if exception {
			if target != "card_items" || columns != "card_id, item_id" || targetColumns != "card_id, item_id" {
				t.Errorf("%s: %s FOREIGN KEY (%s) REFERENCES %s (%s): shape does not match exception: %s", table, constraint, columns, target, targetColumns, reason)
			} else {
				delete(exceptions, constraint)
			}
			continue
		}
		if !tenantPaired {
			t.Errorf("%s: %s FOREIGN KEY (%s) REFERENCES %s (%s): tenant_id must reference tenant_id", table, constraint, columns, target, targetColumns)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("no business foreign keys found")
	}
	for constraint, reason := range exceptions {
		t.Errorf("unused foreign key exception %s: %s", constraint, reason)
	}
}

// TestEveryViewUsesSecurityInvoker 检查 public 下的每个视图都启用了 security_invoker = true，
// 确保通过视图查询时沿用调用方（salon_app）的行级安全策略，不会以视图属主身份绕过 RLS。
func TestEveryViewUsesSecurityInvoker(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPool(t)

	rows, err := pool.Query(ctx, `
		SELECT c.relname, COALESCE(c.reloptions, ARRAY[]::text[])
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind = 'v'
		ORDER BY c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	seen := 0
	for rows.Next() {
		var name string
		var opts []string
		if err := rows.Scan(&name, &opts); err != nil {
			t.Fatal(err)
		}
		seen++
		if !slices.Contains(opts, "security_invoker=true") {
			t.Errorf("view %s: reloptions=%v; must include security_invoker=true so RLS applies", name, opts)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("no views found")
	}
}

// TestCustomerOverviewViewsTenantIsolated 验证顾客概览视图在 salon_app 角色下按租户行级隔离，
// 租户 A 无法通过任何视图看到租户 B 的导入记录、到店统计或卡余额。
func TestCustomerOverviewViewsTenantIsolated(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPool(t)

	seedTenant := func(tag string) (tenantID, storeID, customerID uuid.UUID) {
		t.Helper()
		tenantID = uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $2)`, tenantID, "视图隔离-"+tag); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO stores (tenant_id, name) VALUES ($1, $2) RETURNING id`, tenantID, "门店-"+tag).Scan(&storeID); err != nil {
			t.Fatal(err)
		}
		var staffID uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO staff (tenant_id, store_id, name, number) VALUES ($1, $2, $3, $4) RETURNING id`, tenantID, storeID, "老板-"+tag, "001").Scan(&staffID); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO customers (tenant_id, store_id, name, phone, created_by) VALUES ($1, $2, $3, $4, $5) RETURNING id`, tenantID, storeID, "顾客-"+tag, "13900000001", staffID).Scan(&customerID); err != nil {
			t.Fatal(err)
		}
		var batchID uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO import_batches (tenant_id, store_id, file_name, created_by) VALUES ($1, $2, 'a.csv', $3) RETURNING id`, tenantID, storeID, staffID).Scan(&batchID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO import_batch_records (tenant_id, store_id, batch_id, kind, entity_id, created) VALUES ($1, $2, $3, 'customer', $4, true)`, tenantID, storeID, batchID, customerID); err != nil {
			t.Fatal(err)
		}
		var snapID uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO settings_snapshots (tenant_id, store_id, rules, digest) VALUES ($1, $2, '{}'::jsonb, $3) RETURNING id`, tenantID, storeID, "digest-"+tag).Scan(&snapID); err != nil {
			t.Fatal(err)
		}
		var checkoutID uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO checkouts (tenant_id, store_id, business_date, checked_out_by) VALUES ($1, $2, '2026-10-01', $3) RETURNING id`, tenantID, storeID, staffID).Scan(&checkoutID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO orders (tenant_id, store_id, customer_id, gender, designated, settings_snapshot_id, business_date, status, checkout_id, opened_by) VALUES ($1, $2, $3, 'female', false, $4, '2026-10-01', 'paid', $5, $6)`, tenantID, storeID, customerID, snapID, checkoutID, staffID); err != nil {
			t.Fatal(err)
		}
		var cardTypeID uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO card_types (tenant_id, store_id, name, kind, validity_kind) VALUES ($1, $2, '储值卡', 'stored_value', 'none') RETURNING id`, tenantID, storeID).Scan(&cardTypeID); err != nil {
			t.Fatal(err)
		}
		var cardID uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO cards (tenant_id, store_id, customer_id, card_type_id, opened_at, created_by) VALUES ($1, $2, $3, $4, now(), $5) RETURNING id`, tenantID, storeID, customerID, cardTypeID, staffID).Scan(&cardID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO card_ledger (tenant_id, store_id, card_id, kind, principal_before, principal_delta, principal_after, bonus_before, bonus_delta, bonus_after, business_date, actor_id) VALUES ($1, $2, $3, 'open', 0, 100, 100, 0, 0, 0, '2026-10-01', $4)`, tenantID, storeID, cardID, staffID); err != nil {
			t.Fatal(err)
		}
		return tenantID, storeID, customerID
	}

	tenantA, _, custA := seedTenant("A")
	_, storeB, custB := seedTenant("B")

	tx := dbtest.AppTx(t, pool, tenantA)
	for _, view := range []string{"customer_imported", "customer_visit_metrics", "customer_active_card_balances"} {
		rows, err := tx.Query(ctx, "SELECT customer_id FROM "+view)
		if err != nil {
			t.Fatalf("query view %s as tenant A: %v", view, err)
		}
		var got []uuid.UUID
		for rows.Next() {
			var cid uuid.UUID
			if err := rows.Scan(&cid); err != nil {
				t.Fatal(err)
			}
			got = append(got, cid)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, []uuid.UUID{custA}) {
			t.Fatalf("view %s as tenant A returned %v, want [%s] (must exclude tenant B %s)", view, got, custA, custB)
		}
		var leaked int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+view+" WHERE store_id = $1", storeB).Scan(&leaked); err != nil {
			t.Fatalf("query view %s for store B: %v", view, err)
		}
		if leaked != 0 {
			t.Fatalf("view %s leaked %d rows for tenant B store", view, leaked)
		}
	}
}
