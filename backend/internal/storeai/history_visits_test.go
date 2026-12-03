package storeai_test

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

// 开发库导入的历史到店（scripts/mgj/history.py，#431）：只写 checkouts、orders、order_items、order_item_positions、
// 每个历史营业日一行金额为零的 day_closes（外加一行空规则的 settings_snapshots），不写付款、业绩、客数和卡流水。
// insertHistoryVisit 里的 SQL 照写 history.py 的 build_sql，列顺序和列表见 history.py 的 *_COLUMNS；
// 两边靠 TestHistoryInsertColumnsMatchScript（读 history.py 的 *_COLUMNS 与这里的 INSERT 列表比对）和
// scripts/test_mgj.py 的 HistoryTests 对齐。一次到店是一行项目，带分类和比例；staff 依次放在槽位 1、2、3，只有槽位 1 必需。
func (s *revisitShop) insertHistoryVisit(customer uuid.UUID, day string, category uuid.UUID, staff ...uuid.UUID) {
	s.t.Helper()
	ctx := context.Background()
	tx := dbtest.AppTx(s.t, s.Pool, s.Res.TenantID)
	fail := func(err error) {
		dbtest.Rollback(s.t, tx)
		s.t.Fatal(err)
	}
	var position uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT position_id FROM item_positions WHERE item_id = $1`, s.item).Scan(&position); err != nil {
		fail(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO settings_snapshots (tenant_id, store_id, rules, digest)
		VALUES ($1, $2, '{}'::jsonb, md5('{}'::jsonb::text)) ON CONFLICT (store_id, digest) DO NOTHING`,
		s.Res.TenantID, s.Res.StoreID); err != nil {
		fail(err)
	}
	var snapshot uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM settings_snapshots WHERE store_id = $1 AND digest = md5('{}'::jsonb::text)`, s.Res.StoreID).Scan(&snapshot); err != nil {
		fail(err)
	}
	moment, err := time.ParseInLocation("2006-01-02 15:04:05", day+" 12:00:00", s.now.Location())
	if err != nil {
		fail(err)
	}
	checkout, order := uuid.New(), uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO checkouts (tenant_id, store_id, id, business_date, checked_out_by, at)
		VALUES ($1, $2, $3, $4::date, $5, $6)`,
		s.Res.TenantID, s.Res.StoreID, checkout, day, s.Res.OwnerID, moment); err != nil {
		fail(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO orders (tenant_id, store_id, id, customer_id, gender, designated, status, settings_snapshot_id, business_date, opened_by, opened_at, checkout_id)
		VALUES ($1, $2, $3, $4, 'female', false, 'paid', $5, $6::date, $7, $8, $9)`,
		s.Res.TenantID, s.Res.StoreID, order, customer, snapshot, day, s.Res.OwnerID, moment, checkout); err != nil {
		fail(err)
	}
	line := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO order_items (tenant_id, store_id, id, order_id, item_id, item_name, price, price_source, added_by, added_at, item_kind, category_id, category_ratio)
		VALUES ($1, $2, $3, $4, $5, '回访项目', 100.00, 'standard', $6, $7, 'service', $8, 50)`,
		s.Res.TenantID, s.Res.StoreID, line, order, s.item, s.Res.OwnerID, moment, category); err != nil {
		fail(err)
	}
	for index, member := range staff {
		if _, err := tx.Exec(ctx, `
			INSERT INTO order_item_positions (tenant_id, store_id, order_item_id, slot, position_id, required, staff_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			s.Res.TenantID, s.Res.StoreID, line, index+1, position, index == 0, member); err != nil {
			fail(err)
		}
	}
	dbtest.Commit(s.t, tx)
}

// insertHistoryDayClose 照 history.py 的 day_closes 行（版本 1、系统数 {}、差异 []、金额全零）写一个历史营业日的日结。
func (s *revisitShop) insertHistoryDayClose(day string) {
	s.t.Helper()
	tx := dbtest.AppTx(s.t, s.Pool, s.Res.TenantID)
	if _, err := tx.Exec(context.Background(), `
		INSERT INTO day_closes (tenant_id, store_id, business_date, version, system, differences, cash_counted, unionpay_actual, wechat_actual, alipay_actual, note, created_by)
		VALUES ($1, $2, $3::date, 1, '{}'::jsonb, '[]'::jsonb, 0, 0, 0, 0, '历史到店导入（开发库，金额为零）', $4)`,
		s.Res.TenantID, s.Res.StoreID, day, s.Res.OwnerID); err != nil {
		dbtest.Rollback(s.t, tx)
		s.t.Fatal(err)
	}
	dbtest.Commit(s.t, tx)
}

func (s *revisitShop) insertHistoryCategory() uuid.UUID {
	s.t.Helper()
	id := uuid.New()
	tx := dbtest.AppTx(s.t, s.Pool, s.Res.TenantID)
	if _, err := tx.Exec(context.Background(), `INSERT INTO item_categories (id, tenant_id, store_id, name, performance_ratio) VALUES ($1, $2, $3, '历史分类', 50)`,
		id, s.Res.TenantID, s.Res.StoreID); err != nil {
		dbtest.Rollback(s.t, tx)
		s.t.Fatal(err)
	}
	dbtest.Commit(s.t, tx)
	return id
}

// TestHistoryInsertColumnsMatchScript 读 scripts/mgj/history.py 的 *_COLUMNS，和本文件各 INSERT 的列表逐个比对，
// 脚本改了列而这里没跟上（或反过来）时失败。
func TestHistoryInsertColumnsMatchScript(t *testing.T) {
	raw, err := os.ReadFile("../../../scripts/mgj/history.py")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("history_visits_test.go")
	if err != nil {
		t.Fatal(err)
	}
	words := regexp.MustCompile(`[a-z_]+`)
	scriptColumns := func(name string) []string {
		match := regexp.MustCompile(`(?s)` + name + ` = \(([^)]*)\)`).FindStringSubmatch(string(raw))
		if match == nil {
			t.Fatalf("%s not found in history.py", name)
		}
		return words.FindAllString(regexp.MustCompile(`#[^\n]*`).ReplaceAllString(match[1], ""), -1)
	}
	for constant, table := range map[string]string{
		"CHECKOUT_COLUMNS": "checkouts", "ORDER_COLUMNS": "orders", "ITEM_COLUMNS": "order_items",
		"POSITION_COLUMNS": "order_item_positions", "DAY_CLOSE_COLUMNS": "day_closes",
	} {
		match := regexp.MustCompile(`INSERT INTO ` + table + ` \(([^)]*)\)`).FindStringSubmatch(string(source))
		if match == nil {
			t.Fatalf("no INSERT INTO %s in this file", table)
		}
		var mine []string
		for _, column := range strings.Split(match[1], ",") {
			mine = append(mine, strings.TrimSpace(column))
		}
		if got := scriptColumns(constant); !reflect.DeepEqual(got, mine) {
			t.Fatalf("%s columns differ:\n script %v\n test   %v", table, got, mine)
		}
	}
}

