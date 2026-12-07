package storeai_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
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
	for i, messages := range model.messages {
		found := false
		for _, m := range messages {
			found = found || m.Role == ai.RoleUser && m.Content == "看看"+fakeName1+"的档案"
		}
		if !found {
			t.Fatalf("request %d does not carry the employee's own words unchanged", i)
		}
	}
	requireNoPersonalData(t, strings.ReplaceAll(sent, "看看"+fakeName1+"的档案", ""), fakeName1, fakePhone1, fakeNotePhone)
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

// 记忆里存的是真名（没有顾客编号）。另一个对话召回它时，请求里只能有代号。
func TestRecalledMemoryWithARealNameSendsOnlyTheCode(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{toolTurn("memory_read", map[string]any{"path": "notes/pref.md"}), finalTurn("好的，顾客A喜欢冷棕色")}}
	shop, now, staffID, token := chatShop(t, model)
	addFakeCustomer(t, shop, fakeName1, fakePhone1, "")
	writeMemory(t, shop, staffInbox(t, shop, staffID).ID, "notes/pref.md", fakeName1+"喜欢冷棕色")
	seedFiller(t, shop, staffInbox(t, shop, staffID).ID)
	mc := &memoryClassifier{recall: picks("notes/pref.md")}
	conversationID := askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "给我报个价")

	requireNoPersonalData(t, sentText(model), fakeName1, fakePhone1)
	if !strings.Contains(sentText(model), "顾客A喜欢冷棕色") {
		t.Fatalf("the recalled note and the tool result carry no code:\n%s", sentText(model))
	}
	// 召回用的分类器模型同样只看到代号。
	if recall := mc.lastUser("recall"); strings.Contains(recall, fakeName1) || !strings.Contains(recall, "顾客A") {
		t.Fatalf("recall input = %s", recall)
	}
	answer := messageSummary(getConversation(t, shop, token, conversationID))
	if last := answer[len(answer)-1]; last != "assistant:好的，"+fakeName1+"喜欢冷棕色" {
		t.Fatalf("the answer shown to people = %q", last)
	}
}

// 记忆提取是分类器模型：员工说的真名和手机号不能发给它，它写回的代号要换回真名再存。
func TestMemoryExtractionRequestsAreDeidentified(t *testing.T) {
	for name, withClassifier := range map[string]bool{"configured classifier": true, "main model fallback": false} {
		t.Run(name, func(t *testing.T) {
			model := &scriptedModel{turns: []ai.Message{finalTurn("好的，记住了")}}
			shop, now, staffID, token := chatShop(t, model)
			inbox := staffInbox(t, shop, staffID)
			addFakeCustomer(t, shop, fakeName1, fakePhone1, "")
			utterance := "不对，" + fakeName1 + " " + fakePhone1 + " 要改到周五"
			extract := candidates(candidate("notes/friday.md", "correction", "顾客A改约要放到周五"))
			runner := newRunner(shop, model)
			run := runner.Run
			var asked func() string
			if withClassifier {
				mc := &memoryClassifier{extract: extract}
				run, asked = memoryRunner(shop, model, mc).Run, func() string { return mc.lastUser("extract") }
			} else {
				runner.Classifier = nil
				asked = func() string { return extractRequest(model) }
				model.turns = append(model.turns, finalTurn(extract))
			}
			askOnce(t, shop, now, token, run, utterance)

			request := asked()
			if request == "" {
				t.Fatal("no extraction request was made")
			}
			requireNoPersonalData(t, request, fakeName1, fakePhone1)
			if _, ok := memoryFile(t, shop, inbox.ID, "notes/friday.md"); !ok {
				t.Fatal("the extracted note was not stored")
			}
			if stored := readMemory(t, shop, inbox.ID, "notes/friday.md"); !strings.Contains(stored, fakeName1+"改约要放到周五") {
				t.Fatalf("stored note = %q, want the real name restored", stored)
			}
		})
	}
}

// extractRequest 返回主模型收到的记忆提取请求里的用户消息，没有则为空。
func extractRequest(model *scriptedModel) string {
	model.mu.Lock()
	defer model.mu.Unlock()
	for _, messages := range model.messages {
		if len(messages) == 2 && messages[0].Content == storeai.MemoryExtractPromptForTest {
			return messages[1].Content
		}
	}
	return ""
}

// 姓名只由 ASCII 字母数字组成时，只有整词出现才分配代号；UUID、单号里的片段不算。
func TestResolveByNameSkipsFragmentsOfIDs(t *testing.T) {
	model := &scriptedModel{}
	shop, _, _, token := chatShop(t, model)
	id := addFakeCustomer(t, shop, "dd", fakePhone1, "")
	conversationID, _ := mustSend(t, shop, token, "查一下", nil)
	owner := uuid.MustParse(conversationID)
	resolve := func(text string) []ai.CustomerCode {
		t.Helper()
		codes, err := storeai.ResolveConversationCodesForTest(t.Context(), shop.Pool, shop.Res.TenantID, shop.Res.StoreID, owner, text)
		if err != nil {
			t.Fatal(err)
		}
		return codes
	}
	for _, text := range []string{
		"单 1998e469-2db2-4b1d-9354-dd9a7e3d1c7f 的情况",
		"单号 X260919073978dd 和券码 mgj-replay-ddX260919074003-1",
	} {
		if codes := resolve(text); len(codes) != 0 {
			t.Fatalf("%q was given codes %+v", text, codes)
		}
	}
	codes := resolve("单 1998e469-2db2-4b1d-9354-dd9a7e3d1c7f，dd 今天来了")
	if len(codes) != 1 || codes[0].ID != id || codes[0].Code != "顾客A" {
		t.Fatalf("whole word dd got %+v", codes)
	}
}
