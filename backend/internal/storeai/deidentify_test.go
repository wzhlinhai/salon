package storeai_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 假顾客：姓名和手机号都是编的。备注里夹着另一个手机号。
const (
	fakeName1, fakePhone1 = "测试顾客甲", "13800000001"
	fakeName2, fakePhone2 = "测试顾客乙", "13800000002"
	fakeNotePhone         = "13812345678"
)

func addFakeCustomer(t *testing.T, shop *optest.Shop, name, phone, note string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := shop.Pool.Exec(context.Background(),
		`INSERT INTO customers (id,tenant_id,store_id,name,phone,note,created_by) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		id, shop.Res.TenantID, shop.Res.StoreID, name, phone, note, shop.Res.OwnerID); err != nil {
		t.Fatal(err)
	}
	return id
}

// sentText 把模型收到的全部请求摊成一段文字，包括正文、摘要、请求说明和工具调用参数。
func sentText(model *scriptedModel) string {
	model.mu.Lock()
	defer model.mu.Unlock()
	var out []string
	for _, messages := range model.messages {
		for _, m := range messages {
			out = append(out, m.Content, m.Summary, m.Request)
			for _, call := range m.ToolCalls {
				out = append(out, call.Arguments)
			}
		}
	}
	return strings.Join(out, "\n")
}

func requireNoPersonalData(t *testing.T, sent string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(sent, secret) {
			t.Fatalf("the model request contains %q", secret)
		}
	}
}

func TestEmployeeConversationSendsCodesAndShowsRealNames(t *testing.T) {
	model := &scriptedModel{}
	shop, now, _, token := chatShop(t, model)
	id := addFakeCustomer(t, shop, fakeName1, fakePhone1, "下次改约请打 "+fakeNotePhone)
	model.turns = []ai.Message{
		toolTurn("get_customer", map[string]any{"id": id}),
		toolTurn("tool_search", map[string]any{"names": []string{"create_customer"}}),
		toolTurn("create_customer", map[string]any{"name": "顾客A", "summary": "给顾客A建档", "utterance": "帮我建个档"}),
		finalTurn("顾客A 的档案看过了，已起草"),
	}
	conversationID, _ := mustSend(t, shop, token, "看看"+fakeName1+"的档案", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	sent := sentText(model)
	// #726：员工自己的话不再豁免，发给模型的每一遍请求都带代号和打码手机号，绝不含顾客真名或原号。
	for i, messages := range model.messages {
		found := false
		for _, m := range messages {
			found = found || m.Role == ai.RoleUser && m.Content == "看看顾客A的档案"
		}
		if !found {
			t.Fatalf("request %d does not carry the de-identified employee words", i)
		}
	}
	requireNoPersonalData(t, sent, fakeName1, fakeName2, fakePhone1, fakeNotePhone)
	if !strings.Contains(sent, "顾客A") || !strings.Contains(sent, "138****5678") {
		t.Fatalf("the request has neither the code nor the masked note phone:\n%s", sent)
	}
	answer := messageSummary(getConversation(t, shop, token, conversationID))
	if last := answer[len(answer)-1]; !strings.Contains(last, fakeName1+" 的档案看过了") || strings.Contains(last, "顾客A") {
		t.Fatalf("the answer shown to people = %q", last)
	}
	if n := countRows(t, shop, `SELECT count(*) FROM ai_drafts WHERE summary = $1 AND params->>'name' = $2`, "给"+fakeName1+"建档", fakeName1); n != 1 {
		t.Fatalf("drafts with the real name in summary and params = %d, want 1", n)
	}
}

// #726 守卫：员工原话里同时有本店顾客姓名、别名和完整手机号，发给模型的每个请求都没有它们；模型回传的工具参数里的代号还原成真名查顾客，给人和存下的回答仍是真名。
func TestEmployeeWordsWithCustomerNameAndPhoneAreDeidentifiedButToolArgsRestored(t *testing.T) {
	model := &scriptedModel{}
	shop, now, _, token := chatShop(t, model)
	id := addFakeCustomer(t, shop, fakeName1, fakePhone1, "")
	// 别名同样换代号：先把别名记到顾客上。
	shop.Call(t, shop.Owner, "set_customer_aliases", map[string]any{"id": id, "aliases": []any{"张姐"}}, 200)
	// search_customers 在按需取用（tool-trim）里，先 tool_search 取定义，和线上对话一致。
	model.turns = []ai.Message{
		toolTurn("tool_search", map[string]any{"names": []string{"search_customers"}}),
		toolTurn("search_customers", map[string]any{"query": "顾客A"}),
		finalTurn("顾客A 已看过，给顾客A 建了草稿"),
	}
	conversationID, _ := mustSend(t, shop, token, "把"+fakeName1+" "+fakePhone1+" 的电话改成 13800009999，并查张姐的档案", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	sent := sentText(model)
	requireNoPersonalData(t, sent, fakeName1, fakeName2, fakePhone1, "张姐")
	// 员工原话里有本店顾客姓名、别名和手机号，以及另一个新手机号；发给模型的每一遍请求里本店顾客只以代号出现、所有手机号都打码。
	if !strings.Contains(sent, "顾客A") || !strings.Contains(sent, "138****0001") || !strings.Contains(sent, "138****9999") {
		t.Fatalf("the model request lacks code or masked phones:\n%s", sent)
	}
	// 工具参数还原：模型把 search_customers 的 query 写成代号 顾客A，执行前还原为真名（别名张姐），工具返回带出该顾客编号。
	if !strings.Contains(sent, id.String()) {
		t.Fatalf("search_customers with code parameter did not resolve to the real customer id:\n%s", sent)
	}
	// 给人看/存下的是真名。
	answer := messageSummary(getConversation(t, shop, token, conversationID))
	if last := answer[len(answer)-1]; !strings.Contains(last, fakeName1) || strings.Contains(last, "顾客A") {
		t.Fatalf("answer = %q", last)
	}
}

func TestEmployeeConversationKeepsTheCodeAcrossTurns(t *testing.T) {
	model := &scriptedModel{}
	shop, now, _, token := chatShop(t, model)
	first := addFakeCustomer(t, shop, fakeName1, fakePhone1, "")
	second := addFakeCustomer(t, shop, fakeName2, fakePhone2, "")
	model.turns = []ai.Message{
		toolTurn("get_customer", map[string]any{"id": first}), finalTurn("看了顾客A"),
		toolTurn("get_customer", map[string]any{"id": second}), toolTurn("get_customer", map[string]any{"id": first}), finalTurn("看了顾客B和顾客A"),
	}
	conversationID, _ := mustSend(t, shop, token, "查甲", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	mustSend(t, shop, token, "再查乙和甲", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now, newRunner(shop, model).Run)

	requireNoPersonalData(t, sentText(model), fakeName1, fakeName2, fakePhone1, fakePhone2)
	answer := messageSummary(getConversation(t, shop, token, conversationID))
	if last := answer[len(answer)-1]; last != "assistant:看了"+fakeName2+"和"+fakeName1 {
		t.Fatalf("second answer = %q, the codes drifted between turns", last)
	}
	if n := countRows(t, shop, `SELECT count(*) FROM ai_customer_codes WHERE conversation_id = $1`, uuid.MustParse(conversationID)); n != 2 {
		t.Fatalf("stored codes = %d, want one per customer", n)
	}
	if n := countRows(t, shop, `SELECT count(*) FROM ai_customer_codes WHERE conversation_id = $1 AND customer_id = $2 AND code = '顾客A'`, uuid.MustParse(conversationID), first); n != 1 {
		t.Fatal("the first customer is not 顾客A")
	}
}

func TestStoreRunSendsCodesAndKeepsThemAcrossRuns(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	first := addFakeCustomer(t, shop, fakeName1, fakePhone1, "备注 "+fakeNotePhone)
	second := addFakeCustomer(t, shop, fakeName2, fakePhone2, "")
	redemption := insertCouponRedemption(t, shop, now)
	subject := storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: redemption}
	inbox := storeInbox(t, shop)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("get_customer", map[string]any{"id": first}), finalTurn("甲已看"),
		toolTurn("get_customer", map[string]any{"id": second}), toolTurn("get_customer", map[string]any{"id": first}), finalTurn("乙和甲已看"),
	}}
	emitEvent(t, shop, inbox, now, storeai.EventFollowUpDue, "coupon_redeemed:"+redemption.String(), subject, `{}`)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	emitEvent(t, shop, inbox, now, storeai.EventFollowUpDue, "coupon_redeemed:again:"+redemption.String(), subject, `{}`)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	if model.calls != 5 {
		t.Fatalf("model calls = %d, want 5", model.calls)
	}
	sent := sentText(model)
	requireNoPersonalData(t, sent, fakeName1, fakeName2, fakePhone1, fakePhone2, fakeNotePhone)
	if !strings.Contains(sent, "138****5678") {
		t.Fatalf("the note phone is not masked in the request:\n%s", sent)
	}
	if n := countRows(t, shop, `SELECT count(*) FROM ai_customer_codes WHERE session_id IS NOT NULL AND (customer_id, code) IN (($1, '顾客A'), ($2, '顾客B'))`, first, second); n != 2 {
		t.Fatalf("stored codes matching the order of first appearance = %d, want 2", n)
	}
	if n := countRows(t, shop, `SELECT count(DISTINCT session_id) FROM ai_customer_codes`); n != 1 {
		t.Fatalf("the two runs used %d sessions, want one", n)
	}
}

func TestStoreAICallerHasNoFullPhone(t *testing.T) {
	caller := storeai.StoreCallerForTest(uuid.New(), uuid.New())
	if _, held := caller.Permissions[perm.CustomerFullPhone]; held || caller.Has(perm.CustomerFullPhone) {
		t.Fatal("the store AI caller holds customer.full_phone")
	}
	if !caller.Has(perm.CustomerView) {
		t.Fatal("the store AI caller lost its other permissions")
	}
}

func TestNoDeidentifyOwnerSendsNothing(t *testing.T) {
	inner := &scriptedModel{turns: []ai.Message{finalTurn("不该被调用")}}
	model := storeai.NoOwnerModelForTest(&storeai.Runner{}, inner)
	if _, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: fakeName1}}, nil); err == nil {
		t.Fatal("a model without a de-identification owner answered")
	}
	if inner.calls != 0 || len(inner.messages) != 0 {
		t.Fatalf("the inner model was called %d times", inner.calls)
	}
}

// 记忆里存的是真名（没有顾客编号）。另一个对话召回或检索它时，请求里只能有代号。
func TestRecalledMemoryWithARealNameSendsOnlyTheCode(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{
		toolTurn(aimemory.SearchKnowledgeName, map[string]any{"query": "冷棕色"}),
		toolTurn("memory_read", map[string]any{"path": "notes/pref.md"}),
		finalTurn("好的，顾客A喜欢冷棕色"),
	}}
	shop, now, staffID, token := chatShop(t, model)
	addFakeCustomer(t, shop, fakeName1, fakePhone1, "")
	writeMemory(t, shop, staffInbox(t, shop, staffID).ID, "notes/pref.md", fakeName1+"喜欢冷棕色")
	seedFiller(t, shop, staffInbox(t, shop, staffID).ID)
	mc := &memoryClassifier{}
	conversationID := askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "冷棕色偏好是什么")

	requireNoPersonalData(t, sentText(model), fakeName1, fakePhone1)
	if !strings.Contains(sentText(model), "顾客A喜欢冷棕色") {
		t.Fatalf("the recalled note and the tool result carry no code:\n%s", sentText(model))
	}
	answer := messageSummary(getConversation(t, shop, token, conversationID))
	if last := answer[len(answer)-1]; last != "assistant:好的，"+fakeName1+"喜欢冷棕色" {
		t.Fatalf("the answer shown to people = %q", last)
	}
}

func resolveCodes(t *testing.T, shop *optest.Shop, conversationID, text string) []ai.CustomerCode {
	t.Helper()
	codes, err := storeai.ResolveConversationCodesForTest(t.Context(), shop.Pool, shop.Res.TenantID, shop.Res.StoreID, uuid.MustParse(conversationID), text)
	if err != nil {
		t.Fatal(err)
	}
	return codes
}

// 姓名只由 ASCII 字母数字组成时，只有整词出现才分配代号；UUID、单号里的片段不算。
func TestResolveByNameSkipsFragmentsOfIDs(t *testing.T) {
	model := &scriptedModel{}
	shop, _, _, token := chatShop(t, model)
	id := addFakeCustomer(t, shop, "dd", fakePhone1, "")
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	for _, text := range []string{
		"单 1998e469-2db2-4b1d-9354-dd9a7e3d1c7f 的情况",
		"单号 X260919073978dd 和券码 mgj-replay-ddX260919074003-1",
	} {
		if codes := resolveCodes(t, shop, conversationID, text); len(codes) != 0 {
			t.Fatalf("%q was given codes %+v", text, codes)
		}
	}
	codes := resolveCodes(t, shop, conversationID, "单 1998e469-2db2-4b1d-9354-dd9a7e3d1c7f，dd 今天来了")
	if len(codes) != 1 || codes[0].ID != id || codes[0].Code != "顾客A" {
		t.Fatalf("whole word dd got %+v", codes)
	}
}

// 纯数字顾客姓名（例如手机尾号）在金额、日期、时间、百分比和 JSON 数值里出现时不分配代号；
// 在 JSON 字符串或自然语言里真正提到顾客时仍正常分配代号。
func TestResolveByNameSkipsPureDigitNumericContexts(t *testing.T) {
	model := &scriptedModel{}
	shop, _, _, token := chatShop(t, model)
	id6596 := addFakeCustomer(t, shop, "6596", fakePhone1, "")
	id55 := addFakeCustomer(t, shop, "55", fakePhone2, "")
	addFakeCustomer(t, shop, "16", "13800000003", "")
	addFakeCustomer(t, shop, "12", "13800000004", "")
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	for _, text := range []string{
		`{"visits":16,"orders":55,"delta":-6596.55,"date":"2026-12-13","time":"14:55:00","rate":"16%"}`,
		"欠款 -6596.55，11/14 14:55:00，占比 16%，[16, 55]",
	} {
		if codes := resolveCodes(t, shop, conversationID, text); len(codes) != 0 {
			t.Fatalf("%q was given codes %+v", text, codes)
		}
	}
	codes := resolveCodes(t, shop, conversationID, `{"name":"6596","delta":-6596.55,"visits":16,"orders":55}`)
	if len(codes) != 1 || codes[0].ID != id6596 || codes[0].Code != "顾客A" {
		t.Fatalf("JSON string name 6596 got %+v", codes)
	}
	codes = resolveCodes(t, shop, conversationID, "帮 55 开单")
	if len(codes) != 2 || codes[1].ID != id55 || codes[1].Code != "顾客B" {
		t.Fatalf("prose name 55 got %+v", codes)
	}
}

func addFakeAlias(t *testing.T, shop *optest.Shop, customerID uuid.UUID, alias string) {
	t.Helper()
	if _, err := shop.Pool.Exec(context.Background(),
		`INSERT INTO aliases (tenant_id, store_id, kind, customer_id, alias) VALUES ($1,$2,'customer',$3,$4)`,
		shop.Res.TenantID, shop.Res.StoreID, customerID, alias); err != nil {
		t.Fatal(err)
	}
}

// 顾客别名和姓名一样换成代号，回答里换回；备注里不是本店员工的称呼换成占位再还原，本店员工的称呼放行。
func TestEmployeeConversationHidesAliasesAndHonorificNames(t *testing.T) {
	model := &scriptedModel{}
	shop, now, _, token := chatShop(t, model)
	shop.Hire("刘老师", "902", "liu-teacher", shop.Role("发型师"))
	id := addFakeCustomer(t, shop, fakeName1, fakePhone1, "张姐喜欢冷棕色，介绍人李姐，上次是刘老师做的")
	addFakeAlias(t, shop, id, "张姐")
	model.turns = []ai.Message{
		toolTurn("get_customer", map[string]any{"id": id}),
		finalTurn("顾客A是人物A介绍来的，刘老师做过"),
	}
	conversationID, _ := mustSend(t, shop, token, "看看这位顾客的档案", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)

	sent := sentText(model)
	requireNoPersonalData(t, strings.ReplaceAll(sent, "看看这位顾客的档案", ""), fakeName1, "张姐", "李姐", fakePhone1)
	if !strings.Contains(sent, "顾客A喜欢冷棕色，介绍人人物A，上次是刘老师做的") {
		t.Fatalf("the request has no code, placeholder or the staff name left alone:\n%s", sent)
	}
	answer := messageSummary(getConversation(t, shop, token, conversationID))
	if last := answer[len(answer)-1]; last != "assistant:"+fakeName1+"是李姐介绍来的，刘老师做过" {
		t.Fatalf("the answer shown to people = %q", last)
	}
}

// 只用别名提到的顾客也分到代号，并带着别名交给去标识。
func TestResolveByAliasAssignsCode(t *testing.T) {
	model := &scriptedModel{}
	shop, _, _, token := chatShop(t, model)
	id := addFakeCustomer(t, shop, fakeName1, fakePhone1, "")
	addFakeAlias(t, shop, id, "张姐")
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	codes := resolveCodes(t, shop, conversationID, "今天张姐来了")
	if len(codes) != 1 || codes[0].ID != id || codes[0].Code != "顾客A" || len(codes[0].Aliases) != 1 || codes[0].Aliases[0] != "张姐" || codes[0].Name != fakeName1 {
		t.Fatalf("codes = %+v", codes)
	}
	if codes = resolveCodes(t, shop, conversationID, "姐姐来了"); len(codes) != 1 {
		t.Fatalf("an unrelated text must not add codes: %+v", codes)
	}
}

func addStaffAlias(t *testing.T, shop *optest.Shop, storeID, staffID uuid.UUID, alias string) {
	t.Helper()
	if _, err := shop.Pool.Exec(context.Background(),
		`INSERT INTO aliases (tenant_id, store_id, kind, staff_id, alias) VALUES ($1,$2,'staff',$3,$4)`,
		shop.Res.TenantID, storeID, staffID, alias); err != nil {
		t.Fatal(err)
	}
}

// 顾客别名和本店员工姓名或员工别名相同（不分大小写）时不进代号字典：员工名放行优先，「小李做的」不能被换成顾客代号。
func TestCustomerAliasSameAsStaffNameStaysOutOfTheCodeBook(t *testing.T) {
	model := &scriptedModel{}
	shop, _, staffID, token := chatShop(t, model) // 本店员工「小李」
	addStaffAlias(t, shop, shop.Res.StoreID, staffID, "Amy")
	id := addFakeCustomer(t, shop, fakeName1, fakePhone1, "")
	for _, alias := range []string{"小李", "AMY", "张姐"} {
		addFakeAlias(t, shop, id, alias)
	}
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	// 只有员工名一样的别名被提到时，这位顾客不分代号（先问这一句：分过代号的顾客会一直留在账本里）。
	if codes := resolveCodes(t, shop, conversationID, "小李做的，AMY 也在"); len(codes) != 0 {
		t.Fatalf("a staff name must not give a customer a code: %+v", codes)
	}
	codes := resolveCodes(t, shop, conversationID, "今天张姐来了，小李做的")
	if len(codes) != 1 || strings.Join(codes[0].Aliases, "|") != "张姐" {
		t.Fatalf("aliases in the code book = %+v, want only the one that is not a staff name", codes)
	}
}

// 别的门店的员工姓名和别名不算本店员工名单；别的门店给本店顾客记的别名也不进本店的代号字典。
func TestDeidentifyBooksStayInTheirOwnStore(t *testing.T) {
	model := &scriptedModel{}
	shop, _, _, token := chatShop(t, model)
	var otherStore, otherStaff uuid.UUID
	if err := shop.Pool.QueryRow(t.Context(), `INSERT INTO stores(tenant_id,name) VALUES($1,'别店') RETURNING id`, shop.Res.TenantID).Scan(&otherStore); err != nil {
		t.Fatal(err)
	}
	if err := shop.Pool.QueryRow(t.Context(), `INSERT INTO staff(tenant_id,store_id,name,number) VALUES($1,$2,'外店员工','999') RETURNING id`, shop.Res.TenantID, otherStore).Scan(&otherStaff); err != nil {
		t.Fatal(err)
	}
	addStaffAlias(t, shop, otherStore, otherStaff, "外店叫法")
	names, err := storeai.StaffNamesForTest(t.Context(), shop.Pool, shop.Res.TenantID, shop.Res.StoreID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names, "小李") || slices.Contains(names, "外店员工") || slices.Contains(names, "外店叫法") {
		t.Fatalf("staff names = %v", names)
	}
	id := addFakeCustomer(t, shop, fakeName1, fakePhone1, "")
	addFakeAlias(t, shop, id, "张姐")
	if _, err := shop.Pool.Exec(t.Context(),
		`INSERT INTO aliases (tenant_id, store_id, kind, customer_id, alias) VALUES ($1,$2,'customer',$3,'外店李姐')`,
		shop.Res.TenantID, otherStore, id); err != nil {
		t.Fatal(err)
	}
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	codes := resolveCodes(t, shop, conversationID, "今天"+fakeName1+"来了")
	if len(codes) != 1 || strings.Join(codes[0].Aliases, "|") != "张姐" {
		t.Fatalf("code book aliases = %+v, want only this store's alias", codes)
	}
}
