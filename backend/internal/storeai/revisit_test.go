package storeai_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// revisitShop 是回访清单测试用的店：两位发型师、一个单岗位项目，今天是 2026-11-27 上午 10 点。
type revisitShop struct {
	*optest.Shop
	t      *testing.T
	item   uuid.UUID
	a, b   uuid.UUID
	aToken string
	bToken string
	now    time.Time
}

func openRevisit(t *testing.T) *revisitShop {
	t.Helper()
	shop := open(t)
	position := uuid.MustParse(shop.Call(t, shop.Owner, "create_position", map[string]any{"name": "大工"}, 200).Body["id"].(string))
	item := uuid.MustParse(shop.Call(t, shop.Owner, "create_item", map[string]any{
		"name": "回访项目", "price": "100.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions": []any{map[string]any{"position_id": position, "required": true}}, "level_prices": []any{},
	}, 200).Body["id"].(string))
	a, aToken := shop.Hire("阿峰", "002", "afeng", shop.Role("发型师"))
	b, bToken := shop.Hire("小李", "003", "xiaoli", shop.Role("发型师"))
	s := &revisitShop{Shop: shop, t: t, item: item, a: a, b: b, aToken: aToken, bToken: bToken, now: at("2026-11-27", 10, 0)}
	shop.SetNow(s.now)
	return s
}

// dayAt 返回今天往前 n 天的中午 12 点。
func (s *revisitShop) dayAt(n int) time.Time {
	return at(s.now.AddDate(0, 0, -n).Format(settings.DateLayout), 12, 0)
}

func (s *revisitShop) customer(name, phone string) uuid.UUID {
	s.t.Helper()
	out := s.Call(s.t, s.Owner, "create_customer", map[string]any{"name": name, "phone": phone}, 200)
	return uuid.MustParse(out.Body["customer"].(map[string]any)["id"].(string))
}

// visit 让顾客在 daysAgo 天前由 staff 做了一单并结了账。
func (s *revisitShop) visit(customer, staff uuid.UUID, daysAgo int) {
	s.t.Helper()
	s.visitStaff(customer, daysAgo, staff)
}

// visitStaff 开一张多岗位前按顺序给每个岗位位置安排员工：这里项目只有一个岗位，多位员工放在同一单的多个项目行里。
func (s *revisitShop) visitStaff(customer uuid.UUID, daysAgo int, staff ...uuid.UUID) {
	s.t.Helper()
	s.SetNow(s.dayAt(daysAgo))
	defer s.SetNow(s.now)
	items := []any{}
	for _, id := range staff {
		items = append(items, map[string]any{"item_id": s.item, "staff": []any{map[string]any{"slot": 1, "staff_id": id}}})
	}
	order := s.Call(s.t, s.Owner, "open_order", map[string]any{
		"customer_id": customer, "gender": "female", "designated": false, "items": items,
	}, 200)
	total := len(staff) * 100
	s.Call(s.t, s.Owner, "checkout_orders", map[string]any{
		"orders": []any{map[string]any{"order_id": order.Body["id"], "payments": []any{map[string]any{"method": "cash", "amount": strings.TrimSpace(formatAmount(total))}}}},
	}, 200)
}

func formatAmount(total int) string {
	return strings.Join([]string{itoa(total), "00"}, ".")
}

func itoa(n int) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}

// storedCard 给顾客开一张储值卡，本金 principal（如 "200.00"）。
func (s *revisitShop) storedCard(customer uuid.UUID, principal string) {
	s.t.Helper()
	s.openCard(customer, "stored_value", principal)
}

func (s *revisitShop) openCard(customer uuid.UUID, kind, principal string) {
	s.t.Helper()
	cardType := uuid.MustParse(s.Call(s.t, s.Owner, "create_card_type", map[string]any{
		"name": "回访卡" + uuid.NewString()[:6], "kind": kind, "validity_kind": "none",
	}, 200).Body["id"].(string))
	s.Call(s.t, s.Owner, "open_card", map[string]any{
		"customer_id": customer, "card_type_id": cardType, "principal": principal, "bonus": "0.00",
		"sales_staff_ids": []any{s.Res.OwnerID}, "payments": []any{map[string]any{"method": "cash", "amount": principal}},
	}, 200)
}

