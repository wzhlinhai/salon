package closing_test

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

// businessDayIndexTables 是营业日判断（BusinessDaysInRange）里工单 #271 补索引的表。
var businessDayIndexTables = []string{
	"checkouts", "card_count_ledger", "card_adjustments", "card_upgrades", "card_refunds", "card_transfers",
	"order_voids", "card_points_ledger", "card_ledger", "debts", "debt_repayments", "red_packets",
}

// businessDayNewIndexes 是迁移 00090 新增的索引，BUSINESS_DAY_INDEX_DROP=1 时先删掉，用来量「改前」。
var businessDayNewIndexes = []string{"collection_events_first", "collection_events_range"}

func queryText(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../db/dbgen/closing.sql.go")
	if err != nil {
		t.Fatal(err)
	}
	head := "const " + name + " = `"
	text := string(raw)
	start := strings.Index(text, head)
	if start < 0 {
		t.Fatalf("generated query %s not found", name)
	}
	body := text[start+len(head):]
	return body[:strings.Index(body, "`")]
}

// TestBusinessDayIndexPerf 造一家门店约两年、另一家门店同样多的数据，对 BusinessDaysInRange（一个月）和
// CollectionEventAts 跑 EXPLAIN (ANALYZE, BUFFERS)，默认跳过；设置 BUSINESS_DAY_INDEX=1 打开（工单 #271）。
// 再设置 BUSINESS_DAY_INDEX_DROP=1 会先删掉新索引，量迁移前的计划，此时不断言。
func TestBusinessDayIndexPerf(t *testing.T) {
	if os.Getenv("BUSINESS_DAY_INDEX") != "1" {
		t.Skip("set BUSINESS_DAY_INDEX=1 to run the business day index timing")
	}
	dropped := os.Getenv("BUSINESS_DAY_INDEX_DROP") == "1"
	s := open(t)
	ctx := context.Background()
	tenant, store := s.Res.TenantID, s.Res.StoreID
	otherStore := uuid.New()
	const days, perDay = 730, 20

	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// 造数据只关心列值分布：关掉外键触发器，并去掉这些表的 CHECK 约束（测试库每个测试独占）。
	exec("SET session_replication_role = replica")
	defer func() { _, _ = conn.Exec(ctx, "RESET session_replication_role") }()
	if dropped {
		for _, ix := range businessDayNewIndexes {
			exec("DROP INDEX " + ix)
		}
		for _, tb := range businessDayIndexTables {
			exec("DROP INDEX " + tb + "_business_date")
		}
	}
	all := append(append([]string{}, businessDayIndexTables...), "collections", "collection_events")
	for _, tb := range all {
		rows, err := conn.Query(ctx, `SELECT conname FROM pg_constraint WHERE conrelid=$1::regclass AND contype='c'`, tb)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				t.Fatal(err)
			}
			names = append(names, n)
		}
		rows.Close()
		for _, n := range names {
			exec(fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", tb, n))
		}
	}

	// 通用造数：每列按类型给值；覆盖列由 over 指定。第 i 行的营业日 = start + i/perDay 天。
	fill := func(table string, rows int, over map[string]string) {
		t.Helper()
		overKeys := make([]string, 0, len(over))
		for k := range over {
			overKeys = append(overKeys, k)
		}
		cr, err := conn.Query(ctx, `SELECT a.attname, t.typname, t.typtype, t.oid FROM pg_attribute a JOIN pg_type t ON t.oid=a.atttypid
WHERE a.attrelid=$1::regclass AND a.attnum>0 AND NOT a.attisdropped AND a.attgenerated='' AND ((NOT a.atthasdef AND a.attnotnull) OR a.attname = ANY($2)) ORDER BY a.attnum`, table, overKeys)
		if err != nil {
			t.Fatal(err)
		}
		type col struct {
			name, typ, kind string
			oid             uint32
		}
		var cols []col
		for cr.Next() {
			var c col
			if err := cr.Scan(&c.name, &c.typ, &c.kind, &c.oid); err != nil {
				t.Fatal(err)
			}
			cols = append(cols, c)
		}
		cr.Close()
		var names, exprs []string
		for _, c := range cols {
			e, ok := over[c.name]
			if !ok {
				switch {
				case c.kind == "e":
					e = fmt.Sprintf("(SELECT enumlabel FROM pg_enum WHERE enumtypid=%d ORDER BY enumsortorder LIMIT 1)::%s", c.oid, c.typ)
				case c.typ == "uuid":
					e = "gen_random_uuid()"
				case c.typ == "text" || c.typ == "varchar":
					e = "'x'||i"
				case c.typ == "date":
					e = "(DATE '2025-01-01' + i/" + fmt.Sprint(perDay) + ")"
				case c.typ == "timestamptz":
					e = "(TIMESTAMPTZ '2025-01-01 00:00:00+00' + (i/" + fmt.Sprint(perDay) + ") * interval '1 day' + interval '9 hours')"
				case c.typ == "bool":
					e = "false"
				case c.typ == "jsonb" || c.typ == "json":
					e = "'{}'"
				case strings.HasPrefix(c.typ, "int") || c.typ == "numeric":
					e = "1"
				default:
					t.Fatalf("%s.%s: no filler for type %s", table, c.name, c.typ)
				}
			}
			names = append(names, c.name)
			exprs = append(exprs, e)
		}
		for _, owner := range []uuid.UUID{store, otherStore} {
			sel := strings.ReplaceAll(strings.Join(exprs, ","), "{S}", "'"+owner.String()+"'")
			exec(fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM generate_series(0,%d) i", table, strings.Join(names, ","), sel, rows-1))
		}
	}
	base := map[string]string{"tenant_id": "'" + tenant.String() + "'::uuid", "store_id": "{S}::uuid"}
	for _, tb := range businessDayIndexTables {
		fill(tb, days*perDay, base)
	}
	// 收款单：每天 perDay 张，每张 3 个事件（发生时间依次推后一小时）。
	fill("collections", days*perDay, map[string]string{"tenant_id": "'" + tenant.String() + "'::uuid", "store_id": "{S}::uuid", "id": "md5({S}||i::text)::uuid"})
	fill("collection_events", days*perDay*3, map[string]string{
		"tenant_id": "'" + tenant.String() + "'::uuid", "store_id": "{S}::uuid", "collection_id": "md5({S}||(i/3)::text)::uuid",
		"at": "(TIMESTAMPTZ '2025-01-01 00:00:00+00' + ((i/3)/" + fmt.Sprint(perDay) + ") * interval '1 day' + (i%3 + 9) * interval '1 hour')",
	})
	exec("ANALYZE")
	exec("RESET session_replication_role")

	from, to := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)
	explain := func(name string, args ...any) []string {
		t.Helper()
		tx := dbtest.AppTx(t, s.Pool, tenant)
		rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+queryText(t, name), args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		t.Logf("PERF %s dropped=%v explain:\n%s", name, dropped, strings.Join(plan, "\n"))
		for _, line := range plan {
			if strings.HasPrefix(line, "Execution Time") || strings.HasPrefix(line, "Planning Time") {
				t.Logf("PERF %s %s", name, line)
			}
		}
		return plan
	}
	check := func(plan []string, tables []string) {
		if dropped {
			return
		}
		text := strings.Join(plan, "\n")
		for _, tb := range tables {
			if regexp.MustCompile(`Seq Scan on ` + tb + `\b`).MatchString(text) {
				t.Errorf("%s: plan still has a Seq Scan", tb)
			}
			if !regexp.MustCompile(`(Index (Only )?Scan|Bitmap Heap Scan|Bitmap Index Scan)[^\n]* on ` + tb + `\b`).MatchString(text) {
				t.Errorf("%s: plan has no index scan", tb)
			}
		}
	}
	days1 := explain("businessDaysInRange", store, from, to)
	check(days1, businessDayIndexTables)
	events := explain("collectionEventAts", store, from, to.Add(24*time.Hour))
	check(events, []string{"collection_events"})
	if !dropped {
		text := strings.Join(events, "\n")
		if !strings.Contains(text, "collection_events_range") {
			t.Error("collection_events: outer window scan does not use collection_events_range")
		}
		if !strings.Contains(text, "collection_events_first") {
			t.Error("collection_events: first-event subquery does not use collection_events_first")
		}
	}

	// 数据要真的落在窗口里：两条查询在窗口内都必须有行（每店约 20 行 x 30 天 x 3 个事件）。
	tx := dbtest.AppTx(t, s.Pool, tenant)
	var dayRows, eventRows int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM ("+queryText(t, "businessDaysInRange")+") q", store, from, to).Scan(&dayRows); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM ("+queryText(t, "collectionEventAts")+") q", store, from, to.Add(24*time.Hour)).Scan(&eventRows); err != nil {
		t.Fatal(err)
	}
	t.Logf("PERF rows business_days=%d collection_event_ats=%d", dayRows, eventRows)
	if dayRows < 25 || eventRows < 1000 {
		t.Errorf("synthetic data misses the window: business_days=%d collection_event_ats=%d", dayRows, eventRows)
	}
}
