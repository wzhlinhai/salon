package drafts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// composeShop 是草稿组测试的门店：一位发型师、一个项目、一位顾客和她的储值卡（余额 500）。
type composeShop struct {
	*optest.Shop
	stylist  uuid.UUID
	item     uuid.UUID
	customer uuid.UUID
	card     uuid.UUID
}

func newComposeShop(t *testing.T) *composeShop {
	t.Helper()
	s := &composeShop{Shop: optest.OpenShop(t)}
	s.SetNow(settings.Date(s.Now()).Add(12 * time.Hour))
	s.stylist, _ = s.Hire("王师傅", "002", "compose-stylist")
	position := idOf(t, call(t, s.Shop, s.Owner, "create_position", map[string]any{"name": "大工"}).Body)
	cardType := idOf(t, call(t, s.Shop, s.Owner, "create_card_type", map[string]any{"name": "会员卡", "kind": "stored_value", "validity_kind": "none"}).Body)
	s.item = idOf(t, call(t, s.Shop, s.Owner, "create_item", map[string]any{
		"name": "剪发", "price": "100.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions": []any{map[string]any{"position_id": position, "required": true}}, "level_prices": []any{}, "member_prices": []any{},
	}).Body)
	s.customer = idOf(t, call(t, s.Shop, s.Owner, "create_customer", map[string]any{"name": "王姐", "phone": "13800000009"}).Body["customer"].(map[string]any))
	s.card = idOf(t, call(t, s.Shop, s.Owner, "open_card", map[string]any{
		"customer_id": s.customer, "card_type_id": cardType, "principal": "500.00", "bonus": "0.00",
		"sales_staff_ids": []uuid.UUID{s.stylist}, "payments": []any{map[string]any{"method": "cash", "amount": "500.00"}},
	}).Body)
	return s
}

// soon 是明天上午十点，在「最多预约 30 天内」之内。
func (s *composeShop) soon() string {
	return settings.Date(s.Now()).Add(34 * time.Hour).Format(time.RFC3339)
}

func idOf(t *testing.T, body map[string]any) uuid.UUID {
	t.Helper()
	raw, ok := body["id"].(string)
	if !ok {
		t.Fatalf("no id in %v", body)
	}
	return uuid.MustParse(raw)
}

func (s *composeShop) open() map[string]any {
	return map[string]any{"operation": "open_order", "params": map[string]any{
		"customer_id": s.customer, "gender": "female", "designated": true,
		"items": []any{map[string]any{"item_id": s.item, "staff": []any{map[string]any{"slot": 1, "staff_id": s.stylist}}}},
	}}
}

func (s *composeShop) checkout(order any, amount string) map[string]any {
	return map[string]any{"operation": "checkout_orders", "params": map[string]any{"orders": []any{map[string]any{
		"order_id": order, "payments": []any{map[string]any{"method": "card", "card_id": s.card, "amount": amount}},
	}}}}
}

func customerStep(name string) map[string]any {
	return map[string]any{"operation": "create_customer", "params": map[string]any{"name": name}}
}

func (s *composeShop) draft(t *testing.T, token string, steps ...any) map[string]any {
	t.Helper()
	r := s.attempt(t, token, steps...)
	if r.Status != 200 {
		t.Fatalf("compose_draft: %d %s", r.Status, r.Detail())
	}
	return r.Body
}

func (s *composeShop) attempt(t *testing.T, token string, steps ...any) optest.Result {
	t.Helper()
	if steps == nil {
		steps = []any{}
	}
	return s.HTTPWithToken(t, token, "compose_draft", map[string]any{"steps": steps, "summary": "一组草稿", "utterance": "连着做"})
}

func stepsOf(t *testing.T, d map[string]any) []map[string]any {
	t.Helper()
	raw, ok := d["steps"].([]any)
	if !ok {
		t.Fatalf("draft has no steps: %v", d)
	}
	out := make([]map[string]any, len(raw))
	for i, step := range raw {
		out[i] = step.(map[string]any)
	}
	return out
}

func TestComposeRejectsOperationsThatAreNotDraftable(t *testing.T) {
	s := newComposeShop(t)
	for _, operation := range []string{"list_drafts", "create_draft", "compose_draft", "confirm_draft", "update_draft_params", "no_such_operation"} {
		r := s.attempt(t, s.Owner, customerStep("甲"), map[string]any{"operation": operation, "params": map[string]any{}})
		rejected(t, r, 422, "第 2 步（"+operation+"）不是可起草的写操作，不能放进草稿组")
	}
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); n != 0 {
		t.Fatalf("drafts = %d", n)
	}
}

func TestComposeStepCountLimits(t *testing.T) {
	s := newComposeShop(t)
	const limit = "草稿组最少 2 步、最多 5 步"
	rejected(t, s.attempt(t, s.Owner, customerStep("甲")), 422, limit)
	rejected(t, s.attempt(t, s.Owner), 422, limit)
	six := make([]any, 6)
	five := make([]any, 5)
	for i := range six {
		six[i] = customerStep("顾客" + string(rune('A'+i)))
	}
	copy(five, six)
	rejected(t, s.attempt(t, s.Owner, six...), 422, limit)
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); n != 0 {
		t.Fatalf("drafts after rejects = %d", n)
	}
	d := s.draft(t, s.Owner, five...)
	if len(stepsOf(t, d)) != 5 {
		t.Fatal(d)
	}
	two := s.draft(t, s.Owner, customerStep("丙"), customerStep("丁"))
	if len(stepsOf(t, two)) != 2 {
		t.Fatal(two)
	}
}