// candidates 取老板看到的回访候选。
func (s *revisitShop) candidates() []map[string]any {
	s.t.Helper()
	out := s.Call(s.t, s.Owner, "list_revisit_candidates", map[string]any{}, 200)
	items := []map[string]any{}
	for _, item := range out.Body["items"].([]any) {
		items = append(items, item.(map[string]any))
	}
	return items
}

func (s *revisitShop) candidateFor(customer uuid.UUID) map[string]any {
	s.t.Helper()
	for _, item := range s.candidates() {
		if item["customer_id"] == customer.String() {
			return item
		}
	}
	return nil
}

func (s *revisitShop) setSetting(key string, value any) {
	s.t.Helper()
	s.Call(s.t, s.Owner, "change_setting", map[string]any{"key": key, "value": value, "effective_from": "2026-11-27"}, 200)
}

// insertRevisit 直接写一条回访行，用来造冷却期和员工回访项。
func (s *revisitShop) insertRevisit(daysAgo int, staff, customer uuid.UUID, status string) uuid.UUID {
	s.t.Helper()
	day := s.now.AddDate(0, 0, -daysAgo).Format(settings.DateLayout)
	var handled any
	if status != "open" {
		handled = s.now
	}
	var id uuid.UUID
	tx := dbtest.AppTx(s.t, s.Pool, s.Res.TenantID)
	err := tx.QueryRow(context.Background(), `
		INSERT INTO ai_revisits (tenant_id,store_id,business_date,staff_id,customer_id,reason,script,status,created_at,handled_at)
		VALUES ($1,$2,$3,$4,$5,'lapsed','{称呼}，好久没见，来坐坐？',$6,$7,$8) RETURNING id`,
		s.Res.TenantID, s.Res.StoreID, day, staff, customer, status, s.dayAt(daysAgo), handled).Scan(&id)
	if err != nil {
		dbtest.Rollback(s.t, tx)
		s.t.Fatal(err)
	}
	dbtest.Commit(s.t, tx)
	return id
}

func TestRevisitCandidateCardBalance(t *testing.T) {
	s := openRevisit(t)
	stored := s.customer("储值顾客", "13800000001")
	plain := s.customer("普通顾客", "13800000003")
	s.visit(stored, s.a, 20)
	s.visit(plain, s.a, 20)
	s.storedCard(stored, "200.00")

	got := s.candidateFor(stored)
	if got == nil || got["reason"] != "card_balance" || got["staff_id"] != s.a.String() || got["days_since_last_visit"] != float64(20) || got["remaining_amount"] != "200.00" || got["remaining_count"] != nil {
		t.Fatalf("stored candidate = %v", got)
	}
	if s.candidateFor(plain) != nil {
		t.Fatalf("customer with no balance and a recent visit must not be a candidate: %v", s.candidates())
	}
}

func TestRevisitCandidateCountCardRemaining(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("次卡顾客", "13800000002")
	s.visit(customer, s.b, 21)
	cardType := uuid.MustParse(s.Call(t, s.Owner, "create_card_type", map[string]any{
		"name": "次卡", "kind": "count", "validity_kind": "none",
		"items": []any{map[string]any{"item_id": s.item, "paid_count": 10, "gift_count": 2, "unit_price": "68.00"}},
	}, 200).Body["id"].(string))
	s.Call(t, s.Owner, "open_card", map[string]any{
		"customer_id": customer, "card_type_id": cardType, "principal": "0", "bonus": "0.00",
		"sales_staff_ids": []any{s.Res.OwnerID}, "payments": []any{map[string]any{"method": "cash", "amount": "680.00"}},
	}, 200)
	got := s.candidateFor(customer)
	if got == nil || got["reason"] != "card_balance" || got["remaining_count"] != float64(12) || got["remaining_amount"] != nil || got["staff_id"] != s.b.String() {
		t.Fatalf("count candidate = %v", got)
	}
}

