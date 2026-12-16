package aiconversations_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// pageMessage 返回发给模型的这一轮里，紧跟员工那句话的页面上下文；没有时为空串。
func pageMessage(t *testing.T, messages []ai.Message, words string) string {
	t.Helper()
	for i, m := range messages {
		if m.Role == ai.RoleUser && m.Content == words {
			if i+1 < len(messages) && strings.HasPrefix(messages[i+1].Content, aiconversations.PagePrefix) {
				return messages[i+1].Content
			}
			return ""
		}
	}
	t.Fatalf("staff words %q not in %+v", words, messages)
	return ""
}

// 在顾客档案页说「给她开个剪发，阿峰做」：店里有两位王姐，页面上下文带着正在看的那位，模型直接按编号填 fill_order 起草，
// 不再问是谁（工单 #616 的验收场景）。上下文紧跟员工那句话另起一条，顾客姓名换成代号，员工的原话照旧原样发。
func TestPageContextNamesTheCustomerOnScreen(t *testing.T) {
	s := optest.OpenShop(t)
	s.SetNow(settings.Date(time.Now()).Add(12 * time.Hour))
	position := call(t, s, s.Owner, "create_position", map[string]any{"name": "大工"}).Body["id"]
	call(t, s, s.Owner, "create_item", map[string]any{
		"name": "剪发", "price": "100.00", "discountable": true, "labor_fee_amount": nil, "labor_fee_percent": nil,
		"positions": []any{map[string]any{"position_id": position, "required": true}}, "level_prices": []any{}, "member_prices": []any{},
	})
	s.Hire("阿峰", "002", "feng")
	var ids []string
	for _, phone := range []string{"13800000001", "13900000002"} {
		ids = append(ids, call(t, s, s.Owner, "create_customer", map[string]any{"name": "王姐", "phone": phone, "gender": "female"}).Body["customer"].(map[string]any)["id"].(string))
	}
	onScreen := ids[1]
	const words = "给她开个剪发，阿峰做"
	var page string
	model := &aitest.Model{Handler: func(_ context.Context, n int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if n == 1 {
			page = pageMessage(t, messages, words)
			args, _ := json.Marshal(map[string]any{
				"customer": map[string]any{"text": "她", "id": onScreen},
				"items":    []any{map[string]any{"item": map[string]any{"text": "剪发"}, "staff": []any{map[string]any{"who": map[string]any{"text": "阿峰"}}}}},
			})
			return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "call_fill", Name: "fill_order", Arguments: string(args)}}}, nil
		}
		return ai.Message{Role: ai.RoleAssistant, Content: "起草好了，请确认。"}, nil
	}}
	s.SetAIModel(model)
	body := send(t, s, s.Owner, words, map[string]any{"context": map[string]any{"page": "顾客档案", "kind": "customer", "id": onScreen, "date": "2026-12-11"}})
	if !strings.Contains(page, "页面：顾客档案") || !strings.Contains(page, "顾客编号 "+onScreen) || !strings.Contains(page, "选中的日期：2026-12-11") ||
		!strings.Contains(page, ai.CodePrefix) || strings.Contains(page, "王姐") {
		t.Fatalf("page context = %q", page)
	}
	drafts := body["drafts"].([]any)
	if len(drafts) != 1 {
		t.Fatal(body)
	}
	params := drafts[0].(map[string]any)["params"].(map[string]any)
	if params["customer_id"] != onScreen {
		t.Fatal(params)
	}
	// 员工看到的对话里只有自己的原话，页面上下文不显示。
	for _, m := range conversationMessages(t, s, body["conversation_id"]) {
		if strings.Contains(m["content"].(string), aiconversations.PagePrefix) {
			t.Fatal(m)
		}
	}
}