func TestComposeChecksEveryStepPermission(t *testing.T) {
	s := newComposeShop(t)
	role := call(t, s.Shop, s.Owner, "create_role", map[string]any{"name": "只能建顾客", "permissions": []any{map[string]any{"permission": "customer.edit"}, map[string]any{"permission": "customer.view"}}}).Body["id"].(string)
	_, token := s.Hire("员工", "003", "compose-limited", uuid.MustParse(role))
	// 第 1 步有权限、第 2 步没有：整组被拒，报第 2 步，没有草稿。
	r := s.attempt(t, token, customerStep("甲"), s.open())
	rejected(t, r, 403, "第 2 步（open_order）：permission denied")
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); n != 0 {
		t.Fatalf("drafts = %d", n)
	}
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", ""); n != 1 {
		t.Fatalf("customers = %d", n)
	}
}

func TestComposeReferencesPointOnlyToEarlierSteps(t *testing.T) {
	s := newComposeShop(t)
	for name, ref := range map[string]string{
		"self":    "$2.id",
		"later":   "$3.id",
		"missing": "$9.id",
		"zero":    "$0.id",
	} {
		t.Run(name, func(t *testing.T) {
			r := s.attempt(t, s.Owner, s.open(), s.checkout(ref, "100.00"), customerStep("丙"))
			rejected(t, r, 422, "第 2 步（checkout_orders）：invalid arguments: 引用 "+ref+" 不对：第 2 步只能引用前面的步（第 1 到 1 步）")
		})
	}
	// 取不到值的路径：试跑时报错，不建草稿。
	r := s.attempt(t, s.Owner, s.open(), s.checkout("$1.no_such_field", "100.00"))
	rejected(t, r, 422, "第 2 步（checkout_orders）：invalid arguments: 引用 $1.no_such_field 在第 1 步的结果里取不到值")
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", "") + dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_draft_steps", ""); n != 0 {
		t.Fatalf("rows left = %d", n)
	}
}

// 新顾客加开单，模型把第 2 步写成 $1.id：错误里要告诉它该写 $1.customer.id，且不带手机号等值。
func TestComposeBadReferenceHintsAvailablePaths(t *testing.T) {
	s := newComposeShop(t)
	open := s.open()
	open["params"].(map[string]any)["customer_id"] = "$1.id"
	create := map[string]any{"operation": "create_customer", "params": map[string]any{"name": "李小姐", "phone": "13900001111"}}
	r := s.attempt(t, s.Owner, create, open)
	rejected(t, r, 422, "第 2 步（open_order）：invalid arguments: 引用 $1.id 在第 1 步的结果里取不到值；第 1 步的结果里能引用的有：")
	rejected(t, r, 422, "$1.customer.id")
	for _, leak := range []string{"13900001111", "李小姐"} {
		if strings.Contains(r.Detail(), leak) {
			t.Fatalf("detail leaks %q: %s", leak, r.Detail())
		}
	}
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", "") + dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_draft_steps", ""); n != 0 {
		t.Fatalf("rows left = %d", n)
	}
}

func TestComposeTrialRunLeavesNothingBehind(t *testing.T) {
	s := newComposeShop(t)
	tables := []string{"orders", "order_items", "order_payments", "customers", "audit_log", "card_ledger"}
	before := map[string]int{}
	for _, table := range tables {
		before[table] = dbtest.Count(t, s.Pool, s.Res.TenantID, table, "")
	}
	d := s.draft(t, s.Owner, s.open(), s.checkout("$1.id", "100.00"), customerStep("新顾客"))
	steps := stepsOf(t, d)
	if len(steps) != 3 || steps[0]["preview"].(map[string]any)["id"] == nil || steps[1]["preview"] == nil {
		t.Fatalf("steps = %v", steps)
	}
	for _, table := range tables {
		if after := dbtest.Count(t, s.Pool, s.Res.TenantID, table, ""); after != before[table] {
			t.Fatalf("%s rows %d -> %d after trial run", table, before[table], after)
		}
	}
	if d["status"] != "pending" || d["operation"] != "compose_draft" || steps[0]["result"] != nil {
		t.Fatal(d)
	}
	// 序号没被试跑吞掉：确认后单据仍从试跑前的下一个号开始。
	done := call(t, s.Shop, s.Owner, "confirm_draft", confirmArgs(d)).Body
	if done["status"] != "confirmed" || dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", "") != before["orders"]+1 {
		t.Fatal(done)
	}
}