func TestRevisitCandidateLapsedDays(t *testing.T) {
	s := openRevisit(t)
	exact := s.customer("刚好六十天", "13800000001")
	over := s.customer("六十一天", "13800000002")
	s.visit(exact, s.a, 60)
	s.visit(over, s.a, 61)
	if s.candidateFor(exact) != nil {
		t.Fatalf("exactly lapsed_days must not be a candidate: %v", s.candidates())
	}
	got := s.candidateFor(over)
	if got == nil || got["reason"] != "lapsed" || got["days_since_last_visit"] != float64(61) || got["remaining_count"] != nil || got["remaining_amount"] != nil {
		t.Fatalf("lapsed candidate = %v", got)
	}
	s.setSetting(settings.KeyAIRevisitLapsedDays, 30)
	if s.candidateFor(exact) == nil {
		t.Fatalf("lapsed days setting must be honoured: %v", s.candidates())
	}
}

func TestRevisitCandidateUsesLatestVisit(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("常客", "13800000001")
	s.visit(customer, s.a, 100)
	s.visit(customer, s.b, 3)
	if got := s.candidateFor(customer); got != nil {
		t.Fatalf("recent visit must hide an old one: %v", got)
	}
}

func TestRevisitCandidateCooldown(t *testing.T) {
	s := openRevisit(t)
	inside := s.customer("冷却内", "13800000001")
	outside := s.customer("冷却外", "13800000002")
	s.visit(inside, s.a, 90)
	s.visit(outside, s.a, 90)
	s.insertRevisit(29, s.a, inside, "skipped")
	s.insertRevisit(30, s.a, outside, "done")
	if s.candidateFor(inside) != nil {
		t.Fatalf("customer inside the cooldown must not be listed: %v", s.candidates())
	}
	if s.candidateFor(outside) == nil {
		t.Fatalf("customer past the cooldown must be listed: %v", s.candidates())
	}
	s.setSetting(settings.KeyAIRevisitCooldownDays, 60)
	if s.candidateFor(outside) != nil {
		t.Fatalf("cooldown setting must be honoured: %v", s.candidates())
	}
}

func TestRevisitCandidateExcludesTodayAppointment(t *testing.T) {
	s := openRevisit(t)
	booked := s.customer("今天预约", "13800000001")
	tomorrow := s.customer("明天预约", "13800000002")
	s.visit(booked, s.a, 90)
	s.visit(tomorrow, s.a, 90)
	s.Call(t, s.Owner, "create_appointment", map[string]any{
		"customer_id": booked, "staff_id": s.a, "starts_at": at("2026-11-27", 15, 0).Format(time.RFC3339),
		"items": []any{map[string]any{"item_id": s.item}},
	}, 200)
	s.Call(t, s.Owner, "create_appointment", map[string]any{
		"customer_id": tomorrow, "staff_id": s.a, "starts_at": at("2026-11-28", 15, 0).Format(time.RFC3339),
		"items": []any{map[string]any{"item_id": s.item}},
	}, 200)
	if s.candidateFor(booked) != nil {
		t.Fatalf("customer with an appointment today must not be listed: %v", s.candidates())
	}
	if s.candidateFor(tomorrow) == nil {
		t.Fatalf("an appointment tomorrow must not hide the customer: %v", s.candidates())
	}
}

func TestRevisitCandidateResponsibleStaff(t *testing.T) {
	s := openRevisit(t)
	left := s.customer("原员工离职", "13800000001")
	second := s.customer("取第一位在职", "13800000002")
	s.visitStaff(left, 90, s.a)
	s.visitStaff(second, 90, s.a, s.b)
	if got := s.candidateFor(second); got == nil || got["staff_id"] != s.a.String() {
		t.Fatalf("first service staff must be responsible: %v", got)
	}
	s.Call(t, s.Owner, "deactivate_staff", map[string]any{"staff_id": s.a}, 200)
	if s.candidateFor(left) != nil {
		t.Fatalf("customer whose only service staff left must be skipped: %v", s.candidates())
	}
	if got := s.candidateFor(second); got == nil || got["staff_id"] != s.b.String() {
		t.Fatalf("next active service staff must take over: %v", got)
	}
}

