package filler_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// fillShop 是填槽位测试的店：岗位大工、助理；项目剪发（大工必填）、洗剪吹（大工、助理）；员工阿峰（大工）、小李（助理）；
// 顾客王姐两位（同名）、张先生（男，别名大波浪）。
type fillShop struct {
	*optest.Shop
	t                   *testing.T
	senior, junior      uuid.UUID
	cut, wash           uuid.UUID
	feng, li            uuid.UUID
	wangA, wangB, zhang uuid.UUID
}

func newFillShop(t *testing.T) *fillShop {
	t.Helper()
	s := &fillShop{Shop: optest.OpenShop(t), t: t}
	s.SetNow(settings.Date(s.Now()).Add(12 * time.Hour))
	s.senior = s.id(s.Call(t, s.Owner, "create_position", map[string]any{"name": "大工"}, 200).Body)
	s.junior = s.id(s.Call(t, s.Owner, "create_position", map[string]any{"name": "助理"}, 200).Body)
	s.cut = s.item("剪发", map[string]any{"position_id": s.senior, "required": true})
	s.wash = s.item("洗剪吹", map[string]any{"position_id": s.senior, "required": true}, map[string]any{"position_id": s.junior, "required": false})
	s.feng, _ = s.Hire("阿峰", "002", "feng")
	s.li, _ = s.Hire("小李", "003", "xiaoli")
	s.wangA = s.customer(map[string]any{"name": "王姐", "phone": "13800000001", "gender": "female"})
	s.wangB = s.customer(map[string]any{"name": "王姐", "phone": "13900000002", "gender": "female"})
	s.zhang = s.customer(map[string]any{"name": "张先生", "phone": "13700000003", "gender": "male"})
	s.Call(t, s.Owner, "set_customer_aliases", map[string]any{"id": s.zhang, "aliases": []string{"大波浪"}}, 200)
	return s
}

func (s *fillShop) id(body map[string]any) uuid.UUID {
	s.t.Helper()
	return uuid.MustParse(body["id"].(string))
}

func (s *fillShop) item(name string, positions ...any) uuid.UUID {
	s.t.Helper()
	return s.id(s.Call(s.t, s.Owner, "create_item", map[string]any{
		"name": name, "price": "100.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions": positions, "level_prices": []any{}, "member_prices": []any{},
	}, 200).Body)
}

func (s *fillShop) customer(args map[string]any) uuid.UUID {
	s.t.Helper()
	return s.id(s.Call(s.t, s.Owner, "create_customer", args, 200).Body["customer"].(map[string]any))
}

// fill 以 token 本人在 AI 通道调 fill_order。
func (s *fillShop) fill(token string, slots map[string]any) optest.Result {
	s.t.Helper()
	return s.AI(s.t, s.MustCaller(token), "fill_order", slots)
}

func cutBy(item, who string) map[string]any {
	return map[string]any{"item": map[string]any{"text": item}, "staff": []any{map[string]any{"who": map[string]any{"text": who}}}}
}

func draftParams(t *testing.T, r optest.Result) (map[string]any, map[string]any) {
	t.Helper()
	if r.Status != http.StatusOK || r.Body["status"] != "drafted" {
		t.Fatalf("fill = %d %v %v", r.Status, r.Body, r.Err)
	}
	draft := r.Body["draft"].(map[string]any)
	return draft, draft["params"].(map[string]any)
}

func TestFillOrderDraftsInOneCall(t *testing.T) {
	s := newFillShop(t)
	r := s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "张先生"}, "items": []any{cutBy("剪发", "阿峰")}, "utterance": "给张先生开个剪发，阿峰做"})
	draft, params := draftParams(t, r)
	if draft["operation"] != "open_order" || draft["status"] != "pending" || draft["summary"] != "开单：张先生，剪发（阿峰）" {
		t.Fatal(draft)
	}
	items := params["items"].([]any)
	staff := items[0].(map[string]any)["staff"].([]any)[0].(map[string]any)
	if params["customer_id"] != s.zhang.String() || params["gender"] != "male" || params["designated"] != true ||
		items[0].(map[string]any)["item_id"] != s.cut.String() || staff["staff_id"] != s.feng.String() || staff["slot"] != float64(1) {
		t.Fatal(params)
	}
	if got := s.Call(t, s.Owner, "list_open_orders", map[string]any{}, 200).Body["items"].([]any); len(got) != 0 {
		t.Fatalf("fill_order opened an order: %v", got)
	}
}