func TestComposeTrialFailureReportsStepAndCreatesNoDraft(t *testing.T) {
	s := newComposeShop(t)
	orders := dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", "")
	// 余额 500，第 2 步刷 999：试跑时这一步不行。
	r := s.attempt(t, s.Owner, s.open(), s.checkout("$1.id", "999.00"))
	if r.Status < 400 || !strings.Contains(r.Detail(), "第 2 步（checkout_orders）：") || strings.Contains(r.Detail(), "没办成") {
		t.Fatalf("got %d %s", r.Status, r.Detail())
	}
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", "") + dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_draft_steps", ""); n != 0 || dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", "") != orders {
		t.Fatalf("rows left: drafts+steps=%d orders %d -> %d", n, orders, dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", ""))
	}
	// 第 1 步就不行：报第 1 步。
	bad := s.open()
	bad["params"].(map[string]any)["gender"] = "unknown"
	r = s.attempt(t, s.Owner, bad, s.checkout("$1.id", "100.00"))
	if r.Status != 422 || !strings.Contains(r.Detail(), "第 1 步（open_order）：") {
		t.Fatalf("got %d %s", r.Status, r.Detail())
	}
}

func TestComposeSubstitutesWholeValuesOnly(t *testing.T) {
	s := newComposeShop(t)
	const embedded = "见 $1.customer.id 的记录"
	// 整个值是引用的换成第 1 步结果里的值；夹在文字里的原样保留。
	d := s.draft(t, s.Owner, customerStep("甲"), map[string]any{"operation": "create_appointment", "params": map[string]any{
		"customer_id": "$1.customer.id", "staff_id": s.stylist, "starts_at": s.soon(),
	}}, customerStep(embedded))
	steps := stepsOf(t, d)
	if steps[1]["params"].(map[string]any)["customer_id"] != "$1.customer.id" {
		t.Fatalf("stored params must keep the reference: %v", steps[1]["params"])
	}
	done := call(t, s.Shop, s.Owner, "confirm_draft", confirmArgs(d)).Body
	confirmed := stepsOf(t, done)
	customerID := confirmed[0]["result"].(map[string]any)["customer"].(map[string]any)["id"]
	if got := confirmed[1]["result"].(map[string]any)["customer"].(map[string]any)["id"]; got != customerID {
		t.Fatalf("appointment customer_id = %v, want the step 1 customer %v", got, customerID)
	}
	if got := confirmed[2]["result"].(map[string]any)["customer"].(map[string]any)["name"]; got != embedded {
		t.Fatalf("embedded text was rewritten: %v", got)
	}
}

func TestComposeValidatesParamsAfterSubstitution(t *testing.T) {
	s := newComposeShop(t)
	// 引用换成「open」这样的字符串后，order_id 不是 uuid：按 schema 在第 2 步被拒，不是被当成没替换。
	r := s.attempt(t, s.Owner, s.open(), s.checkout("$1.status", "100.00"))
	if r.Status != 422 || !strings.Contains(r.Detail(), "第 2 步（checkout_orders）：") {
		t.Fatalf("got %d %s", r.Status, r.Detail())
	}
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); n != 0 {
		t.Fatalf("drafts = %d", n)
	}
}

func TestComposeTypeMismatchHidesGoTypeNames(t *testing.T) {
	s := newComposeShop(t)
	// 引用换进来的值通过 schema 却解不进 uuid 字段：只说参数格式不对（有字段路径时才加字段名），不带 Go 类型名。
	r := s.attempt(t, s.Owner, s.open(), s.checkout("$1.status", "100.00"))
	rejected(t, r, 422, "第 2 步（checkout_orders）：invalid arguments: 参数格式不对")
	for _, leak := range []string{"uuid.UUID", "Go struct", "json:", "cannot unmarshal"} {
		if strings.Contains(r.Detail(), leak) {
			t.Fatalf("detail leaks %q: %s", leak, r.Detail())
		}
	}
}

// 单张起草剥掉 utterance、summary，步骤参数里同样（#564）：模型照单张的习惯带上也能起草成功，步骤里的值直接丢掉。
func TestComposeStepParamsMayCarryUtteranceAndSummary(t *testing.T) {
	s := newComposeShop(t)
	step := customerStep("带原话")
	step["params"].(map[string]any)["utterance"] = "步骤里的原话"
	step["params"].(map[string]any)["summary"] = "步骤里的摘要"
	d := s.draft(t, s.Owner, step, s.open())
	params := stepsOf(t, d)[0]["params"].(map[string]any)
	if _, ok := params["utterance"]; ok || params["name"] != "带原话" {
		t.Fatalf("step params = %v", params)
	}
	if _, ok := params["summary"]; ok {
		t.Fatalf("step params = %v", params)
	}
	step["params"].(map[string]any)["utterance"] = 3
	rejected(t, s.attempt(t, s.Owner, step, s.open()), 422, "第 1 步（create_customer）：invalid arguments: utterance must be a string")
}