func TestRevisitCandidateIgnoresUnidentifiedAndMerged(t *testing.T) {
	s := openRevisit(t)
	unidentified := uuid.MustParse(s.Call(t, s.Owner, "create_customer", map[string]any{}, 200).Body["customer"].(map[string]any)["id"].(string))
	s.visit(unidentified, s.a, 90)
	if s.candidateFor(unidentified) != nil {
		t.Fatalf("unidentified customer must not be listed: %v", s.candidates())
	}
}

func TestRevisitCandidateGroupingCapAndOrder(t *testing.T) {
	s := openRevisit(t)
	balance := s.customer("有余额", "13800000001")
	lapsed100 := s.customer("百天", "13800000002")
	lapsed200 := s.customer("两百天", "13800000003")
	lapsed300 := s.customer("三百天", "13800000004")
	lapsed400 := s.customer("四百天", "13800000006")
	other := s.customer("别人的", "13800000005")
	s.visit(balance, s.a, 20)
	s.storedCard(balance, "100.00")
	s.visit(lapsed100, s.a, 100)
	s.visit(lapsed200, s.a, 200)
	s.visit(lapsed300, s.a, 300)
	s.visit(lapsed400, s.a, 400)
	s.visit(other, s.b, 100)
	s.setSetting(settings.KeyAIRevisitPerStaff, 2)

	items := s.candidates()
	var forA []string
	var forB []string
	for _, item := range items {
		switch item["staff_id"] {
		case s.a.String():
			forA = append(forA, item["customer_id"].(string))
		case s.b.String():
			forB = append(forB, item["customer_id"].(string))
		}
	}
	if len(forA) != 4 || forA[0] != balance.String() || forA[1] != lapsed400.String() || forA[2] != lapsed300.String() || forA[3] != lapsed200.String() {
		t.Fatalf("staff a candidates = %v, want balance then longest away, at most per_staff*2", forA)
	}
	if len(forB) != 1 || forB[0] != other.String() {
		t.Fatalf("staff b candidates = %v", forB)
	}
	for i := 1; i < len(items); i++ {
		if items[i-1]["staff_id"].(string) > items[i]["staff_id"].(string) {
			t.Fatalf("candidates must be grouped by staff: %v", items)
		}
	}
	out := s.Call(t, s.Owner, "list_revisit_candidates", map[string]any{}, 200)
	if out.Body["per_staff"] != float64(2) {
		t.Fatalf("per_staff = %v", out.Body["per_staff"])
	}
}

func TestRevisitCandidatePerStaffZeroIsEmpty(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("好久没来", "13800000001")
	s.visit(customer, s.a, 90)
	s.setSetting(settings.KeyAIRevisitPerStaff, 0)
	if items := s.candidates(); len(items) != 0 {
		t.Fatalf("per_staff 0 must give no candidates: %v", items)
	}
}