func TestFillOrderSameNameCustomerGivesCardAndSubmitDrafts(t *testing.T) {
	s := newFillShop(t)
	r := s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "王姐"}, "items": []any{cutBy("剪发", "阿峰")}})
	if r.Status != http.StatusOK || r.Body["status"] != "choose" || r.Body["draft"] != nil {
		t.Fatal(r)
	}
	if fields := r.Body["fields"].([]any); len(fields) != 1 || fields[0] != "customer" {
		t.Fatal(fields)
	}
	card := r.Body["choices"].(map[string]any)
	field := card["fields"].([]any)[0].(map[string]any)
	cands := field["candidates"].([]any)
	if field["path"] != "customer" || len(cands) != 2 {
		t.Fatal(field)
	}
	labels := []string{cands[0].(map[string]any)["label"].(string), cands[1].(map[string]any)["label"].(string)}
	slices.Sort(labels)
	if labels[0] != "王姐 138****0001" || labels[1] != "王姐 139****0002" {
		t.Fatalf("labels = %v", labels)
	}
	// 已经唯一确定的项目和员工，编号已写回卡片上的槽位；员工点选只要填顾客。
	slots := card["payload"].(map[string]any)
	item := slots["items"].([]any)[0].(map[string]any)
	if item["item"].(map[string]any)["id"] != s.cut.String() || item["staff"].([]any)[0].(map[string]any)["who"].(map[string]any)["id"] != s.feng.String() {
		t.Fatal(slots)
	}
	done := s.Call(t, s.Owner, "submit_fill", s.pick(r.Body, "customer", s.wangB.String()), 200).Body
	if done["status"] != "drafted" {
		t.Fatal(done)
	}
	params := done["draft"].(map[string]any)["params"].(map[string]any)
	if params["customer_id"] != s.wangB.String() || params["gender"] != "female" {
		t.Fatal(params)
	}
	pending := s.Call(t, s.Owner, "list_drafts", map[string]any{"status": "pending"}, 200).Body["drafts"].([]any)
	if len(pending) != 1 {
		t.Fatal(pending)
	}
}

func TestFillOrderResolvesByPhoneAliasAndSelf(t *testing.T) {
	s := newFillShop(t)
	_, fengToken := s.Hire("阿峰二号", "004", "feng2", s.Role("发型师"))
	cases := []struct {
		name     string
		customer string
		token    string
		staff    string
		want     uuid.UUID
	}{
		{"全号", "13900000002", s.Owner, "阿峰", s.wangB},
		{"后四位", "0001", s.Owner, "阿峰", s.wangA},
		{"别名", "大波浪", s.Owner, "阿峰", s.zhang},
		{"我来做", "张先生", fengToken, "我", s.zhang},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := s.fill(tc.token, map[string]any{"customer": map[string]any{"text": tc.customer}, "items": []any{cutBy("剪发", tc.staff)}})
			_, params := draftParams(t, r)
			if params["customer_id"] != tc.want.String() {
				t.Fatal(params)
			}
			if tc.staff == "我" {
				staff := params["items"].([]any)[0].(map[string]any)["staff"].([]any)[0].(map[string]any)
				if staff["staff_id"] != s.MustCaller(tc.token).StaffID.String() {
					t.Fatal(staff)
				}
			}
		})
	}
}

func TestFillOrderMissingAsksOnce(t *testing.T) {
	s := newFillShop(t)
	// 散客没说男女、项目对不上、员工对不上：一次问齐，不起草。
	r := s.fill(s.Owner, map[string]any{"items": []any{cutBy("烫染", "阿龙")}})
	if r.Status != http.StatusOK || r.Body["status"] != "missing" || r.Body["draft"] != nil {
		t.Fatal(r)
	}
	ask := r.Body["ask"].(string)
	for _, want := range []string{"男客还是女客", "「烫染」", "「阿龙」"} {
		if !strings.Contains(ask, want) {
			t.Fatalf("ask %q lacks %q", ask, want)
		}
	}
	// 缺项优先于点选：顾客有两位，但项目没给，先问项目。
	r = s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "王姐"}})
	if r.Body["status"] != "missing" || r.Body["choices"] != nil || !strings.Contains(r.Body["ask"].(string), "做什么项目") {
		t.Fatal(r.Body)
	}
	// 项目说了、员工没说：问谁做。
	r = s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "张先生"}, "items": []any{map[string]any{"item": map[string]any{"text": "剪发"}}}})
	if r.Body["status"] != "missing" || !strings.Contains(r.Body["ask"].(string), "「剪发」谁做") {
		t.Fatal(r.Body)
	}
}

