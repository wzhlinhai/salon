package orders_test

import (
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestFindOrdersByCustomerQueryDateRangeAndStatus(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, settings.Location)
	s.SetNow(now)
	s.call("set_customer_aliases", map[string]any{"id": s.customer, "aliases": []string{"老客"}}, 200)

	line := s.checkoutLine()
	openOrd := s.customerOrder(line)
	paidOrd := s.paid(s.customerOrder(line), payment("cash", "100"))
	voidOrd := s.void(s.paid(s.customerOrder(line), payment("cash", "100")))

	// 昨天的单。
	yesterday := settings.Date(now).AddDate(0, 0, -1)
	s.SetNow(yesterday.Add(12 * time.Hour))
	yestOrd := s.paid(s.customerOrder(line), payment("cash", "100"))
	s.SetNow(now)

	owner := s.MustCaller(s.Owner)
	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			// 默认今天营业日、全部状态（open + paid + voided）。
			rAll := ch.Call(t, owner, "find_orders", orders.FindOrdersInput{CustomerQuery: "老客"})
			if rAll.Status != 200 || rAll.Body["status"] != "found" || rAll.Body["total"] != float64(3) {
				t.Fatalf("all today: %v", rAll)
			}

			// 只查 open。
			rOpen := ch.Call(t, owner, "find_orders", orders.FindOrdersInput{CustomerQuery: "0001", Status: "open"})
			if rOpen.Status != 200 || rOpen.Body["total"] != float64(1) || rOpen.Body["items"].([]any)[0].(map[string]any)["id"] != openOrd["id"] {
				t.Fatalf("open: %v", rOpen)
			}

			// 只查 paid。
			rPaid := ch.Call(t, owner, "find_orders", orders.FindOrdersInput{CustomerID: &s.customer, Status: "paid"})
			if rPaid.Status != 200 || rPaid.Body["total"] != float64(1) || rPaid.Body["items"].([]any)[0].(map[string]any)["id"] != paidOrd["id"] {
				t.Fatalf("paid: %v", rPaid)
			}

			// 只查 voided。
			rVoid := ch.Call(t, owner, "find_orders", orders.FindOrdersInput{CustomerQuery: "顾客", Status: "voided"})
			if rVoid.Status != 200 || rVoid.Body["total"] != float64(1) || rVoid.Body["items"].([]any)[0].(map[string]any)["id"] != voidOrd["id"] {
				t.Fatalf("voided: %v", rVoid)
			}

			// 跨天查询（昨天到今天）。
			rRange := ch.Call(t, owner, "find_orders", orders.FindOrdersInput{
				From: yesterday.Format(time.DateOnly),
				To:   settings.Date(now).Format(time.DateOnly),
			})
			if rRange.Status != 200 || rRange.Body["total"] != float64(4) {
				t.Fatalf("2-day range: %v", rRange)
			}
			_ = yestOrd
		})
	}
}