// 步骤参数多了未知字段：错误指出步骤号和字段名，不带 Go 的 map 格式。
func TestComposeStepSchemaErrorsAreReadable(t *testing.T) {
	s := newComposeShop(t)
	extra := customerStep("多字段")
	extra["params"].(map[string]any)["nickname"] = "小王"
	missing := map[string]any{"operation": "checkout_orders", "params": map[string]any{}}
	wrongType := map[string]any{"operation": "create_customer", "params": map[string]any{"name": 5}}
	for _, tc := range []struct{ name, want string }{
		{"extra", "第 2 步（create_customer）：invalid arguments: 多了字段 nickname，这个操作的参数里没有它，去掉它"},
		{"missing", "第 2 步（checkout_orders）：invalid arguments: 缺少字段 orders"},
		{"wrong type", "第 2 步（create_customer）：invalid arguments: 字段 name 的类型不对，应为字符串"},
	} {
		step := map[string]map[string]any{"extra": extra, "missing": missing, "wrong type": wrongType}[tc.name]
		r := s.attempt(t, s.Owner, s.open(), step)
		rejected(t, r, 422, tc.want)
		if strings.Contains(r.Detail(), "map[") {
			t.Fatalf("%s: detail leaks a Go map: %s", tc.name, r.Detail())
		}
	}
}

func TestComposeStepsCarryOperationTitle(t *testing.T) {
	s := newComposeShop(t)
	d := s.draft(t, s.Owner, s.open(), s.checkout("$1.id", "100.00"))
	for _, step := range stepsOf(t, d) {
		want := s.Registry.OperationSummary(step["operation"].(string))
		if want == "" || step["title"] != want {
			t.Fatalf("step %v title = %v, want %q", step["operation"], step["title"], want)
		}
	}
	if s.Registry.OperationSummary("no_such_operation") != "" {
		t.Fatal("unknown operation must have an empty title")
	}
}

func TestComposeBusyPoolFailsFastInsteadOfHanging(t *testing.T) {
	s := newComposeShop(t)
	// 起草的外层事务占 1 条连接，试跑要再借 1 条：把其余连接占满，试跑借不到就在限时内返回，不是卡到请求超时。
	var held []*pgxpool.Conn
	for i := int32(0); i < s.Pool.Config().MaxConns-1; i++ {
		conn, err := s.Pool.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	release := func() {
		for _, c := range held {
			c.Release()
		}
		held = nil
	}
	defer release()
	started := time.Now()
	r := s.attempt(t, s.Owner, customerStep("甲"), customerStep("乙"))
	elapsed := time.Since(started)
	release()
	rejected(t, r, 409, "现在系统忙，草稿没起成，请稍后再试")
	if elapsed > 15*time.Second {
		t.Fatalf("compose hung for %s", elapsed)
	}
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); n != 0 {
		t.Fatalf("drafts = %d", n)
	}
}

func TestComposeConfirmRunsEveryStepInOneTransaction(t *testing.T) {
	s := newComposeShop(t)
	orders := dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", "")
	d := s.draft(t, s.Owner, s.open(), s.checkout("$1.id", "100.00"))
	if d["can_confirm"] != true {
		t.Fatal(d)
	}
	done := call(t, s.Shop, s.Owner, "confirm_draft", confirmArgs(d)).Body
	if done["status"] != "confirmed" || done["can_confirm"] != false || dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", "") != orders+1 {
		t.Fatal(done)
	}
	steps := stepsOf(t, done)
	orderID, _ := steps[0]["result"].(map[string]any)["id"].(string)
	if orderID == "" || steps[1]["result"] == nil {
		t.Fatalf("results = %v", steps)
	}
	// 确认后每步都有 result；预览仍是起草时的。
	if steps[0]["preview"] == nil {
		t.Fatal(steps)
	}
	card := call(t, s.Shop, s.Owner, "list_customer_cards", map[string]any{"customer_id": s.customer}).Body
	if !strings.Contains(toJSON(card), "400.00") {
		t.Fatalf("card balance not reduced by the second step: %v", card)
	}
	// 两步业务都能反查到这张草稿。
	linked := 0
	for _, entry := range call(t, s.Shop, s.Owner, "list_audit_log", map[string]any{}).Body["entries"].([]any) {
		if entry.(map[string]any)["draft_id"] == d["id"] {
			linked++
		}
	}
	if linked < 2 {
		t.Fatalf("audit rows linked to the draft = %d", linked)
	}
	got := call(t, s.Shop, s.Owner, "get_draft", id(d)).Body
	if got["status"] != "confirmed" || stepsOf(t, got)[0]["result"] == nil || len(got["audit_log_ids"].([]any)) < 2 {
		t.Fatal(got)
	}
	if call(t, s.Shop, s.Owner, "confirm_draft", confirmArgs(d)).Body["status"] != "confirmed" || dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", "") != orders+1 {
		t.Fatal("重放没有返回已确认的草稿或重复执行了")
	}
}