func TestFillOrderRolesAndBlankPosts(t *testing.T) {
	s := newFillShop(t)
	// 说了岗位按岗位名对上；没提到的助理岗位留空。
	r := s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "张先生"}, "items": []any{
		map[string]any{"item": map[string]any{"text": "洗剪吹"}, "staff": []any{map[string]any{"who": map[string]any{"text": "小李"}, "role": "助理"}, map[string]any{"who": map[string]any{"text": "阿峰"}}}},
	}})
	_, params := draftParams(t, r)
	staff := params["items"].([]any)[0].(map[string]any)["staff"].([]any)
	got := map[string]float64{}
	for _, x := range staff {
		m := x.(map[string]any)
		got[m["staff_id"].(string)] = m["slot"].(float64)
	}
	if got[s.li.String()] != 2 || got[s.feng.String()] != 1 {
		t.Fatal(staff)
	}
	// 岗位不存在是工具错误，告诉模型这个项目有哪些岗位。
	r = s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "张先生"}, "items": []any{
		map[string]any{"item": map[string]any{"text": "剪发"}, "staff": []any{map[string]any{"who": map[string]any{"text": "阿峰"}, "role": "助理"}}},
	}})
	if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Err.Error(), "大工") {
		t.Fatal(r)
	}
}

func TestFillOrderOnlyVisibleCustomers(t *testing.T) {
	s := newFillShop(t)
	role := s.Call(t, s.Owner, "create_role", map[string]any{"name": "本人顾客开单", "permissions": []any{
		map[string]any{"permission": "order.create"}, map[string]any{"permission": "customer.view", "scope": "self"},
	}}, 200).Body
	selfID, token := s.Hire("小陈", "005", "chen", uuid.MustParse(role["id"].(string)))
	s.Call(t, s.Owner, "assign_customer_responsible", map[string]any{"customer_ids": []uuid.UUID{s.wangA}, "staff_id": selfID}, 200)
	// 两位王姐里只看得到自己负责的那位：直接起草，卡片和结果里都不出现另一位。
	r := s.fill(token, map[string]any{"customer": map[string]any{"text": "王姐"}, "items": []any{cutBy("剪发", "阿峰")}})
	_, params := draftParams(t, r)
	if params["customer_id"] != s.wangA.String() {
		t.Fatal(params)
	}
	// 看不到的顾客按编号也不认。
	r = s.fill(token, map[string]any{"customer": map[string]any{"text": "王姐", "id": s.wangB}, "items": []any{cutBy("剪发", "阿峰")}})
	if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Detail(), "customer.id 不是本店能看到的顾客") {
		t.Fatal(r)
	}
	// 别的店（或不存在）的编号同样不认。
	r = s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "王姐", "id": uuid.New()}, "items": []any{cutBy("剪发", "阿峰")}})
	if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Detail(), "customer.id 不是本店能看到的顾客") {
		t.Fatal(r)
	}
}

func TestFillOrderSkipsMergedAndInactive(t *testing.T) {
	s := newFillShop(t)
	// 王姐乙并进王姐甲：名字只剩一位能开单的王姐，直接起草，不再出点选卡片。
	s.Call(t, s.Owner, "merge_customers", map[string]any{"keep_id": s.wangA, "merged_id": s.wangB}, 200)
	_, params := draftParams(t, s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "王姐"}, "items": []any{cutBy("剪发", "阿峰")}}))
	if params["customer_id"] != s.wangA.String() {
		t.Fatal(params)
	}
	// 按编号填已经并走的那位也不认。
	r := s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "王姐", "id": s.wangB}, "items": []any{cutBy("剪发", "阿峰")}})
	if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Err.Error(), "不是本店能看到的顾客") {
		t.Fatal(r)
	}
	// 停用的项目按名字对不上，按编号也不认。
	s.Call(t, s.Owner, "update_item", map[string]any{
		"id": s.cut, "active": false, "name": "剪发", "price": "100.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions": []any{map[string]any{"position_id": s.senior, "required": true}}, "level_prices": []any{}, "member_prices": []any{},
	}, 200)
	r = s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "张先生"}, "items": []any{cutBy("剪发", "阿峰")}})
	if r.Status != http.StatusOK || r.Body["status"] != "missing" || !strings.Contains(r.Body["ask"].(string), "「剪发」") {
		t.Fatal(r)
	}
	r = s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "张先生"}, "items": []any{
		map[string]any{"item": map[string]any{"text": "剪发", "id": s.cut}, "staff": []any{map[string]any{"who": map[string]any{"text": "阿峰"}}}},
	}})
	if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Err.Error(), "不是本店启用的项目") {
		t.Fatal(r)
	}
}