// 上下文只是提示：看不到的顾客（本人范围外的、不存在的）、没有查看权限的单不带进去，也不报错。别的店见 TestPageContextStaysInItsOwnStore。
func TestPageContextDropsWhatTheCallerCannotSee(t *testing.T) {
	s := optest.OpenShop(t)
	var asked []ai.Message
	model := &aitest.Model{Handler: func(_ context.Context, _ int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		asked = messages
		return ai.Message{Role: ai.RoleAssistant, Content: "好的。"}, nil
	}}
	s.SetAIModel(model)
	role := call(t, s, s.Owner, "create_role", map[string]any{"name": "本人顾客", "permissions": []any{
		map[string]any{"permission": "customer.view", "scope": "self"},
	}}).Body
	selfID, token := s.Hire("小陈", "005", "chen", uuid.MustParse(role["id"].(string)))
	mine := call(t, s, s.Owner, "create_customer", map[string]any{"name": "王姐", "phone": "13800000001"}).Body["customer"].(map[string]any)["id"].(string)
	other := call(t, s, s.Owner, "create_customer", map[string]any{"name": "李哥", "phone": "13900000002"}).Body["customer"].(map[string]any)["id"].(string)
	call(t, s, s.Owner, "assign_customer_responsible", map[string]any{"customer_ids": []string{mine}, "staff_id": selfID})
	for _, focus := range []map[string]any{
		{"kind": "customer", "id": other},
		{"kind": "customer", "id": uuid.New()},
		{"kind": "order", "id": uuid.New()},
	} {
		send(t, s, token, "看一下", map[string]any{"context": focus})
		if page := pageMessage(t, asked, "看一下"); page != "" {
			t.Fatalf("context %v leaked %q", focus, page)
		}
	}
	// 看得到的那位照常带上。
	send(t, s, token, "她上次做的什么", map[string]any{"context": map[string]any{"kind": "customer", "id": mine}})
	if page := pageMessage(t, asked, "她上次做的什么"); !strings.Contains(page, "顾客编号 "+mine) {
		t.Fatalf("page = %q", page)
	}
}

// 系统提示里说明「【当前页面】」那一行是什么，用的必须是同一个开头，否则模型不知道这行是页面上下文。
func TestSystemPromptExplainsThePagePrefix(t *testing.T) {
	if !strings.Contains(ai.PromptTemplate(), "“"+aiconversations.PagePrefix+"”") {
		t.Fatalf("system prompt does not explain %s", aiconversations.PagePrefix)
	}
}

// 单和预约走对应读操作的授权：没有查看权限的员工，页面上下文里不带它们的编号；有权限的照常带上。
func TestPageContextNeedsTheReadPermission(t *testing.T) {
	s := optest.OpenShop(t)
	var asked []ai.Message
	model := &aitest.Model{Handler: func(_ context.Context, _ int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		asked = messages
		return ai.Message{Role: ai.RoleAssistant, Content: "好的。"}, nil
	}}
	s.SetAIModel(model)
	order := call(t, s, s.Owner, "open_order", map[string]any{"gender": "female", "designated": false, "items": []any{}}).Body["id"].(string)
	customer := call(t, s, s.Owner, "create_customer", map[string]any{"name": "王姐", "phone": "13800000001"}).Body["customer"].(map[string]any)["id"].(string)
	pos := call(t, s, s.Owner, "create_position", map[string]any{"name": "大工"}).Body["id"]
	item := call(t, s, s.Owner, "create_item", map[string]any{
		"name": "剪发", "price": "100", "discountable": true, "duration_minutes": 45, "bookable": true,
		"labor_fee_amount": nil, "labor_fee_percent": nil, "positions": []any{map[string]any{"position_id": pos, "required": true}}, "level_prices": []any{}, "member_prices": []any{},
	}).Body["id"].(string)
	cst := time.FixedZone("CST", 8*3600)
	week := time.Now().In(cst).AddDate(0, 0, 7)
	starts := time.Date(week.Year(), week.Month(), week.Day(), 15, 0, 0, 0, cst)
	appointment := call(t, s, s.Owner, "create_appointment", map[string]any{
		"customer_id": customer, "staff_id": s.MustCaller(s.Owner).StaffID, "starts_at": starts, "items": []any{map[string]any{"item_id": item}},
	}).Body["id"].(string)

	role := call(t, s, s.Owner, "create_role", map[string]any{"name": "只看顾客", "permissions": []any{
		map[string]any{"permission": "customer.view", "scope": "store"},
	}}).Body
	_, token := s.Hire("小陈", "005", "chen", uuid.MustParse(role["id"].(string)))
	for _, who := range []struct {
		name, token string
		sees        bool
	}{{"只看顾客", token, false}, {"老板", s.Owner, true}} {
		for _, focus := range []struct{ kind, id, line string }{
			{"order", order, "单据编号 " + order},
			{"appointment", appointment, "预约编号 " + appointment},
		} {
			words := who.name + "看" + focus.kind
			send(t, s, who.token, words, map[string]any{"context": map[string]any{"kind": focus.kind, "id": focus.id}})
			if page := pageMessage(t, asked, words); strings.Contains(page, focus.line) != who.sees {
				t.Fatalf("%s %s: page = %q", who.name, focus.kind, page)
			}
		}
	}
	// 已合并进别人的顾客不带：员工看的是旧档案，AI 该用保留的那位。
	merged := call(t, s, s.Owner, "create_customer", map[string]any{"name": "王姐旧档", "phone": "13800000003"}).Body["customer"].(map[string]any)["id"].(string)
	call(t, s, s.Owner, "merge_customers", map[string]any{"keep_id": customer, "merged_id": merged})
	send(t, s, s.Owner, "看合并的", map[string]any{"context": map[string]any{"kind": "customer", "id": merged}})
	if page := pageMessage(t, asked, "看合并的"); page != "" {
		t.Fatalf("merged customer leaked: %q", page)
	}
}