func TestComposeConfirmFailureRollsBackTheWholeGroup(t *testing.T) {
	s := newComposeShop(t)
	d := s.draft(t, s.Owner, s.open(), s.checkout("$1.id", "100.00"))
	// 起草后余额被改到只剩 50（单价 100）：确认时第 2 步付不了。
	call(t, s.Shop, s.Owner, "adjust_card", map[string]any{"card_id": s.card, "principal": "50.00", "reason": "核对"})
	orders := dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", "")
	r := s.HTTPWithToken(t, s.Owner, "confirm_draft", confirmArgs(d))
	if r.Status < 400 || !strings.Contains(r.Detail(), "第 2 步（checkout_orders）没办成：") {
		t.Fatalf("got %d %s", r.Status, r.Detail())
	}
	if dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", "") != orders {
		t.Fatalf("step 1 order was left behind: %d -> %d", orders, dbtest.Count(t, s.Pool, s.Res.TenantID, "orders", ""))
	}
	got := call(t, s.Shop, s.Owner, "get_draft", id(d)).Body
	if got["status"] != "pending" || stepsOf(t, got)[0]["result"] != nil {
		t.Fatalf("draft must stay pending with no results: %v", got)
	}
}

func TestComposeConfirmRechecksPermissionOfEveryStep(t *testing.T) {
	s := newComposeShop(t)
	role := call(t, s.Shop, s.Owner, "create_role", map[string]any{"name": "只能建顾客", "permissions": []any{map[string]any{"permission": "customer.edit"}, map[string]any{"permission": "customer.view"}}}).Body["id"].(string)
	limited, token := s.Hire("员工", "003", "compose-recheck", uuid.MustParse(role))
	now := s.Now()
	// 起草人后来失去了第 2 步的权限：库里直接放一组草稿模拟。
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	var draftID uuid.UUID
	if err := tx.QueryRow(context.Background(), `
		INSERT INTO ai_drafts (tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at)
		VALUES ($1,$2,$3,'compose_draft','口述','{}','{}','一组','pending',$4,$5,$5) RETURNING id`,
		s.Res.TenantID, s.Res.StoreID, limited, settings.Date(now), now.Add(time.Hour)).Scan(&draftID); err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	for seq, step := range []struct{ op, params string }{
		{"create_customer", `{"name":"不该留下"}`},
		{"create_appointment", `{"customer_id":"$1.customer.id","staff_id":"` + s.stylist.String() + `","starts_at":"` + s.soon() + `"}`},
	} {
		if _, err := tx.Exec(context.Background(), `INSERT INTO ai_draft_steps (tenant_id,store_id,draft_id,seq,operation,params,preview) VALUES ($1,$2,$3,$4,$5,$6,'{}')`,
			s.Res.TenantID, s.Res.StoreID, draftID, seq+1, step.op, step.params); err != nil {
			dbtest.Rollback(t, tx)
			t.Fatal(err)
		}
	}
	dbtest.Commit(t, tx)
	customers := dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "")
	var visible map[string]any
	for _, entry := range call(t, s.Shop, token, "list_drafts", map[string]any{}).Body["drafts"].([]any) {
		visible = entry.(map[string]any)
	}
	if visible == nil || visible["can_confirm"] != false {
		t.Fatalf("initiator who lost step 2 permission: %v", visible)
	}
	rejected(t, s.HTTPWithToken(t, token, "confirm_draft", map[string]any{"id": draftID.String(), "version": 1}), 403, "第 2 步（create_appointment）没办成：permission denied")
	if dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "") != customers {
		t.Fatal("step 1 customer was left behind")
	}
	// 有全部权限的人能确认它。
	done := call(t, s.Shop, s.Owner, "confirm_draft", map[string]any{"id": draftID.String(), "version": 1}).Body
	if done["status"] != "confirmed" || dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "") != customers+1 {
		t.Fatal(done)
	}
}

func TestComposeMonetaryStepNeedsAnotherConfirmer(t *testing.T) {
	s := newComposeShop(t)
	call(t, s.Shop, s.Owner, "change_setting", map[string]any{"key": "draft_dual_confirm", "value": "on", "effective_from": settings.Date(s.Now()).Format(settings.DateLayout)})
	adjust := map[string]any{"operation": "adjust_card", "params": map[string]any{"card_id": s.card, "principal": "300.00", "reason": "核对"}}
	// 金额步不在最后一步也算：整组按金额草稿处理。
	d := s.draft(t, s.Owner, adjust, customerStep("乙"))
	rejected(t, s.HTTPWithToken(t, s.Owner, "confirm_draft", confirmArgs(d)), 409, "高风险草稿必须由另一人确认")
	_, second := s.Hire("确认人", "004", "compose-second", s.Role("老板"))
	if call(t, s.Shop, second, "confirm_draft", confirmArgs(d)).Body["status"] != "confirmed" {
		t.Fatal(d)
	}
	// 金额步在后面也一样。
	later := s.draft(t, s.Owner, customerStep("戊"), map[string]any{"operation": "adjust_card", "params": map[string]any{"card_id": s.card, "principal": "250.00", "reason": "核对"}})
	rejected(t, s.HTTPWithToken(t, s.Owner, "confirm_draft", confirmArgs(later)), 409, "高风险草稿必须由另一人确认")
	// 没有金额步的组，发起人自己能确认。
	plain := s.draft(t, s.Owner, customerStep("丙"), customerStep("丁"))
	if call(t, s.Shop, s.Owner, "confirm_draft", confirmArgs(plain)).Body["status"] != "confirmed" {
		t.Fatal(plain)
	}
}