func TestFillOrderNewCustomerComposesGroup(t *testing.T) {
	s := newFillShop(t)
	r := s.fill(s.Owner, map[string]any{"new_customer": map[string]any{"name": "刘女士", "phone": "13600000004"}, "gender": "female", "items": []any{cutBy("剪发", "阿峰")}})
	draft, _ := draftParams(t, r)
	if draft["operation"] != ops.ComposeDraft {
		t.Fatal(draft)
	}
	steps := draft["steps"].([]any)
	if len(steps) != 2 || steps[0].(map[string]any)["operation"] != "create_customer" || steps[1].(map[string]any)["params"].(map[string]any)["customer_id"] != "$1.customer.id" {
		t.Fatal(steps)
	}
	// 新客无性别且称呼不含明确敬称时，仍须追问男客还是女客。
	r = s.fill(s.Owner, map[string]any{"new_customer": map[string]any{"name": "刘明"}, "items": []any{cutBy("剪发", "阿峰")}})
	if r.Body["status"] != "missing" || !strings.Contains(r.Body["ask"].(string), "男客还是女客") {
		t.Fatal(r.Body)
	}
	// 新客称呼带明确中文敬称且未显式填 gender 时，自动推断性别并起草。
	for _, tc := range []struct {
		name string
		want string
	}{
		{"李小姐", "female"},
		{"刘女士", "female"},
		{"王姐", "female"},
		{"赵阿姨", "female"},
		{"周太太", "female"},
		{"孙奶奶", "female"},
		{"小姑娘", "female"},
		{"张先生", "male"},
		{"陈男士", "male"},
		{"李哥", "male"},
		{"吴叔", "male"},
		{"钱大爷", "male"},
	} {
		got := s.fill(s.Owner, map[string]any{"new_customer": map[string]any{"name": tc.name}, "items": []any{cutBy("剪发", "阿峰")}})
		d, _ := draftParams(t, got)
		st := d["steps"].([]any)
		if g := st[0].(map[string]any)["params"].(map[string]any)["gender"]; g != tc.want {
			t.Fatalf("%s create_customer gender = %v, want %s", tc.name, g, tc.want)
		}
		if g := st[1].(map[string]any)["params"].(map[string]any)["gender"]; g != tc.want {
			t.Fatalf("%s open_order gender = %v, want %s", tc.name, g, tc.want)
		}
	}
	// 显式 gender 始终优先于称呼推断。
	explicit := s.fill(s.Owner, map[string]any{"new_customer": map[string]any{"name": "李小姐"}, "gender": "male", "items": []any{cutBy("剪发", "阿峰")}})
	ed, _ := draftParams(t, explicit)
	if g := ed["steps"].([]any)[0].(map[string]any)["params"].(map[string]any)["gender"]; g != "male" {
		t.Fatalf("explicit gender overridden: got %v, want male", g)
	}
}

func TestSubmitFillNeedsTheUnderlyingPermission(t *testing.T) {
	s := newFillShop(t)
	_, assistant := s.Hire("助理甲", "006", "assistant", s.Role("助理"))
	for _, name := range []string{"张先生", "王姐"} {
		r := s.HTTPWithToken(t, assistant, "submit_fill", s.orderArgs(assistant, name))
		if r.Status != http.StatusForbidden || r.Detail() != "permission denied" {
			t.Fatal(r)
		}
	}
	if r := s.AI(t, s.MustCaller(s.Owner), "submit_fill", s.orderArgs(s.Owner, "张先生")); r.Status != http.StatusNotFound || !errors.Is(r.Err, ops.ErrUnknownOperation) {
		t.Fatal(r)
	}
}