// pageFixtures 在店里建好顾客、单和下周的一条预约（给 staffID 做），返回它们的编号。do 用谁、在哪家店调接口。
func pageFixtures(t *testing.T, do func(op string, args map[string]any) map[string]any, staffID uuid.UUID) (customer, order, appointment string) {
	t.Helper()
	order = do("open_order", map[string]any{"gender": "female", "designated": false, "items": []any{}})["id"].(string)
	customer = do("create_customer", map[string]any{"name": "王姐"})["customer"].(map[string]any)["id"].(string)
	pos := do("create_position", map[string]any{"name": "大工"})["id"]
	item := do("create_item", map[string]any{
		"name": "剪发", "price": "100", "discountable": true, "duration_minutes": 45, "bookable": true,
		"labor_fee_amount": nil, "labor_fee_percent": nil, "positions": []any{map[string]any{"position_id": pos, "required": true}}, "level_prices": []any{}, "member_prices": []any{},
	})["id"].(string)
	cst := time.FixedZone("CST", 8*3600)
	week := time.Now().In(cst).AddDate(0, 0, 7)
	starts := time.Date(week.Year(), week.Month(), week.Day(), 15, 0, 0, 0, cst)
	appointment = do("create_appointment", map[string]any{
		"customer_id": customer, "staff_id": staffID, "starts_at": starts, "items": []any{map[string]any{"item_id": item}},
	})["id"].(string)
	return customer, order, appointment
}

// asOwner 用本店老板调接口。
func asOwner(t *testing.T, s *optest.Shop) func(op string, args map[string]any) map[string]any {
	return func(op string, args map[string]any) map[string]any { return call(t, s, s.Owner, op, args).Body }
}