func TestComposeVisibilityNeedsEveryStep(t *testing.T) {
	s := newComposeShop(t)
	d := s.draft(t, s.Owner, customerStep("甲"), map[string]any{"operation": "create_appointment", "params": map[string]any{
		"customer_id": "$1.customer.id", "staff_id": s.stylist, "starts_at": s.soon(),
	}})
	grant := func(perms ...string) []any {
		out := make([]any, len(perms))
		for i, p := range perms {
			out[i] = map[string]any{"permission": p, "scope": "store"}
		}
		return out
	}
	onlyCustomers := call(t, s.Shop, s.Owner, "create_role", map[string]any{"name": "只管顾客", "permissions": grant("customer.edit", "customer.view")}).Body["id"].(string)
	both := call(t, s.Shop, s.Owner, "create_role", map[string]any{"name": "顾客加预约", "permissions": grant("customer.edit", "customer.view", "booking.manage")}).Body["id"].(string)
	_, partialToken := s.Hire("甲", "005", "compose-partial", uuid.MustParse(onlyCustomers))
	_, fullToken := s.Hire("乙", "006", "compose-full", uuid.MustParse(both))
	partial, full := s.MustCaller(partialToken), s.MustCaller(fullToken)
	for _, ch := range s.Channels() {
		if list := ch.Call(t, partial, "list_drafts", map[string]any{}); list.Status != 200 || len(list.Body["drafts"].([]any)) != 0 {
			t.Fatal(ch.Name, list)
		}
		rejected(t, ch.Call(t, partial, "get_draft", id(d)), 404, "not found")
		rejected(t, ch.Call(t, partial, "reject_draft", map[string]any{"id": d["id"], "reason": "越权"}), 404, "not found")
		list := ch.Call(t, full, "list_drafts", map[string]any{})
		if list.Status != 200 || len(list.Body["drafts"].([]any)) != 1 {
			t.Fatal(ch.Name, list)
		}
		if got := ch.Call(t, full, "get_draft", id(d)); got.Status != 200 || len(stepsOf(t, got.Body)) != 2 || got.Body["can_confirm"] != true {
			t.Fatal(ch.Name, got)
		}
	}
	rejected(t, s.HTTPWithToken(t, partialToken, "confirm_draft", confirmArgs(d)), 404, "not found")
}

func TestComposeRedactsPhonesInEveryStepField(t *testing.T) {
	s := newComposeShop(t)
	role := call(t, s.Shop, s.Owner, "create_role", map[string]any{"name": "无完整手机", "permissions": []any{map[string]any{"permission": "customer.edit"}, map[string]any{"permission": "customer.view"}}}).Body["id"].(string)
	staff, token := s.Hire("员工", "007", "compose-masked", uuid.MustParse(role))
	now := s.Now()
	// 步骤里的 params、preview、result 都带完整手机号：库里直接放一组已确认的草稿。
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	var draftID uuid.UUID
	if err := tx.QueryRow(context.Background(), `
		INSERT INTO ai_drafts (tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at)
		VALUES ($1,$2,$3,'compose_draft','口述','{}','{}','一组','confirmed',$4,$5,$5) RETURNING id`,
		s.Res.TenantID, s.Res.StoreID, staff, settings.Date(now), now.Add(time.Hour)).Scan(&draftID); err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	for seq := 1; seq <= 2; seq++ {
		if _, err := tx.Exec(context.Background(), `INSERT INTO ai_draft_steps (tenant_id,store_id,draft_id,seq,operation,params,preview,result) VALUES ($1,$2,$3,$4,'create_customer',$5,$5,$5)`,
			s.Res.TenantID, s.Res.StoreID, draftID, seq, `{"name":"乙","phone":"13812345678"}`); err != nil {
			dbtest.Rollback(t, tx)
			t.Fatal(err)
		}
	}
	dbtest.Commit(t, tx)
	phone := func(step map[string]any, key string) string {
		v, _ := step[key].(map[string]any)
		p, _ := v["phone"].(string)
		return p
	}
	for _, ch := range s.Channels() {
		for _, tc := range []struct {
			who   string
			token string
			want  string
		}{{"masked", token, "138****5678"}, {"owner", s.Owner, "13812345678"}} {
			caller := s.MustCaller(tc.token)
			// 工单 #491：AI 通道上手机号一律打码，老板也一样。
			if ch.Name == "ai" && tc.who == "owner" {
				tc.want = "138****5678"
			}
			got := ch.Call(t, caller, "get_draft", map[string]any{"id": draftID})
			if got.Status != 200 {
				t.Fatal(ch.Name, tc.who, got)
			}
			for _, step := range stepsOf(t, got.Body) {
				for _, key := range []string{"params", "preview", "result"} {
					if p := phone(step, key); p != tc.want {
						t.Fatalf("%s %s step %v %s phone = %q, want %q", ch.Name, tc.who, step["seq"], key, p, tc.want)
					}
				}
			}
			list := ch.Call(t, caller, "list_drafts", map[string]any{"status": "decided"})
			if list.Status != 200 || strings.Contains(toJSON(list.Body), "12345678") != (tc.who == "owner" && ch.Name != "ai") {
				t.Fatalf("%s %s list_drafts phone visibility: %s", ch.Name, tc.who, toJSON(list.Body))
			}
		}
	}
}

