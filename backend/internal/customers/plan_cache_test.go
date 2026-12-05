package customers_test

import (
	"context"
	"strings"
	"testing"
)

// TestOverviewQueriesNeverUseGenericPlan 守 #535：顾客概览的分组计数和列表在同一连接上反复执行，
// 预编译语句不能落到通用计划上（通用计划把各 CTE 的基数估成 1，大数据量下慢约 8 倍）。
func TestOverviewQueriesNeverUseGenericPlan(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	s.create(map[string]any{"name": "计划缓存顾客", "phone": "13900000535"})
	for range 10 {
		s.call("get_customer_segments", map[string]any{}, 200)
		s.call("list_customer_overview", map[string]any{"limit": 20}, 200)
	}
	// 顺序调用复用同一条池连接；再取一条连接查它缓存的预编译语句。
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	rows, err := conn.Query(ctx, "SELECT statement, generic_plans, custom_plans FROM pg_prepared_statements")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]int64{}
	for rows.Next() {
		var statement string
		var generic, custom int64
		if err := rows.Scan(&statement, &generic, &custom); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"CustomerOverviewSegments", "ListCustomerOverview"} {
			if strings.Contains(statement, "-- name: "+name+" :") {
				seen[name] = custom
				if generic != 0 {
					t.Errorf("%s ran %d times with the generic plan (custom %d)", name, generic, custom)
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"CustomerOverviewSegments", "ListCustomerOverview"} {
		if seen[name] < 8 {
			t.Errorf("%s: expected >= 8 custom plans on this connection, got %d (calls landed on another connection?)", name, seen[name])
		}
	}
}