func TestRevisitCandidateOutputHasNoNamesOrPhones(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("独一无二姓名", "13899998888")
	s.visit(customer, s.a, 90)
	s.storedCard(customer, "50.00")
	for _, ch := range s.Channels() {
		r := ch.Call(t, s.MustCaller(s.Owner), "list_revisit_candidates", map[string]any{})
		if r.Status != 200 {
			t.Fatalf("%s: %d %v", ch.Name, r.Status, r.Body)
		}
		raw, err := json.Marshal(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		if strings.Contains(text, "独一无二姓名") || strings.Contains(text, "13899998888") || strings.Contains(text, "name") || strings.Contains(text, "phone") || strings.Contains(text, "note") {
			t.Fatalf("%s candidates leak customer data: %s", ch.Name, text)
		}
		item := r.Body["items"].([]any)[0].(map[string]any)
		want := map[string]bool{"customer_id": true, "staff_id": true, "reason": true, "days_since_last_visit": true, "remaining_count": true, "remaining_amount": true}
		if len(item) != len(want) {
			t.Fatalf("%s candidate fields = %v", ch.Name, item)
		}
		for key := range item {
			if !want[key] {
				t.Fatalf("%s unexpected candidate field %s", ch.Name, key)
			}
		}
	}
}

func TestRevisitCandidatesNeedManagerPermission(t *testing.T) {
	s := openRevisit(t)
	// rejection-detail: 权限不足的 403 没有业务说明，只看状态码。
	s.Call(t, s.aToken, "list_revisit_candidates", map[string]any{}, 403)
	manager, managerToken := s.Hire("店长", "004", "dianzhang", s.Role("店长"))
	_ = manager
	s.Call(t, managerToken, "list_revisit_candidates", map[string]any{}, 200)
}

func TestRevisitCandidatesAreStoreScoped(t *testing.T) {
	s := openRevisit(t)
	otherStore := uuid.New()
	otherStaff := uuid.New()
	otherCustomer := uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.Pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO stores (id,tenant_id,name,created_at) VALUES ($1,$2,'别店',$3)`, otherStore, s.Res.TenantID, s.now)
	exec(`INSERT INTO staff (id,tenant_id,store_id,name,number) VALUES ($1,$2,$3,'别店员工','901')`, otherStaff, s.Res.TenantID, otherStore)
	exec(`INSERT INTO customers (id,tenant_id,store_id,name,phone,created_by) VALUES ($1,$2,$3,'别店顾客','13700000009',$4)`, otherCustomer, s.Res.TenantID, otherStore, otherStaff)
	if len(s.candidates()) != 0 {
		t.Fatalf("other store data must not show: %v", s.candidates())
	}
}

func TestRevisitCandidateCardIdleDaysBoundary(t *testing.T) {
	s := openRevisit(t)
	recent := s.customer("十三天", "13800000001")
	edge := s.customer("十四天", "13800000002")
	s.visit(recent, s.a, 13)
	s.visit(edge, s.a, 14)
	s.storedCard(recent, "100.00")
	s.storedCard(edge, "100.00")
	if s.candidateFor(recent) != nil {
		t.Fatalf("balance customer who came 13 days ago must wait: %v", s.candidates())
	}
	if got := s.candidateFor(edge); got == nil || got["reason"] != "card_balance" {
		t.Fatalf("balance customer at exactly card_idle_days must be listed: %v", got)
	}
	s.setSetting(settings.KeyAIRevisitCardIdleDays, 0)
	if got := s.candidateFor(recent); got == nil || got["reason"] != "card_balance" {
		t.Fatalf("card_idle_days 0 lists balance customers at once: %v", got)
	}
	s.setSetting(settings.KeyAIRevisitCardIdleDays, 30)
	if s.candidateFor(edge) != nil {
		t.Fatalf("card_idle_days 30 must hide a 14-day customer: %v", s.candidates())
	}
}

func TestRevisitCandidateExcludesFullStaffAndShrinksRoom(t *testing.T) {
	s := openRevisit(t)
	var forA, forB []uuid.UUID
	for i := 0; i < 8; i++ {
		c := s.customer("甲"+itoa(i), "1380000010"+itoa(i))
		s.visit(c, s.a, 100+i)
		forA = append(forA, c)
	}
	for i := 0; i < 2; i++ {
		c := s.customer("乙"+itoa(i), "1380000020"+itoa(i))
		s.visit(c, s.b, 100+i)
		forB = append(forB, c)
	}
	count := func(staff uuid.UUID) int {
		n := 0
		for _, item := range s.candidates() {
			if item["staff_id"] == staff.String() {
				n++
			}
		}
		return n
	}
	if count(s.a) != 6 || count(s.b) != 2 {
		t.Fatalf("per_staff 3 gives a 6 and b 2, got %d and %d", count(s.a), count(s.b))
	}
	// 昨天分给 a 的回访不占今天的名额（那位顾客在冷却期内不再列，a 还有 7 位可列）。
	s.insertRevisit(1, s.a, forA[7], "done")
	if count(s.a) != 6 {
		t.Fatalf("yesterday's revisit must not shrink today's room: %d", count(s.a))
	}
	s.insertRevisit(0, s.a, forA[0], "open")
	if count(s.a) != 4 {
		t.Fatalf("one assigned today leaves room 2, so 4 rows: %d", count(s.a))
	}
	s.insertRevisit(0, s.a, forA[1], "open")
	s.insertRevisit(0, s.a, forA[2], "open")
	if count(s.a) != 0 {
		t.Fatalf("a staff with a full list must be excluded: %v", s.candidates())
	}
	if count(s.b) != 2 {
		t.Fatalf("other staff unaffected: %d", count(s.b))
	}
	_ = forB
}

func TestRevisitCandidatesPageWithMore(t *testing.T) {
	s := openRevisit(t)
	c, _ := s.Hire("丙", "005", "bing", s.Role("发型师"))
	d, _ := s.Hire("丁", "006", "ding", s.Role("发型师"))
	staff := []uuid.UUID{s.a, s.b, c, d}
	owner := map[uuid.UUID]uuid.UUID{}
	for i := 0; i < 68; i++ {
		customer := s.customer("顾客"+itoa(i), "139"+strings.Repeat("0", 8-len(itoa(i)))+itoa(i))
		s.visit(customer, staff[i%4], 100+i)
		owner[customer] = staff[i%4]
	}
	s.setSetting(settings.KeyAIRevisitPerStaff, 20)
	first := s.Call(t, s.Owner, "list_revisit_candidates", map[string]any{}, 200)
	items := first.Body["items"].([]any)
	if len(items) != 60 || first.Body["more"] != true {
		t.Fatalf("first page = %d items, more=%v", len(items), first.Body["more"])
	}
	raw, err := json.Marshal(first.Body)
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(string(raw))); n > 16000 {
		t.Fatalf("first page is %d runes, over the tool result limit", n)
	}
	seen := map[string]bool{}
	for _, it := range items {
		m := it.(map[string]any)
		id := uuid.MustParse(m["customer_id"].(string))
		seen[id.String()] = true
		s.insertRevisit(0, owner[id], id, "open")
	}
	second := s.Call(t, s.Owner, "list_revisit_candidates", map[string]any{}, 200)
	rest := second.Body["items"].([]any)
	if len(rest) != 8 || second.Body["more"] != false {
		t.Fatalf("second page = %d items, more=%v", len(rest), second.Body["more"])
	}
	for _, it := range rest {
		if seen[it.(map[string]any)["customer_id"].(string)] {
			t.Fatalf("second page repeats an assigned customer: %v", it)
		}
	}
}

// assignerA 是阿峰：加上分配顾客负责人的权限，查看顾客的范围是 scope。
func (s *revisitShop) assignerA(scope ops.Scope) ops.Caller {
	s.t.Helper()
	caller := s.MustCaller(s.aToken)
	caller.Permissions[perm.CustomerAssign] = ops.Grant{}
	caller.Permissions[perm.CustomerView] = ops.Grant{Scope: scope}
	return caller
}

func (s *revisitShop) responsible(staff uuid.UUID, customers ...uuid.UUID) {
	s.t.Helper()
	ids := []any{}
	for _, c := range customers {
		ids = append(ids, c)
	}
	s.Call(s.t, s.Owner, "assign_customer_responsible", map[string]any{"customer_ids": ids, "staff_id": staff}, 200)
}

func candidateIDs(t *testing.T, body map[string]any) map[string]bool {
	t.Helper()
	ids := map[string]bool{}
	for _, item := range body["items"].([]any) {
		ids[item.(map[string]any)["customer_id"].(string)] = true
	}
	return ids
}

// TestRevisitCandidatesFollowCustomerViewScope 查看顾客是"本人"范围时只列本人负责的顾客（不看谁做的单），全店范围照旧列全店。
func TestRevisitCandidatesFollowCustomerViewScope(t *testing.T) {
	s := openRevisit(t)
	mine := s.customer("本人负责", "13800000001")
	others := s.customer("别人负责", "13800000002")
	nobody := s.customer("没有负责人", "13800000003")
	servedByA := s.customer("阿峰做的单、别人负责", "13800000004")
	for _, c := range []uuid.UUID{mine, others, nobody} {
		s.visit(c, s.b, 70)
	}
	s.visit(servedByA, s.a, 70)
	s.responsible(s.a, mine)
	s.responsible(s.b, others, servedByA)
	cases := []struct {
		scope ops.Scope
		want  []uuid.UUID
	}{
		{ops.ScopeSelf, []uuid.UUID{mine}},
		{ops.ScopeStore, []uuid.UUID{mine, others, nobody, servedByA}},
	}
	for _, tc := range cases {
		caller := s.assignerA(tc.scope)
		for _, ch := range s.Channels() {
			got := ch.Call(t, caller, "list_revisit_candidates", map[string]any{})
			if got.Status != 200 || got.Body["more"] != false {
				t.Fatalf("%s %s: %d %v", ch.Name, tc.scope, got.Status, got.Body)
			}
			ids := candidateIDs(t, got.Body)
			if len(ids) != len(tc.want) {
				t.Fatalf("%s %s: candidates = %v, want %v", ch.Name, tc.scope, got.Body["items"], tc.want)
			}
			for _, id := range tc.want {
				if !ids[id.String()] {
					t.Fatalf("%s %s: missing %s in %v", ch.Name, tc.scope, id, got.Body["items"])
				}
			}
		}
	}
}

// TestRevisitCandidatesNeedCustomerView 有分配顾客负责人、没有查看顾客权限的调用者拿不到回访候选。
func TestRevisitCandidatesNeedCustomerView(t *testing.T) {
	s := openRevisit(t)
	customer := s.customer("张先生", "13800000001")
	s.visit(customer, s.a, 70)
	caller := s.assignerA(ops.ScopeStore)
	delete(caller.Permissions, perm.CustomerView)
	for _, ch := range s.Channels() {
		got := ch.Call(t, caller, "list_revisit_candidates", map[string]any{})
		if got.Status != 403 || got.Detail() != "permission denied" {
			t.Fatalf("%s: %d %q", ch.Name, got.Status, got.Detail())
		}
	}
}

// TestRevisitCandidatesSelfScopeFiltersBeforePaging 本人范围的收窄在分页之前：全店第一页之外的本人顾客照样列出，more 只看收窄后的行。
func TestRevisitCandidatesSelfScopeFiltersBeforePaging(t *testing.T) {
	s := openRevisit(t)
	c, _ := s.Hire("丙", "005", "bing", s.Role("发型师"))
	d, _ := s.Hire("丁", "006", "ding", s.Role("发型师"))
	staff := []uuid.UUID{s.a, s.b, c, d}
	all := []uuid.UUID{}
	for i := 0; i < 68; i++ {
		customer := s.customer("顾客"+itoa(i), "139"+strings.Repeat("0", 8-len(itoa(i)))+itoa(i))
		s.visit(customer, staff[i%4], 100+i)
		all = append(all, customer)
	}
	s.setSetting(settings.KeyAIRevisitPerStaff, 20)
	first := s.Call(t, s.Owner, "list_revisit_candidates", map[string]any{}, 200)
	onFirst := candidateIDs(t, first.Body)
	if len(onFirst) != 60 || first.Body["more"] != true {
		t.Fatalf("store first page = %d, more=%v", len(onFirst), first.Body["more"])
	}
	var later uuid.UUID
	for _, id := range all {
		if !onFirst[id.String()] {
			later = id
			break
		}
	}
	s.responsible(s.a, later)
	caller := s.assignerA(ops.ScopeSelf)
	for _, ch := range s.Channels() {
		got := ch.Call(t, caller, "list_revisit_candidates", map[string]any{})
		ids := candidateIDs(t, got.Body)
		if got.Status != 200 || len(ids) != 1 || !ids[later.String()] || got.Body["more"] != false {
			t.Fatalf("%s: %d %v", ch.Name, got.Status, got.Body)
		}
	}
}