func TestComposeDraftCannotBeUpdated(t *testing.T) {
	s := newComposeShop(t)
	d := s.draft(t, s.Owner, customerStep("甲"), customerStep("乙"))
	const refused = "组合草稿不能改，请拒绝后重新起草"
	update := map[string]any{"id": d["id"], "params": map[string]any{}, "summary": "想改"}
	rejected(t, s.HTTPWithToken(t, s.Owner, "update_draft_params", update), 409, refused)
	got := call(t, s.Shop, s.Owner, "get_draft", id(d)).Body
	if got["version"] != d["version"] || got["summary"] != d["summary"] || len(got["events"].([]any)) != 1 {
		t.Fatalf("a refused update must change nothing: %v", got)
	}
	if err := s.Registry.CheckDraftEdit(context.Background(), s.MustCaller(s.Owner), s.Now(), uuid.MustParse(d["id"].(string))); err == nil || err.Error() != refused {
		t.Fatalf("CheckDraftEdit = %v", err)
	}
	// 拒绝照单张草稿的规则；已拒绝的不再是待确认状态。
	rej := call(t, s.Shop, s.Owner, "reject_draft", map[string]any{"id": d["id"], "reason": "不要了"}).Body
	if rej["status"] != "rejected" || len(stepsOf(t, rej)) != 2 {
		t.Fatal(rej)
	}
	rejected(t, s.HTTPWithToken(t, s.Owner, "update_draft_params", update), 409, "草稿不是待确认状态")
}

func TestComposeDraftExpires(t *testing.T) {
	s := newComposeShop(t)
	d := s.draft(t, s.Owner, customerStep("甲"), customerStep("乙"))
	customers := dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "")
	s.SetNow(s.Now().Add(48 * time.Hour))
	rejected(t, s.HTTPWithToken(t, s.Owner, "confirm_draft", confirmArgs(d)), 409, "草稿已过期，请重新起草")
	rejected(t, s.HTTPWithToken(t, s.Owner, "update_draft_params", map[string]any{"id": d["id"], "params": map[string]any{}, "summary": "晚了"}), 409, "草稿已过期，请重新起草")
	got := call(t, s.Shop, s.Owner, "get_draft", id(d)).Body
	if got["status"] != "expired" || dbtest.Count(t, s.Pool, s.Res.TenantID, "customers", "") != customers {
		t.Fatal(got)
	}
}

func TestComposeSingleDraftsHaveNoSteps(t *testing.T) {
	s := newComposeShop(t)
	single := create(t, s.Shop, s.Owner)
	if _, ok := single["steps"]; ok {
		t.Fatalf("a single draft must omit steps: %v", single)
	}
	group := s.draft(t, s.Owner, customerStep("甲"), customerStep("乙"))
	if len(stepsOf(t, group)) != 2 || stepsOf(t, group)[0]["seq"] != float64(1) || stepsOf(t, group)[1]["operation"] != "create_customer" {
		t.Fatal(group)
	}
	list := call(t, s.Shop, s.Owner, "list_drafts", map[string]any{}).Body["drafts"].([]any)
	if len(list) != 2 {
		t.Fatal(list)
	}
	for _, entry := range list {
		item := entry.(map[string]any)
		_, hasSteps := item["steps"]
		if hasSteps != (item["operation"] == "compose_draft") {
			t.Fatalf("steps presence must follow operation: %v", item)
		}
	}
}

func TestComposeMigrationRoundTrip(t *testing.T) {
	s := newComposeShop(t)
	s.draft(t, s.Owner, customerStep("甲"), customerStep("乙"))
	dbtest.MigrateDownTo(t, s.Pool, 75)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	var gone bool
	err := tx.QueryRow(context.Background(), `SELECT to_regclass('ai_draft_steps') IS NULL AND NOT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_name='ai_drafts' AND column_name='result')`).Scan(&gone)
	dbtest.Rollback(t, tx)
	if err != nil || !gone {
		t.Fatal(gone, err)
	}
	dbtest.MigrateUp(t, s.Pool)
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	var back bool
	err = tx.QueryRow(context.Background(), `SELECT to_regclass('ai_draft_steps') IS NOT NULL AND EXISTS(SELECT 1 FROM information_schema.columns WHERE table_name='ai_drafts' AND column_name='result')`).Scan(&back)
	dbtest.Rollback(t, tx)
	if err != nil || !back {
		t.Fatal(back, err)
	}
}

