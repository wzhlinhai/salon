package reports_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestDiagnoseRevenueDropFiveBranchesAndParity(t *testing.T) {
	f := open(t)
	catCut := id(f.call("create_item_category", map[string]any{"name": "剪护类", "performance_ratio": 100}, 200)["id"])
	catColor := id(f.call("create_item_category", map[string]any{"name": "染烫类", "performance_ratio": 100}, 200)["id"])
	f.call("update_item", map[string]any{
		"id": f.item, "name": "剪发", "price": "100.00", "discountable": true,
		"labor_fee_amount": "10.00", "labor_fee_percent": nil, "active": true,
		"category_id":  catCut,
		"positions":    []any{map[string]any{"position_id": f.position, "required": true}},
		"level_prices": []any{},
	}, 200)
	colorItem := id(f.call("create_item", map[string]any{
		"name": "染发", "price": "200.00", "discountable": true,
		"labor_fee_amount": "10.00", "labor_fee_percent": nil,
		"category_id":  catColor,
		"positions":    []any{map[string]any{"position_id": f.position, "required": true}},
		"level_prices": []any{},
	}, 200)["id"])

	const (
		custAName  = "诊断顾客甲"
		custAPhone = "13800000101"
		custBName  = "诊断顾客乙"
		custBPhone = "13800000102"
	)
	custA := f.customer(custAName, custAPhone, nil)
	custB := f.customer(custBName, custBPhone, nil)

	// 基期：2026-11-01 ~ 2026-11-02（2 天），共 2 单，实收 400.00（300 现金 + 100 耗卡）
	f.now("2026-11-01", 10)
	f.checkout(f.order(custA, []uuid.UUID{f.staffA}, true, "female", colorItem, f.item), payment("cash", "300.00"))
	expiringType := id(f.call("create_card_type", map[string]any{"name": "月卡储值", "kind": "stored_value", "validity_kind": "days_after_open", "validity_days": 15}, 200)["id"])
	card := f.openCard(custB, expiringType, "500.00", "0", payment("cash", "500.00"))
	f.checkout(f.order(custB, []uuid.UUID{f.staffB}, false, "male", f.item), f.cardPayment(id(card["id"]), "100.00"))

	// 基期打卡：staffA 8 小时，staffB 6 小时（共 2 人天，14.0 小时）
	insertPunch := func(staffID uuid.UUID, day string, hour int) {
		t.Helper()
		d, err := time.ParseInLocation(settings.DateLayout, day, settings.Location)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(d.Year(), d.Month(), d.Day(), hour, 0, 0, 0, settings.Location)
		tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
		dbtest.Exec(t, tx, `INSERT INTO punches (tenant_id,store_id,staff_id,at,business_date,source,reason,created_by) VALUES ($1,$2,$3,$4,$5,'self','',$3)`,
			f.Res.TenantID, f.Res.StoreID, staffID, at, day)
		dbtest.Commit(t, tx)
	}
	insertPunch(f.staffA, "2026-11-01", 9)
	insertPunch(f.staffA, "2026-11-01", 17)
	insertPunch(f.staffB, "2026-11-01", 10)
	insertPunch(f.staffB, "2026-11-01", 16)

	// 目标期：2026-11-03 ~ 2026-11-04（2 天），仅 1 单剪发 100.00 现金 + 30.00 售后退款 + 1 次返工 + 1 张未关联团购券
	f.now("2026-11-03", 12)
	targetOrder := f.checkout(f.order(custB, []uuid.UUID{f.staffB}, true, "male", f.item), payment("cash", "100.00"))
	refAS := f.call("create_aftersale", map[string]any{
		"order_id": targetOrder["id"], "type": "partial_refund", "reason": "效果不满意",
		"refund_lines": []any{payment("cash", "30.00")},
	}, 200)
	f.call("approve_aftersale", map[string]any{"id": refAS["id"]}, 200)
	redoAS := f.call("create_aftersale", map[string]any{
		"order_id": targetOrder["id"], "type": "redo", "reason": "微调刘海",
	}, 200)
	f.call("approve_aftersale", map[string]any{"id": redoAS["id"]}, 200)

	// 目标期打卡：仅 staffB 打卡 4 小时（共 1 人天，4.0 小时）
	insertPunch(f.staffB, "2026-11-03", 10)
	insertPunch(f.staffB, "2026-11-03", 14)

	// 目标期插入 1 张已核销但未关联单据的团购券
	{
		at := time.Date(2026, 11, 3, 15, 0, 0, 0, settings.Location)
		tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
		dbtest.Exec(t, tx, `INSERT INTO coupon_redemptions (tenant_id,store_id,platform,coupon_code,idempotency_key,status,redeemed_at,redeemed_by,created_at) VALUES ($1,$2,'meituan','MT9988','idem-diag-1','redeemed',$3,$4,$3)`,
			f.Res.TenantID, f.Res.StoreID, at, f.Res.OwnerID)
		dbtest.Commit(t, tx)
	}

	// 在 HTTP 和 AI 两条通道上跑同一组查询（省略 baseline_from / baseline_to，自动计算紧邻等长基期）
	owner := f.MustCaller(f.Owner)
	args := map[string]any{"from": "2026-11-03", "to": "2026-11-04"}
	var firstRaw string
	for _, ch := range f.Channels() {
		r := ch.Call(t, owner, "diagnose_revenue_drop", args)
		if r.Status != 200 {
			t.Fatalf("%s diagnose_revenue_drop: %d %v", ch.Name, r.Status, r.Body)
		}
		rawBytes, err := json.Marshal(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		raw := string(rawBytes)
		if firstRaw == "" {
			firstRaw = raw
		} else if raw != firstRaw {
			t.Fatalf("HTTP and AI responses differ:\nfirst=%s\n%s=%s", firstRaw, ch.Name, raw)
		}

		// 1. 绝不含顾客姓名或手机号
		for _, secret := range []string{custAName, custAPhone, custBName, custBPhone} {
			if strings.Contains(raw, secret) {
				t.Fatalf("%s leaked customer PII %q in response: %s", ch.Name, secret, raw)
			}
		}

		// 2. 自动基期校验
		period := r.Body["period"].(map[string]any)
		base := r.Body["baseline"].(map[string]any)
		if period["from"] != "2026-11-03" || period["to"] != "2026-11-04" || int(period["days"].(float64)) != 2 {
			t.Fatalf("unexpected period: %#v", period)
		}
		if base["from"] != "2026-11-01" || base["to"] != "2026-11-02" || int(base["days"].(float64)) != 2 || base["auto_computed"] != true {
			t.Fatalf("unexpected baseline: %#v", base)
		}

		// 3. 分支 1：量价拆解
		vvt := r.Body["volume_vs_ticket"].(map[string]any)
		if int(vvt["baseline_orders"].(float64)) != 2 || int(vvt["target_orders"].(float64)) != 1 || int(vvt["orders_delta"].(float64)) != -1 {
			t.Fatalf("orders mismatch: %#v", vvt)
		}
		if vvt["baseline_revenue"] != "400.00" || vvt["target_revenue"] != "100.00" || vvt["revenue_delta"] != "-300.00" || vvt["revenue_delta_pct"] != "-75.00" {
			t.Fatalf("revenue mismatch: %#v", vvt)
		}
		if vvt["baseline_aov"] != "200.00" || vvt["target_aov"] != "100.00" || vvt["aov_delta"] != "-100.00" {
			t.Fatalf("aov mismatch: %#v", vvt)
		}
		if vvt["volume_effect"] != "-200.00" || vvt["ticket_effect"] != "-100.00" {
			t.Fatalf("volume/ticket decomposition mismatch: %#v", vvt)
		}
		if vvt["baseline_card_consumption"] != "100.00" || vvt["target_card_consumption"] != "0.00" || vvt["card_consumption_delta"] != "-100.00" {
			t.Fatalf("card consumption mismatch: %#v", vvt)
		}

		// 4. 分支 2：项目与类别归因
		items := r.Body["items"].(map[string]any)
		topItems := items["top_declining_items"].([]any)
		if len(topItems) != 2 {
			t.Fatalf("top_declining_items = %#v", topItems)
		}
		firstItem := topItems[0].(map[string]any)
		if firstItem["item_name"] != "染发" || firstItem["category_name"] != "染烫类" || firstItem["revenue_delta"] != "-200.00" {
			t.Fatalf("top declining item = %#v", firstItem)
		}
		topCats := items["top_declining_categories"].([]any)
		if len(topCats) != 2 || topCats[0].(map[string]any)["category_name"] != "染烫类" || topCats[0].(map[string]any)["revenue_delta"] != "-200.00" {
			t.Fatalf("top declining categories = %#v", topCats)
		}

		// 5. 分支 3：发型师产能与考勤
		stylists := r.Body["stylists"].(map[string]any)
		if int(stylists["baseline_punch_days"].(float64)) != 2 || int(stylists["target_punch_days"].(float64)) != 1 || int(stylists["punch_days_delta"].(float64)) != -1 {
			t.Fatalf("punch days mismatch: %#v", stylists)
		}
		if stylists["baseline_punch_hours"] != "14.0" || stylists["target_punch_hours"] != "4.0" || stylists["punch_hours_delta"] != "-10.0" {
			t.Fatalf("punch hours mismatch: %#v", stylists)
		}
		topStylists := stylists["top_declining_stylists"].([]any)
		if len(topStylists) != 1 || topStylists[0].(map[string]any)["staff_name"] != "员工甲" || topStylists[0].(map[string]any)["performance_delta"] != "-300.00" {
			t.Fatalf("top declining stylists = %#v", topStylists)
		}

		// 6. 分支 4：团购与售后冲击
		cr := r.Body["channel_and_refunds"].(map[string]any)
		if int(cr["target_unlinked_coupons"].(float64)) != 1 || int(cr["target_redeemed_coupons"].(float64)) != 1 {
			t.Fatalf("unlinked coupons mismatch: %#v", cr)
		}
		if cr["target_aftersale_refund_amount"] != "30.00" || int(cr["target_aftersale_refund_count"].(float64)) != 1 || int(cr["target_aftersale_redo_count"].(float64)) != 1 {
			t.Fatalf("aftersale shock mismatch: %#v", cr)
		}

		// 7. 分支 5：新老客群与卡池拖累
		cohort := r.Body["customer_cohort"].(map[string]any)
		if int(cohort["baseline_new_customers"].(float64)) != 2 || int(cohort["target_new_customers"].(float64)) != 0 || int(cohort["new_customers_delta"].(float64)) != -2 {
			t.Fatalf("new customers mismatch: %#v", cohort)
		}
		if int(cohort["expiring_cards_in_30_days"].(float64)) != 1 {
			t.Fatalf("expiring cards mismatch: %#v", cohort)
		}

		// 8. PrimaryDrivers 与 SuggestedFollowups + ai.NumberFacts 兼容性
		drivers := r.Body["primary_drivers"].([]any)
		if len(drivers) == 0 || int(drivers[0].(map[string]any)["rank"].(float64)) != 1 {
			t.Fatalf("primary_drivers = %#v", drivers)
		}
		followups := r.Body["suggested_followups"].([]any)
		if len(followups) < 3 {
			t.Fatalf("suggested_followups = %#v", followups)
		}

		facts := ai.NewNumberFacts()
		facts.AddTool(raw)
		var narration strings.Builder
		for _, d := range drivers {
			narration.WriteString(d.(map[string]any)["summary"].(string) + "\n")
		}
		if probs := facts.Check(narration.String()); len(probs.Numbers()) > 0 {
			t.Fatalf("driver summaries contain numbers rejected by ai.NumberFacts: %v", probs)
		}
	}
}

func TestDiagnoseRevenueDropPermissionsAndValidation(t *testing.T) {
	f := open(t)
	owner := f.MustCaller(f.Owner)

	// 缺少 report.view 权限时 HTTP 和 AI 均返回 403 且 detail 为 permission denied
	denied := owner
	denied.Permissions = map[ops.Permission]ops.Grant{}
	for k, g := range owner.Permissions {
		if string(k) != "report.view" {
			denied.Permissions[k] = g
		}
	}
	for _, ch := range f.Channels() {
		got := ch.Call(t, denied, "diagnose_revenue_drop", map[string]any{"from": "2026-11-01", "to": "2026-11-02"})
		if got.Status != 403 || got.Detail() != "permission denied" {
			t.Fatalf("%s permission check: %d %q", ch.Name, got.Status, got.Detail())
		}
	}

	// 日期范围与基期参数校验
	for _, tc := range []struct {
		args   map[string]any
		detail string
	}{
		{map[string]any{"from": "2026-11-05", "to": "2026-11-01"}, "开始营业日不能晚于结束营业日"},
		{map[string]any{"from": "2026-01-01", "to": "2026-04-04"}, "查询范围最多 92 天"},
		{map[string]any{"from": "2026-11-03", "to": "2026-11-04", "baseline_from": "2026-11-01"}, "对比基期的开始和结束营业日需同时填写"},
		{map[string]any{"from": "2026-11-03", "to": "2026-11-04", "baseline_to": "2026-11-02"}, "对比基期的开始和结束营业日需同时填写"},
		{map[string]any{"from": "2026-11-03", "to": "2026-11-04", "baseline_from": "2026-11-02", "baseline_to": "2026-11-01"}, "开始营业日不能晚于结束营业日"},
	} {
		for _, ch := range f.Channels() {
			got := ch.Call(t, owner, "diagnose_revenue_drop", tc.args)
			if got.Status != 409 || got.Detail() != tc.detail {
				t.Fatalf("%s args=%v: got %d %q, want 409 %q", ch.Name, tc.args, got.Status, got.Detail(), tc.detail)
			}
		}
	}
}

func TestDiagnoseRevenueDropEdgeCasesAndMultiStoreIsolation(t *testing.T) {
	f := open(t)
	cust := f.customer("边界顾客", "13800000109", nil)
	f.now("2026-11-05", 12)
	f.checkout(f.order(cust, []uuid.UUID{f.staffA}, true, "female", f.item), payment("cash", "100.00"))
	owner := f.MustCaller(f.Owner)

	// 1. 基期为零：不报错，revenue_delta_pct 为 nil，volume_effect = 100.00，ticket_effect = 0.00，primary_drivers 为 stable
	zeroBase := f.call("diagnose_revenue_drop", map[string]any{"from": "2026-11-05", "to": "2026-11-05"}, 200)
	vvt := zeroBase["volume_vs_ticket"].(map[string]any)
	if vvt["baseline_revenue"] != "0.00" || vvt["target_revenue"] != "100.00" || vvt["revenue_delta_pct"] != nil {
		t.Fatalf("zero baseline vvt = %#v", vvt)
	}
	if vvt["volume_effect"] != "100.00" || vvt["ticket_effect"] != "0.00" {
		t.Fatalf("zero baseline effects = %#v", vvt)
	}
	if zeroBase["primary_drivers"].([]any)[0].(map[string]any)["dimension"] != "stable" {
		t.Fatalf("zero baseline drivers = %#v", zeroBase["primary_drivers"])
	}

	// 2. 营收相等（显式指定相同区间）：所有变化均为 0，下滑列表均为空数组
	equal := f.call("diagnose_revenue_drop", map[string]any{
		"from": "2026-11-05", "to": "2026-11-05",
		"baseline_from": "2026-11-05", "baseline_to": "2026-11-05",
	}, 200)
	if equal["baseline"].(map[string]any)["auto_computed"] != nil {
		t.Fatalf("explicit baseline must not be auto_computed: %#v", equal["baseline"])
	}
	eqVVT := equal["volume_vs_ticket"].(map[string]any)
	if eqVVT["revenue_delta"] != "0.00" || eqVVT["volume_effect"] != "0.00" || eqVVT["ticket_effect"] != "0.00" {
		t.Fatalf("equal vvt = %#v", eqVVT)
	}
	if len(equal["items"].(map[string]any)["top_declining_items"].([]any)) != 0 ||
		len(equal["stylists"].(map[string]any)["top_declining_stylists"].([]any)) != 0 {
		t.Fatalf("equal period should have no declining rows: %#v", equal)
	}

	// 3. 多门店隔离：另一门店看不到本店任何数据
	other := owner
	other.StoreID = uuid.New()
	for _, ch := range f.Channels() {
		got := ch.Call(t, other, "diagnose_revenue_drop", map[string]any{"from": "2026-11-05", "to": "2026-11-05"})
		if got.Status != 200 {
			t.Fatalf("%s other store: %d %v", ch.Name, got.Status, got.Body)
		}
		ov := got.Body["volume_vs_ticket"].(map[string]any)
		if ov["target_revenue"] != "0.00" || int(ov["target_orders"].(float64)) != 0 {
			t.Fatalf("%s other store leaked data: %#v", ch.Name, ov)
		}
	}
}

func TestDiagnoseRevenueDropQueryCount(t *testing.T) {
	f := open(t)
	custA := f.customer("计数诊断甲", "13800000111", nil)
	f.now("2026-11-01", 12)
	f.checkout(f.order(custA, []uuid.UUID{f.staffA}, true, "female", f.item), payment("cash", "100.00"))
	f.now("2026-11-02", 12)
	f.checkout(f.order(custA, []uuid.UUID{f.staffA}, true, "female", f.item), payment("cash", "100.00"))

	counter := &reportQueryCounter{}
	config := f.Pool.Config().Copy()
	config.ConnConfig.Tracer = counter
	pool, err := db.NewPoolWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	app := optest.New(t, pool)
	caller := f.MustCaller(f.Owner)

	baseline := map[string]int64{}
	for _, ch := range app.Channels() {
		counter.count.Store(0)
		r := ch.Call(t, caller, "diagnose_revenue_drop", map[string]any{"from": "2026-11-02", "to": "2026-11-02"})
		if r.Status != 200 {
			t.Fatalf("%s baseline call failed: %d %v", ch.Name, r.Status, r.Body)
		}
		baseline[ch.Name] = counter.count.Load()
	}

	// 增加多位顾客、多张单、多个项目、多天范围，查询次数必须保持恒定
	custB := f.customer("计数诊断乙", "13800000112", nil)
	for _, day := range []string{"2026-11-03", "2026-11-04", "2026-11-05"} {
		f.now(day, 12)
		f.checkout(f.order(custA, []uuid.UUID{f.staffA}, true, "female", f.item, f.goods), payment("cash", "150.00"))
		f.checkout(f.order(custB, []uuid.UUID{f.staffB}, false, "male", f.item), payment("cash", "100.00"))
	}
	for _, ch := range app.Channels() {
		counter.count.Store(0)
		r := ch.Call(t, caller, "diagnose_revenue_drop", map[string]any{"from": "2026-11-03", "to": "2026-11-05"})
		if r.Status != 200 {
			t.Fatalf("%s expanded call failed: %d %v", ch.Name, r.Status, r.Body)
		}
		if got := counter.count.Load(); got != baseline[ch.Name] {
			t.Fatalf("%s diagnose_revenue_drop query count grew: %d -> %d", ch.Name, baseline[ch.Name], got)
		}
	}
}