// 员工对话里 open_order 被 fill_order 代替：直接调会被拒绝并指向 fill_order；草稿组和人工页面照常可以开单。
func TestOpenOrderReplacedInChatOnly(t *testing.T) {
	s := newFillShop(t)
	caller := s.MustCaller(s.Owner)
	args := []byte(`{"customer_id":"` + s.zhang.String() + `","gender":"male","designated":true,"items":[]}`)
	if _, err := s.Registry.CallChatTool(t.Context(), caller, "open_order", args); err == nil || !strings.Contains(err.Error(), "改用 fill_order") {
		t.Fatalf("err = %v", err)
	}
	for _, tool := range s.Registry.ChatTools(caller) {
		if tool.Name == "open_order" || tool.Name == "submit_fill" {
			t.Fatalf("chat tools carry %s", tool.Name)
		}
	}
	s.Call(t, s.Owner, "open_order", map[string]any{"customer_id": s.zhang, "gender": "male", "designated": false, "items": []any{}}, 200)
}

func TestFillOrderOnlyActiveStaff(t *testing.T) {
	s := newFillShop(t)
	second, _ := s.Hire("阿峰二号", "007", "feng-two")
	s.Call(t, s.Owner, "deactivate_staff", map[string]any{"staff_id": s.feng}, 200)
	// 名字完全相同的阿峰已离职：不算这一层，往下找到在职的阿峰二号直接起草。
	_, params := draftParams(t, s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "张先生"}, "items": []any{cutBy("剪发", "阿峰")}}))
	staff := params["items"].([]any)[0].(map[string]any)["staff"].([]any)[0].(map[string]any)
	if staff["staff_id"] != second.String() {
		t.Fatal(params)
	}
	// 按编号填离职的阿峰也不认。
	r := s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "张先生"}, "items": []any{
		map[string]any{"item": map[string]any{"text": "剪发"}, "staff": []any{map[string]any{"who": map[string]any{"text": "阿峰", "id": s.feng}}}},
	}})
	if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Err.Error(), "不是本店在职员工") {
		t.Fatal(r)
	}
}

// 员工在卡片上点完项目，这个项目却没说谁做：卡片上接着点这个项目岗位的人，不回到对话里问
// （对话里补的话模型会从原话重填槽位，卡片上点过的编号带不过去，又出同一张卡片）。
func TestCardAsksWhoOnTheCardAfterTheItemIsChosen(t *testing.T) {
	s := newFillShop(t)
	s.Call(t, s.Owner, "update_staff", map[string]any{"staff_id": s.feng, "name": "阿峰", "number": "002", "position_id": s.senior}, 200)
	s.Call(t, s.Owner, "update_staff", map[string]any{"staff_id": s.li, "name": "小李", "number": "003", "position_id": s.junior}, 200)
	gone, _ := s.Hire("老陈", "005", "laochen")
	s.Call(t, s.Owner, "update_staff", map[string]any{"staff_id": gone, "name": "老陈", "number": "005", "position_id": s.senior}, 200)
	s.Call(t, s.Owner, "deactivate_staff", map[string]any{"staff_id": gone}, 200)
	// 「剪」包含在剪发和洗剪吹里，要点选项目。
	r := s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "张先生"}, "items": []any{map[string]any{"item": map[string]any{"text": "剪"}}}})
	if r.Status != http.StatusOK || r.Body["status"] != "choose" {
		t.Fatal(r)
	}
	args := s.pick(r.Body, "items[0].item", s.cut.String())
	next := s.Call(t, s.Owner, "submit_fill", args, 200).Body
	assertPublic(t, next["choices"].(map[string]any))
	if next["status"] != "choose" || next["ask"] != nil {
		t.Fatalf("剪发没说谁做时没在卡片上问: %v", next)
	}
	field := next["choices"].(map[string]any)["fields"].([]any)[0].(map[string]any)
	if field["path"] != "items[0].staff[0].who" || field["question"] != "「剪发」谁做？" {
		t.Fatal(field)
	}
	// 只列在职的大工：小李是助理，老板没设岗位，老陈是大工但离职了。
	cands := field["candidates"].([]any)
	if len(cands) != 1 || cands[0].(map[string]any)["id"] != s.feng.String() {
		t.Fatalf("candidates = %v, want only 阿峰", cands)
	}
	args["selections"] = map[string]string{"items[0].staff[0].who": s.feng.String()}
	done := s.Call(t, s.Owner, "submit_fill", args, 200).Body
	_, params := draftParams(t, optest.Result{Status: http.StatusOK, Body: done})
	staff := params["items"].([]any)[0].(map[string]any)["staff"].([]any)[0].(map[string]any)
	if params["customer_id"] != s.zhang.String() || staff["staff_id"] != s.feng.String() || staff["slot"] != float64(1) {
		t.Fatal(params)
	}
	// 在对话里（不是卡片上）没说谁做，照旧问一句。
	if r := s.fill(s.Owner, map[string]any{"customer": map[string]any{"text": "张先生"}, "items": []any{map[string]any{"item": map[string]any{"text": "剪发"}}}}); r.Body["status"] != "missing" || r.Body["ask"] != "「剪发」谁做？" {
		t.Fatal(r)
	}
}