// 同一租户另一家店的顾客、单、预约编号带进来查不到：行级安全只按租户隔离，页面上下文要按调用者自己的门店查，不带、也不报错。
func TestPageContextStaysInItsOwnStore(t *testing.T) {
	s := optest.OpenShop(t)
	var asked []ai.Message
	s.SetAIModel(&aitest.Model{Handler: func(_ context.Context, _ int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		asked = messages
		return ai.Message{Role: ai.RoleAssistant, Content: "好的。"}, nil
	}})
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	store, err := dbgen.New(tx).CreateStore(context.Background(), dbgen.CreateStoreParams{TenantID: s.Res.TenantID, Name: "别店"})
	if err != nil {
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	there := s.MustCaller(s.Owner)
	there.StoreID = store.ID
	inOtherStore := func(op string, args map[string]any) map[string]any {
		r := s.HTTP(t, &there, op, args)
		if r.Status != http.StatusOK {
			t.Fatalf("%s in the other store: %d %v", op, r.Status, r.Body)
		}
		return r.Body
	}
	stylist := uuid.MustParse(inOtherStore("create_staff", map[string]any{"name": "别店员工", "number": "006", "role_ids": []uuid.UUID{}})["id"].(string))
	customer, order, appointment := pageFixtures(t, inOtherStore, stylist)
	for _, focus := range []struct{ kind, id string }{{"customer", customer}, {"order", order}, {"appointment", appointment}} {
		words := "本店看别店的" + focus.kind
		send(t, s, s.Owner, words, map[string]any{"context": map[string]any{"kind": focus.kind, "id": focus.id}})
		if page := pageMessage(t, asked, words); strings.Contains(page, focus.id) || strings.Contains(page, "王姐") {
			t.Fatalf("%s from the other store leaked: %q", focus.kind, page)
		}
	}
	// 本店自己的预约照常带上（对照）。
	_, _, mine := pageFixtures(t, asOwner(t, s), s.MustCaller(s.Owner).StaffID)
	send(t, s, s.Owner, "本店看预约", map[string]any{"context": map[string]any{"kind": "appointment", "id": mine}})
	if page := pageMessage(t, asked, "本店看预约"); !strings.Contains(page, "预约编号 "+mine) {
		t.Fatalf("page = %q", page)
	}
}

// 预约权限只到本人的员工（默认的发型师就是）：和 get_appointment 一样，别人的预约不带，自己的照常带上。
func TestPageContextKeepsTheSelfScopeOfAppointments(t *testing.T) {
	s := optest.OpenShop(t)
	var asked []ai.Message
	s.SetAIModel(&aitest.Model{Handler: func(_ context.Context, _ int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		asked = messages
		return ai.Message{Role: ai.RoleAssistant, Content: "好的。"}, nil
	}})
	role := call(t, s, s.Owner, "create_role", map[string]any{"name": "本人预约", "permissions": []any{
		map[string]any{"permission": "booking.manage", "scope": "self"},
	}}).Body
	selfID, token := s.Hire("小陈", "005", "chen", uuid.MustParse(role["id"].(string)))
	customer, _, theirs := pageFixtures(t, asOwner(t, s), s.MustCaller(s.Owner).StaffID)
	cst := time.FixedZone("CST", 8*3600)
	week := time.Now().In(cst).AddDate(0, 0, 8)
	item := call(t, s, s.Owner, "list_items", map[string]any{}).Body["items"].([]any)[0].(map[string]any)["id"]
	mine := call(t, s, s.Owner, "create_appointment", map[string]any{
		"customer_id": customer, "staff_id": selfID, "starts_at": time.Date(week.Year(), week.Month(), week.Day(), 15, 0, 0, 0, cst), "items": []any{map[string]any{"item_id": item}},
	}).Body["id"].(string)
	send(t, s, token, "看别人的预约", map[string]any{"context": map[string]any{"kind": "appointment", "id": theirs}})
	if page := pageMessage(t, asked, "看别人的预约"); strings.Contains(page, theirs) {
		t.Fatalf("another stylist's appointment leaked: %q", page)
	}
	send(t, s, token, "看自己的预约", map[string]any{"context": map[string]any{"kind": "appointment", "id": mine}})
	if page := pageMessage(t, asked, "看自己的预约"); !strings.Contains(page, "预约编号 "+mine) {
		t.Fatalf("page = %q", page)
	}
}

// 姓名超长的顾客只带编号：去标识只认完整的姓名，半截名字换不成代号，会原样发给模型。
func TestPageContextLeavesOutAnOverlongName(t *testing.T) {
	s := optest.OpenShop(t)
	var asked []ai.Message
	s.SetAIModel(&aitest.Model{Handler: func(_ context.Context, _ int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		asked = messages
		return ai.Message{Role: ai.RoleAssistant, Content: "好的。"}, nil
	}})
	name := strings.Repeat("长名字", 14) // 42 个字
	customer := call(t, s, s.Owner, "create_customer", map[string]any{"name": name}).Body["customer"].(map[string]any)["id"].(string)
	send(t, s, s.Owner, "看长名字的顾客", map[string]any{"context": map[string]any{"page": "顾客档案", "kind": "customer", "id": customer}})
	page := pageMessage(t, asked, "看长名字的顾客")
	if !strings.Contains(page, "顾客编号 "+customer) || strings.Contains(page, "长名字") {
		t.Fatalf("page = %q", page)
	}
}