func TestComposeStepsSchema(t *testing.T) {
	s := newComposeShop(t)
	d := s.draft(t, s.Owner, customerStep("甲"), customerStep("乙"))
	draftID := uuid.MustParse(d["id"].(string))
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	try := func(name, query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(context.Background(), "SAVEPOINT s"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(context.Background(), query, args...); err == nil {
			t.Errorf("%s: statement was accepted", name)
		}
		if _, err := tx.Exec(context.Background(), "ROLLBACK TO SAVEPOINT s"); err != nil {
			t.Fatal(err)
		}
	}
	insert := `INSERT INTO ai_draft_steps (tenant_id,store_id,draft_id,seq,operation,params,preview) VALUES ($1,$2,$3,$4,'create_customer','{}','{}')`
	try("duplicate seq", insert, s.Res.TenantID, s.Res.StoreID, draftID, 1)
	try("seq 0", insert, s.Res.TenantID, s.Res.StoreID, draftID, 0)
	try("seq 6", insert, s.Res.TenantID, s.Res.StoreID, draftID, 6)
	try("unknown draft", insert, s.Res.TenantID, s.Res.StoreID, uuid.New(), 3)
	try("empty operation", `UPDATE ai_draft_steps SET operation='' WHERE draft_id=$1`, draftID)
	try("rewrite params", `UPDATE ai_draft_steps SET params='{"x":1}' WHERE draft_id=$1`, draftID)
	try("rewrite preview", `UPDATE ai_draft_steps SET preview='{"x":1}' WHERE draft_id=$1`, draftID)
	try("delete", `DELETE FROM ai_draft_steps WHERE draft_id=$1`, draftID)
}

func toJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func TestComposeSummaryAndUtteranceAreOptional(t *testing.T) {
	s := newComposeShop(t)
	r := s.HTTPWithToken(t, s.Owner, "compose_draft", map[string]any{"steps": []any{customerStep("甲"), customerStep("乙")}})
	if r.Status != 200 || r.Body["summary"] != "草稿组：create_customer → create_customer" {
		t.Fatalf("compose without summary: %d %v", r.Status, r.Body)
	}
}

func TestComposeStepErrorNeverKeepsWrites(t *testing.T) {
	var rule *ops.RuleError
	if err := ops.CommitRule("x"); !errors.As(err, &rule) || !rule.Commits() {
		t.Fatal("CommitRule must keep writes")
	}
	err := &drafts.StepError{Seq: 2, Operation: "checkout_orders", Err: ops.CommitRule("密码不对")}
	if !errors.As(err, &rule) || rule.Commits() {
		t.Fatalf("a failed group must not keep any step's writes: %v", rule)
	}
	if err.Error() != "第 2 步（checkout_orders）：密码不对" {
		t.Fatal(err.Error())
	}
}

func TestComposeChatToolCallsCompose(t *testing.T) {
	s := newComposeShop(t)
	raw, _ := json.Marshal(map[string]any{"steps": []any{customerStep("甲"), customerStep("乙")}, "summary": "两位顾客"})
	out, err := s.Registry.CallChatTool(context.Background(), s.MustCaller(s.Owner), ops.ComposeDraft, raw)
	if err != nil || !strings.Contains(string(out), `"steps"`) {
		t.Fatalf("CallChatTool compose_draft: %v %s", err, out)
	}
}

// TestComposeAIGrantsFullPhoneRole 是工单 #503：AI 通道起草「新建员工并分配含完整手机号的角色」
// 能起草成功（本人有 customer.full_phone，授权上限不受 AI 通道打码特例影响），本人没有时仍被拒。
// 返回只含员工和角色，打码仍由 Has(FullPhone) 决定，#491 的测试守着。
func TestComposeAIGrantsFullPhoneRole(t *testing.T) {
	s := newComposeShop(t)
	roles := call(t, s.Shop, s.Owner, "list_roles", map[string]any{}).Body["roles"].([]any)
	var withFull []any
	managerRole := ""
	for _, r := range roles {
		if m := r.(map[string]any); m["name"] == "店长" {
			withFull = m["permissions"].([]any)
			managerRole = m["id"].(string)
		}
	}
	var withoutFull []any
	for _, p := range withFull {
		if p.(map[string]any)["permission"] != "customer.full_phone" {
			withoutFull = append(withoutFull, p)
		}
	}
	n := 0
	mk := func(name string, perms []any) ops.Caller {
		n++
		id := call(t, s.Shop, s.Owner, "create_role", map[string]any{"name": name, "permissions": perms}).Body["id"].(string)
		_, token := s.Hire(name, fmt.Sprintf("8%02d", n), fmt.Sprintf("grant-ai-%d", n), uuid.MustParse(id))
		return s.MustCaller(token)
	}
	steps := []any{
		map[string]any{"operation": "create_staff", "params": map[string]any{"name": "新员工", "number": "901", "role_ids": []any{}}},
		map[string]any{"operation": "set_staff_roles", "params": map[string]any{"staff_id": "$1.id", "role_ids": []any{managerRole}}},
	}
	compose := func(c ops.Caller) optest.Result {
		return s.AI(t, c, "compose_draft", map[string]any{"steps": steps, "summary": "新员工配店长", "utterance": "加人"})
	}
	if r := compose(mk("有手机号权限", withFull)); r.Status != 200 || r.Err != nil {
		t.Fatalf("holder of full_phone should draft: %d %v %v", r.Status, r.Body, r.Err)
	}
	if r := compose(mk("无手机号权限", withoutFull)); r.Status != 403 || !strings.Contains(r.Detail(), "permission denied") {
		t.Fatalf("caller without full_phone should be forbidden: %d %v", r.Status, r.Body)
	}
}