// 点完项目后这个岗位没有在职的人：列出全部在职员工。
func TestCardAsksWhoFromEveryoneWhenThePositionIsEmpty(t *testing.T) {
	s := newFillShop(t)
	r := s.fill(s.Owner, map[string]any{"gender": "male", "items": []any{map[string]any{"item": map[string]any{"text": "剪"}}}})
	args := s.pick(r.Body, "items[0].item", s.cut.String())
	next := s.Call(t, s.Owner, "submit_fill", args, 200).Body
	assertPublic(t, next["choices"].(map[string]any))
	field := next["choices"].(map[string]any)["fields"].([]any)[0].(map[string]any)
	var ids []string
	for _, c := range field["candidates"].([]any) {
		ids = append(ids, c.(map[string]any)["id"].(string))
	}
	if !slices.Contains(ids, s.feng.String()) || !slices.Contains(ids, s.li.String()) {
		t.Fatalf("candidates = %v", ids)
	}
}

// staffList 是一串只写了叫法的员工槽位。
func staffList(names ...string) []any {
	out := make([]any, len(names))
	for i, name := range names {
		out[i] = map[string]any{"who": ref(name)}
	}
	return out
}

func TestFillOrderTopLevelStaffGoesToEveryItem(t *testing.T) {
	s := newFillShop(t)
	staffIDs := func(params map[string]any) []string {
		var out []string
		for _, item := range params["items"].([]any) {
			var ids []string
			for _, x := range item.(map[string]any)["staff"].([]any) {
				ids = append(ids, x.(map[string]any)["staff_id"].(string))
			}
			out = append(out, strings.Join(ids, "+"))
		}
		return out
	}
	open := func(slots map[string]any) optest.Result {
		slots["customer"] = ref("张先生")
		return s.fill(s.Owner, slots)
	}
	feng := s.feng.String()
	bare := func(name string) map[string]any { return map[string]any{"item": ref(name)} }

	// 单个项目、多个项目全没写 staff：顶层的填进每个项目。
	for _, items := range [][]any{{bare("剪发")}, {bare("剪发"), bare("洗剪吹")}} {
		draft, params := draftParams(t, open(map[string]any{"items": items, "staff": staffList("阿峰")}))
		want := slices.Repeat([]string{feng}, len(items))
		if got := staffIDs(params); !slices.Equal(got, want) || !strings.Contains(draft["summary"].(string), "剪发（阿峰）") {
			t.Fatalf("staff = %v, want %v: %v", got, want, draft["summary"])
		}
	}
	// 项目里写的和顶层逐项相同：忽略顶层。
	_, params := draftParams(t, open(map[string]any{"items": []any{cutBy("剪发", "阿峰"), cutBy("洗剪吹", "阿峰")}, "staff": staffList("阿峰")}))
	if got := staffIDs(params); !slices.Equal(got, []string{feng, feng}) {
		t.Fatal(got)
	}
	// 只有部分项目写了且相同：顶层丢掉，没写的项目照问谁做。
	r := open(map[string]any{"items": []any{cutBy("剪发", "阿峰"), bare("洗剪吹")}, "staff": staffList("阿峰")})
	if r.Body["status"] != "missing" || r.Body["ask"] != "「洗剪吹」谁做？" {
		t.Fatal(r)
	}
	// 和顶层不同（人、岗位、人数、编号）：工具错误，不猜。
	roled := []any{map[string]any{"who": ref("阿峰"), "role": "大工"}}
	withID := []any{map[string]any{"who": map[string]any{"text": "阿峰", "id": s.feng}}}
	for _, own := range [][]any{staffList("小李"), roled, staffList("阿峰", "小李"), withID} {
		r = open(map[string]any{"items": []any{map[string]any{"item": ref("剪发"), "staff": own}, bare("洗剪吹")}, "staff": staffList("阿峰")})
		if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Err.Error(), "把员工写到各自项目的 items[].staff 下") {
			t.Fatalf("own %v: %v", own, r)
		}
	}
	// 编号和岗位都相同也算相同。
	both := []any{map[string]any{"who": map[string]any{"text": "阿峰", "id": s.feng}, "role": "大工"}}
	draftParams(t, open(map[string]any{"items": []any{map[string]any{"item": ref("剪发"), "staff": both}}, "staff": both}))
	// 还没说项目：照常问项目。
	r = open(map[string]any{"staff": staffList("阿峰")})
	if r.Body["status"] != "missing" || r.Body["ask"] != "做什么项目？" {
		t.Fatal(r)
	}
}