func TestFindOrdersAmbiguousScopePermissionsAndDateRules(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, settings.Location)
	s.SetNow(now)

	stylistID, stylistToken := s.Hire("发型师甲", "105", "find-ord-stylist", s.Role("发型师"))
	otherID, _ := s.Hire("发型师乙", "106", "find-ord-other", s.Role("发型师"))
	c1 := s.call("create_customer", map[string]any{"name": "陈一", "phone": "13511112222"}, 200)["customer"].(map[string]any)
	c2 := s.call("create_customer", map[string]any{"name": "陈二", "phone": "13533334444"}, 200)["customer"].(map[string]any)
	s.call("assign_customer_responsible", map[string]any{"customer_ids": []any{c1["id"]}, "staff_id": stylistID}, 200)
	s.call("assign_customer_responsible", map[string]any{"customer_ids": []any{c2["id"]}, "staff_id": otherID}, 200)
	_ = c1
	_ = c2

	owner := s.MustCaller(s.Owner)
	stylist := s.MustCaller(stylistToken)
	stylist.Permissions[perm.CustomerView] = ops.Grant{Scope: ops.ScopeSelf}
	noOrderPerm := s.MustCaller(s.Owner)
	delete(noOrderPerm.Permissions, perm.OrderCreate)
	noCustView := s.MustCaller(s.Owner)
	delete(noCustView.Permissions, perm.CustomerView)

	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			// 重名返回 ambiguous；AI 通道手机号打码。
			amb := ch.Call(t, owner, "find_orders", orders.FindOrdersInput{CustomerQuery: "陈"})
			if amb.Status != 200 || amb.Body["status"] != "ambiguous" || len(amb.Body["candidates"].([]any)) != 2 {
				t.Fatalf("ambiguous: %v", amb)
			}
			if ch.Name == "ai" {
				for _, raw := range amb.Body["candidates"].([]any) {
					cm := raw.(map[string]any)
					if cm["phone_masked"] != true || strings.Contains(cm["phone"].(string), "1351111") || strings.Contains(cm["phone"].(string), "1353333") {
						t.Fatalf("ai leaked full phone in candidate: %v", cm)
					}
				}
			}

			// ScopeSelf 发型师搜「陈」只解析出自己负责的陈一，不暴露陈二。
			mine := ch.Call(t, stylist, "find_orders", orders.FindOrdersInput{CustomerQuery: "陈"})
			if mine.Status != 200 || mine.Body["status"] != "found" || mine.Body["customer_id"] != c1["id"] {
				t.Fatalf("scope self: %v", mine)
			}

			// 缺少 order.create 报 403。
			denied := ch.Call(t, noOrderPerm, "find_orders", orders.FindOrdersInput{})
			if denied.Status != 403 || denied.Detail() != "permission denied" {
				t.Fatalf("no order.create: %v", denied)
			}

			// 有 order.create 但无 customer.view 传 customer_query 报规则错误。
			noView := ch.Call(t, noCustView, "find_orders", orders.FindOrdersInput{CustomerQuery: "陈一"})
			if noView.Status != 409 || noView.Detail() != "需要查看顾客档案权限才能按顾客姓名、别名或手机号筛选单据" {
				t.Fatalf("no customer.view: %v", noView)
			}

			// 结束日期早于开始日期。
			badOrder := ch.Call(t, owner, "find_orders", orders.FindOrdersInput{From: "2026-04-10", To: "2026-04-09"})
			if badOrder.Status != 409 || badOrder.Detail() != "结束日期不能早于开始日期" {
				t.Fatalf("to < from: %v", badOrder)
			}

			// 超过 92 天范围。
			tooLong := ch.Call(t, owner, "find_orders", orders.FindOrdersInput{From: "2026-01-01", To: "2026-04-10"})
			if tooLong.Status != 409 || tooLong.Detail() != "查询范围不能超过 92 天" {
				t.Fatalf(">92 days: %v", tooLong)
			}
		})
	}
}

func TestFindOrdersQueryCount(t *testing.T) {
	s := open(t)
	s.SetNow(time.Date(2026, 4, 10, 12, 0, 0, 0, settings.Location))
	day := settings.Date(s.Now()).Format(time.DateOnly)
	line := s.checkoutLine()
	for range 6 {
		s.paid(s.customerOrder(line), payment("cash", "100"))
	}
	s.AssertQueryCountEqual(t, "find_orders",
		orders.FindOrdersInput{From: day, To: day, Status: "paid", Limit: 1},
		orders.FindOrdersInput{From: day, To: day, Status: "paid", Limit: 100},
		func(round int, r optest.Result) {
			if len(r.Body["items"].([]any)) != []int{1, 6}[round] {
				t.Fatal(r)
			}
		})
}

func TestFindOrdersToolDescriptionHighlights92DayLimit(t *testing.T) {
	s := open(t)
	caller := s.MustCaller(s.Owner)
	for _, tool := range s.Registry.ChatTools(caller) {
		if tool.Name != "find_orders" {
			continue
		}
		if !strings.Contains(tool.Description, "92 天") {
			t.Fatalf("find_orders description = %q, want 92-day limit", tool.Description)
		}
		props, ok := tool.Parameters["properties"].(map[string]any)
		if !ok {
			t.Fatalf("find_orders properties = %v", tool.Parameters["properties"])
		}
		for _, field := range []string{"from", "to"} {
			desc, _ := props[field].(map[string]any)["description"].(string)
			if !strings.Contains(desc, "92 天") {
				t.Fatalf("find_orders.%s description = %q, want 92-day limit", field, desc)
			}
		}
		return
	}
	t.Fatal("find_orders is not offered")
}