// withoutKeys 把 JSON 回包里指定的键（任意层）去掉再比较。
func withoutKeys(t *testing.T, body map[string]any, keys ...string) any {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	var strip func(any)
	strip = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			for _, key := range keys {
				delete(value, key)
			}
			for _, child := range value {
				strip(child)
			}
		case []any:
			for _, child := range value {
				strip(child)
			}
		}
	}
	strip(tree)
	return tree
}

// activeStaffRows 去掉员工业绩报表里什么业绩、客数、提成都是零的行：历史到店只会让员工多出一行只有项目行数的空行。
func activeStaffRows(body map[string]any) map[string]any {
	kept := []any{}
	for _, row := range body["rows"].([]any) {
		fields := row.(map[string]any)
		active := false
		for key, value := range fields {
			if text, ok := value.(string); ok && text != "0.00" && text != "0.0000" && key != "staff" {
				active = true
			}
		}
		if active {
			kept = append(kept, row)
		}
	}
	return map[string]any{"rows": kept, "totals": body["totals"]}
}

func (s *revisitShop) read(op string, payload map[string]any) map[string]any {
	s.t.Helper()
	return s.Call(s.t, s.Owner, op, payload, 200).Body
}

func TestHistoryVisitsLeaveMoneyUntouchedButFeedRevisits(t *testing.T) {
	s := openRevisit(t)
	live := s.customer("现场顾客", "13800000010")
	s.visit(live, s.a, 3) // 2026-11-24，真实结账：有付款、业绩、提成

	reads := func() map[string]any {
		return map[string]any{
			"staff_sep":  activeStaffRows(s.read("get_staff_report", map[string]any{"from": "2026-09-01", "to": "2026-09-30"})),
			"staff_nov":  activeStaffRows(s.read("get_staff_report", map[string]any{"from": "2026-11-01", "to": "2026-11-30"})),
			"commission": s.read("list_commissions", map[string]any{"date_from": "2026-09-01", "date_to": "2026-11-30"}),
			"month":      s.read("get_business_report", map[string]any{"from": "2026-09", "to": "2026-11", "granularity": "month"}),
			"live_day":   s.read("preview_day_close", map[string]any{"date": "2026-11-24"}),
			"sep_day":    s.read("preview_day_close", map[string]any{"date": "2026-09-01"}),
			"nov_day":    s.read("preview_day_close", map[string]any{"date": "2026-11-10"}),
		}
	}
	// 历史到店只多出这些计数：员工项目行数、结账笔数。其余收款、业绩、客数、提成原样不变。
	counted := []string{"service_item_lines", "checkout_count"}
	before := reads()

	lapsed := s.customer("久未到店顾客", "13800000011")
	recent := s.customer("上月顾客", "13800000012")
	category := s.insertHistoryCategory()
	s.insertHistoryVisit(lapsed, "2026-09-01", category, s.a)
	s.insertHistoryVisit(recent, "2026-11-10", category, s.a, s.b, s.Res.OwnerID)
	s.insertHistoryDayClose("2026-09-01")
	s.insertHistoryDayClose("2026-11-10")
	after := reads()

	for name, was := range before {
		if got, want := withoutKeys(t, after[name].(map[string]any), counted...), withoutKeys(t, was.(map[string]any), counted...); !reflect.DeepEqual(got, want) {
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(want)
			t.Fatalf("%s changed after history visits:\n got %s\nwant %s", name, gotJSON, wantJSON)
		}
	}
	// 真实结账的那天一笔都没多。
	if before["live_day"].(map[string]any)["checkout_count"] != after["live_day"].(map[string]any)["checkout_count"] {
		t.Fatalf("live day checkout_count changed: %v -> %v", before["live_day"], after["live_day"])
	}
	// 历史那天有一笔结账、没有收款。
	if got := after["sep_day"].(map[string]any)["checkout_count"]; got != float64(1) {
		t.Fatalf("history day checkout_count = %v, want 1", got)
	}
	if got := after["sep_day"].(map[string]any)["on_site"]; !reflect.DeepEqual(got, before["sep_day"].(map[string]any)["on_site"]) {
		t.Fatalf("history day on_site changed: %v", got)
	}

	// 历史日已有日结：日结列表里没有「有营业没日结」的历史日；今天的日结不被历史日挡住，预览照常。
	closes := s.read("list_day_closes", map[string]any{"date_from": "2026-09-01", "date_to": "2026-11-26"})
	closed := map[string]bool{}
	for _, item := range closes["items"].([]any) {
		closed[item.(map[string]any)["business_date"].(string)] = true
	}
	for _, day := range closes["business_days"].([]any) {
		if day.(string) < "2026-11-24" && !closed[day.(string)] {
			t.Fatalf("business day %v has no day close: %v", day, closes)
		}
	}
	if !closed["2026-09-01"] || !closed["2026-11-10"] {
		t.Fatalf("history days not closed: %v", closes["items"])
	}
	s.read("preview_day_close", map[string]any{"date": "2026-11-26"})
	s.read("close_day", map[string]any{"date": "2026-11-24", "cash_counted": "0", "unionpay_actual": "0", "wechat_actual": "0", "alipay_actual": "0"})

	// 回访候选看得到历史顾客：上次到店日是历史日、负责员工是第一位。
	got := s.candidateFor(lapsed)
	if got == nil || got["reason"] != "lapsed" || got["staff_id"] != s.a.String() || got["days_since_last_visit"] != float64(87) {
		t.Fatalf("history customer candidate = %v", got)
	}
	if s.candidateFor(recent) != nil {
		t.Fatalf("17 days ago is not lapsed: %v", s.candidateFor(recent))
	}
	overview := s.read("list_customer_overview", map[string]any{"customer_id": recent, "limit": 1})["items"].([]any)
	if len(overview) != 1 || overview[0].(map[string]any)["last_visit_date"] != "2026-11-10" {
		t.Fatalf("overview = %v", overview)
	}
}