// 顶层 staff 归一化以后，卡片路径、存下的槽位和点选提交都只见项目里的。
func TestFillOrderTopLevelStaffOnCard(t *testing.T) {
	s := newFillShop(t)
	s.Hire("阿峰二号", "004", "feng2")
	r := s.fill(s.Owner, map[string]any{"customer": ref("张先生"), "items": []any{map[string]any{"item": ref("剪发")}, map[string]any{"item": ref("洗剪吹")}}, "staff": staffList("峰")})
	if r.Status != http.StatusOK || r.Body["status"] != "choose" {
		t.Fatal(r)
	}
	if got := r.Body["fields"].([]any); len(got) != 2 || got[0] != "items[0].staff[0].who" || got[1] != "items[1].staff[0].who" {
		t.Fatal(got)
	}
	card := r.Body["choices"].(map[string]any)
	if slots := card["payload"].(map[string]any); slots["staff"] != nil {
		t.Fatal(slots)
	}
	args := s.pick(r.Body, "items[0].staff[0].who", s.feng.String())
	args["selections"].(map[string]string)["items[1].staff[0].who"] = s.feng.String()
	_, params := draftParams(t, optest.Result{Status: http.StatusOK, Body: s.Call(t, s.Owner, "submit_fill", args, 200).Body})
	for _, item := range params["items"].([]any) {
		if item.(map[string]any)["staff"].([]any)[0].(map[string]any)["staff_id"] != s.feng.String() {
			t.Fatal(params)
		}
	}
}

// customer 和 new_customer 指同一个人时按新客办，其余照旧拒绝。
func TestFillOrderCustomerRepeatingNewCustomer(t *testing.T) {
	s := newFillShop(t)
	newCustomer := map[string]any{"name": "刘女士", "phone": "13600000004"}
	open := func(customer, nc map[string]any) optest.Result {
		return s.fill(s.Owner, map[string]any{"customer": customer, "new_customer": nc, "items": []any{cutBy("剪发", "阿峰")}})
	}
	for _, text := range []string{"刘女士", " 刘女士 ", "13600000004"} {
		draft, _ := draftParams(t, open(ref(text), newCustomer))
		steps := draft["steps"].([]any)
		if len(steps) != 2 || steps[0].(map[string]any)["operation"] != "create_customer" {
			t.Fatalf("%q: %v", text, steps)
		}
	}
	// 和老顾客同名也按员工说的新客建档。
	draft, _ := draftParams(t, open(ref("王姐"), map[string]any{"name": "王姐"}))
	if draft["operation"] != ops.ComposeDraft {
		t.Fatal(draft)
	}
	for _, tc := range []struct{ customer, nc map[string]any }{
		{ref("刘姐"), newCustomer},
		{ref("刘女士"), map[string]any{"name": "李女士"}},
		{ref("0004"), newCustomer},
		{map[string]any{"text": "刘女士", "id": s.wangA}, newCustomer},
	} {
		r := open(tc.customer, tc.nc)
		if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Err.Error(), "只填一个") {
			t.Fatalf("%v: %v", tc.customer, r)
		}
	}
	// 新客的手机号已经有人：建档步照走按手机号查找，用那位顾客，预览里写明已存在。
	draft, _ = draftParams(t, open(ref("刘女士"), map[string]any{"name": "刘女士", "phone": "13800000001"}))
	preview := draft["steps"].([]any)[0].(map[string]any)["preview"].(map[string]any)
	if preview["existed"] != true || preview["customer"].(map[string]any)["id"] != s.wangA.String() {
		t.Fatal(preview)
	}
}
