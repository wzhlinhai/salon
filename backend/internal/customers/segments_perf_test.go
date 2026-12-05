package customers_test

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// segmentsQuerySQL 取出已生成的分组计数查询原文，用来在同一份 SQL 上跑 EXPLAIN。
func segmentsQuerySQL(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../db/dbgen/customers_overview_segments.sql.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	const head = "const customerOverviewSegments = `"
	start := strings.Index(text, head)
	if start < 0 {
		t.Fatal("generated segments query not found")
	}
	body := text[start+len(head):]
	return body[:strings.Index(body, "`")]
}

// TestCustomerSegmentsPerf 在 3000 位顾客、30000 张已结账单上测 get_customer_segments 的冷、热耗时，
// 默认跳过；设置 SEGMENTS_PERF=1 打开（工单 #260）。
func TestCustomerSegmentsPerf(t *testing.T) {
	if os.Getenv("SEGMENTS_PERF") != "1" {
		t.Skip("set SEGMENTS_PERF=1 to run the customer segments timing")
	}
	s := open(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, settings.Location)
	s.SetNow(now)
	today := settings.Date(now)
	dayStart := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, settings.Location)
	tenant, store, owner := s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}

	exec(`INSERT INTO customers (tenant_id,store_id,name,phone,created_by)
SELECT $1,$2,'压测顾客'||i,'139'||lpad(i::text,8,'0'),$3 FROM generate_series(1,3000) i`, tenant, store, owner)
	var snapshot, checkout uuid.UUID
	if err := s.Pool.QueryRow(ctx, `INSERT INTO settings_snapshots (tenant_id,store_id,rules,digest) VALUES ($1,$2,'{}','segments-perf') RETURNING id`, tenant, store).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if err := s.Pool.QueryRow(ctx, `INSERT INTO checkouts (tenant_id,store_id,business_date,checked_out_by) VALUES ($1,$2,$3,$4) RETURNING id`, tenant, store, today, owner).Scan(&checkout); err != nil {
		t.Fatal(err)
	}
	// 30000 张已结账单平均分给 3000 位顾客，营业日分布在近 12 个月。
	exec(`INSERT INTO orders (tenant_id,store_id,customer_id,gender,designated,settings_snapshot_id,business_date,opened_by,status,checkout_id)
SELECT $1,$2,c.id,'female',false,$3,$4::date-(g%365),$5,'paid',$6
FROM generate_series(0,29999) g
JOIN (SELECT id,(row_number() OVER (ORDER BY phone))-1 AS n FROM customers WHERE store_id=$2) c ON c.n=g%3000`,
		tenant, store, snapshot, today, owner, checkout)
	// 今天 150 张有效预约加 20 张已取消，未来 600 张，过去 1500 张已完成；同一位员工的待到店预约不能重叠，所以用一分钟的格子。
	exec(`INSERT INTO appointments (tenant_id,store_id,staff_id,customer_id,kind,starts_at,ends_at,status,created_by)
SELECT $1,$2,$3,c.id,'appointment',$4::timestamptz+make_interval(hours=>8,mins=>g),$4::timestamptz+make_interval(hours=>8,mins=>g+1),
       (ARRAY['pending','confirmed','completed'])[g%3+1],$3
FROM generate_series(0,149) g
JOIN (SELECT id,(row_number() OVER (ORDER BY phone))-1 AS n FROM customers WHERE store_id=$2) c ON c.n=g*7`, tenant, store, owner, dayStart)
	exec(`INSERT INTO appointments (tenant_id,store_id,staff_id,customer_id,kind,starts_at,ends_at,status,created_by)
SELECT $1,$2,$3,c.id,'appointment',$4::timestamptz+make_interval(hours=>20,mins=>g),$4::timestamptz+make_interval(hours=>20,mins=>g+1),'cancelled',$3
FROM generate_series(0,19) g
JOIN (SELECT id,(row_number() OVER (ORDER BY phone))-1 AS n FROM customers WHERE store_id=$2) c ON c.n=g*11+1`, tenant, store, owner, dayStart)
	exec(`INSERT INTO appointments (tenant_id,store_id,staff_id,customer_id,kind,starts_at,ends_at,status,created_by)
SELECT $1,$2,$3,c.id,'appointment',$4::timestamptz+make_interval(days=>1+g%30,hours=>8,mins=>g/30),$4::timestamptz+make_interval(days=>1+g%30,hours=>8,mins=>g/30+1),'pending',$3
FROM generate_series(0,599) g
JOIN (SELECT id,(row_number() OVER (ORDER BY phone))-1 AS n FROM customers WHERE store_id=$2) c ON c.n=(g*5)%3000`, tenant, store, owner, dayStart)
	exec(`INSERT INTO appointments (tenant_id,store_id,staff_id,customer_id,kind,starts_at,ends_at,status,created_by)
SELECT $1,$2,$3,c.id,'appointment',$4::timestamptz-make_interval(days=>1+g%300,hours=>-8),$4::timestamptz-make_interval(days=>1+g%300,hours=>-8,mins=>-30),'completed',$3
FROM generate_series(0,1499) g
JOIN (SELECT id,(row_number() OVER (ORDER BY phone))-1 AS n FROM customers WHERE store_id=$2) c ON c.n=(g*3)%3000`, tenant, store, owner, dayStart)
	// 一张储值卡类型，600 位顾客各一张有效储值卡。
	cardType := idOf(s.call("create_card_type", map[string]any{"name": "压测储值卡", "kind": "stored_value", "validity_kind": "none"}, 200)["id"])
	exec(`INSERT INTO cards (tenant_id,store_id,customer_id,card_type_id,opened_at,created_by)
SELECT $1,$2,c.id,$3,$4,$5 FROM customers c WHERE c.store_id=$2 AND c.phone < '13900000601'`, tenant, store, cardType, now, owner)
	exec(`INSERT INTO card_ledger (tenant_id,store_id,card_id,kind,principal_before,principal_delta,principal_after,bonus_before,bonus_delta,bonus_after,business_date,actor_id)
SELECT $1,$2,id,'open',0,500,500,0,50,50,$3,$4 FROM cards WHERE store_id=$2`, tenant, store, today, owner)
	exec(`ANALYZE`)

	callMillis := func() float64 {
		t.Helper()
		begin := time.Now()
		r := s.Call(t, s.Owner, "get_customer_segments", map[string]any{}, 200)
		took := time.Since(begin)
		if r.Body["all"].(map[string]any)["count"].(float64) != 3000 {
			t.Fatalf("segments all = %v", r.Body["all"])
		}
		return float64(took.Microseconds()) / 1000
	}
	// 冷：关掉池里的全部连接，随后第一次调用走新连接（新的后端进程，没有计划和目录缓存）。
	s.Pool.Reset()
	cold := callMillis()
	// 冷调用是这条连接上的第 1 次执行；再连跑 12 次（第 2–13 次执行）。预编译语句第 6 次执行起可能改用通用计划（工单 #535），
	// 所以 runs[:4] 是第 2–5 次，runs[4:] 是第 6–13 次，后者的中位数不应明显变慢。
	runs := make([]float64, 12)
	for i := range runs {
		runs[i] = callMillis()
	}
	median := func(v []float64) float64 {
		c := append([]float64(nil), v...)
		sort.Float64s(c)
		return c[len(c)/2]
	}
	early, late := median(runs[:4]), median(runs[4:])
	t.Logf("PERF cold_ms=%.1f early_median_ms=%.1f late_median_ms=%.1f in_call_order_ms=%v", cold, early, late, runs)
	if late > 2*early {
		t.Errorf("segments slowed from the 6th execution on: median of executions 2-5 %.1f ms, of 6-13 %.1f ms (generic plan?)", early, late)
	}

	// EXPLAIN 在同一份查询上，以 salon_app 身份和租户上下文执行，与线上一致。
	tx := dbtest.AppTx(t, s.Pool, tenant)
	rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+segmentsQuerySQL(t),
		int32(90), store, (*uuid.UUID)(nil), (*uuid.UUID)(nil), "", today, now, dayStart, dayStart.Add(24*time.Hour), int32(30))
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
	t.Logf("PERF explain:\n%s", strings.Join(plan, "\n"))
	for _, line := range plan {
		if strings.HasPrefix(line, "Execution Time") || strings.HasPrefix(line, "Planning Time") {
			t.Logf("PERF %s", line)
		}
	}
	rows.Close()

	// 预编译语句执行五次后 PostgreSQL 可能改用通用计划（驱动默认缓存预编译语句），单独量一次通用计划的执行时间。
	genericTx := dbtest.AppTx(t, s.Pool, tenant)
	for _, stmt := range []string{"SET LOCAL plan_cache_mode = force_generic_plan", "PREPARE segments_generic AS " + segmentsQuerySQL(t)} {
		if _, err := genericTx.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	literal := fmt.Sprintf("EXECUTE segments_generic(90, '%s', NULL, NULL, '', '%s', '%s', '%s', '%s', 30)", store,
		today.Format("2006-01-02"), now.Format(time.RFC3339), dayStart.Format(time.RFC3339), dayStart.Add(24*time.Hour).Format(time.RFC3339))
	genericRows, err := genericTx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+literal)
	if err != nil {
		t.Fatal(err)
	}
	defer genericRows.Close()
	var generic []string
	for genericRows.Next() {
		var line string
		if err := genericRows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		generic = append(generic, line)
	}
	if err := genericRows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("PERF generic plan explain:\n%s", strings.Join(generic, "\n"))
}
