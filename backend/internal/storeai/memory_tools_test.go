package storeai_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

const testPhone = "13812345678"

// memoryPaths 返回一个收件箱现有的记忆文件路径，按路径排序。
func memoryPaths(t *testing.T, shop *optest.Shop, inboxID uuid.UUID) []string {
	t.Helper()
	files, err := listMemory(shop, inboxID)
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.Path)
	}
	return paths
}

// lastToolResults 是模型最后一次被调用时看到的全部工具结果。
func lastToolResults(model *scriptedModel) []string {
	model.mu.Lock()
	defer model.mu.Unlock()
	var out []string
	for _, message := range model.messages[len(model.messages)-1] {
		if message.Role == ai.RoleTool {
			out = append(out, message.Content)
		}
	}
	return out
}

func finishTurn() ai.Message { return toolTurn("finish", map[string]any{"status": "closed"}) }

// runStoreWith 给门店收件箱一个事件，让模型照 turns 依次调用工具，返回收件箱和模型。
func runStoreWith(t *testing.T, shop *optest.Shop, now time.Time, turns ...ai.Message) (dbgen.AiInbox, *scriptedModel) {
	t.Helper()
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+id.String(), id, "{}")
	model := &scriptedModel{turns: turns}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	return storeInbox(t, shop), model
}

func TestAIMemoryToolsOfferedInFixedOrder(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	_, model := runStoreWith(t, shop, now, finishTurn())
	names := model.toolNames(0)
	var memory []string
	for _, name := range names {
		if strings.HasPrefix(name, "memory_") {
			memory = append(memory, name)
		}
	}
	if !sameStrings(memory, []string{"memory_list", "memory_read", "memory_write", "memory_delete"}) {
		t.Fatalf("memory tools = %v in %v", memory, names)
	}
	loop := len(ai.LoopTools) + 1
	if names[len(names)-loop-2] != "finish" || names[len(names)-loop-1] != "delegate" || names[len(names)-loop] != "load_skill" || names[len(names)-2] != "read_tool_result" || names[len(names)-1] != "compact" {
		t.Fatalf("finish must stay last before delegate, load_skill and the loop tools: %v", names)
	}
}

func TestAIMemoryWriteRejectsInstructionsAndIndex(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	store := storeInbox(t, shop)
	writeMemory(t, shop, store.ID, "instructions.md", "人定的规矩")
	_, model := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "instructions.md", "content": "AI 想改规矩"}),
		toolTurn("memory_write", map[string]any{"path": "index.md", "content": "AI 想改索引"}),
		toolTurn("memory_delete", map[string]any{"path": "instructions.md"}),
		finishTurn())
	results := strings.Join(lastToolResults(model), "\n")
	for _, want := range []string{"instructions.md 是人写的，你只能读；要记的做法或纠正写进 notes/ 下的文件", "index.md 由系统自动维护，不能直接写；写 notes/ 或 progress/ 下的文件，索引会自动更新", "只能删除 notes/ 或 progress/ 下的文件；"} {
		if !strings.Contains(results, want) {
			t.Fatalf("tool results lack %q: %s", want, results)
		}
	}
	if got := readMemory(t, shop, store.ID, "instructions.md"); got != "人定的规矩" {
		t.Fatalf("instructions.md = %q", got)
	}
	if got := readMemory(t, shop, store.ID, "index.md"); got != "" {
		t.Fatalf("index.md = %q, the AI must not write it", got)
	}
}

func TestAIMemoryWriteAndDeleteMaintainIndex(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	long := strings.Repeat("长", 80)
	store, _ := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "progress/p1.md", "content": "# 券 A 跟进\n已交办，等小李回答"}),
		toolTurn("memory_write", map[string]any{"path": "notes/a.md", "kind": "practice", "content": "老板爱喝茶\n细节"}),
		toolTurn("memory_write", map[string]any{"path": "notes/b.md", "kind": "practice", "content": long}),
		finishTurn())
	want := "notes/a.md [practice] — 老板爱喝茶\nnotes/b.md [practice] — " + strings.Repeat("长", 60) + "\nprogress/p1.md [progress] — 券 A 跟进\n"
	if got := readMemory(t, shop, store.ID, "index.md"); got != want {
		t.Fatalf("index.md = %q, want %q", got, want)
	}

	later := now.Add(time.Hour)
	_, model := runStoreWith(t, shop, later,
		toolTurn("memory_delete", map[string]any{"path": "progress/p1.md"}),
		toolTurn("memory_list", map[string]any{}),
		finishTurn())
	want = "notes/a.md [practice] — 老板爱喝茶\nnotes/b.md [practice] — " + strings.Repeat("长", 60) + "\n"
	if got := readMemory(t, shop, store.ID, "index.md"); got != want {
		t.Fatalf("index.md after delete = %q, want %q", got, want)
	}
	if got := memoryPaths(t, shop, store.ID); !sameStrings(got, []string{"index.md", "notes/a.md", "notes/b.md"}) {
		t.Fatalf("files = %v", got)
	}
	results := lastToolResults(model)
	if listed := results[len(results)-1]; !strings.Contains(listed, "notes/a.md") || strings.Contains(listed, "progress/p1.md") {
		t.Fatalf("memory_list result = %s", listed)
	}
}

func TestAIMemoryReadReturnsContentAndMissingFile(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	store := storeInbox(t, shop)
	writeMemory(t, shop, store.ID, "reported.md", "已告诉前台券 A")
	_, model := runStoreWith(t, shop, now,
		toolTurn("memory_read", map[string]any{"path": "reported.md"}),
		toolTurn("memory_read", map[string]any{"path": "notes/none.md"}),
		finishTurn())
	results := strings.Join(lastToolResults(model), "\n")
	if !strings.Contains(results, "已告诉前台券 A") || !strings.Contains(results, `"exists":false`) {
		t.Fatalf("tool results = %s", results)
	}
}

func TestAIMemoryWriteRejectsPhoneNumber(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	store, model := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "notes/c.md", "kind": "practice", "content": "顾客电话 " + testPhone}),
		toolTurn("memory_write", map[string]any{"path": "reported.md", "content": "告诉过 138-1234-5678"}),
		finishTurn())
	results := strings.Join(lastToolResults(model), "\n")
	if strings.Count(results, "记忆里不写手机号，存顾客编号") != 2 {
		t.Fatalf("tool results = %s", results)
	}
	if got := memoryPaths(t, shop, store.ID); len(got) != 0 {
		t.Fatalf("files = %v, a rejected write must leave nothing", got)
	}
}

func TestSearchKnowledgeRejectsBadArguments(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	_, model := runStoreWith(t, shop, now,
		toolTurn(aimemory.SearchKnowledgeName, map[string]any{"query": "  "}),
		toolTurn(aimemory.SearchKnowledgeName, map[string]any{"query": "储值卡", "category": "bogus"}),
		toolTurn(aimemory.SearchKnowledgeName, map[string]any{"query": "储值卡", "since_days": -1}),
		finishTurn())
	results := strings.Join(lastToolResults(model), "\n")
	for _, want := range []string{"搜索词不能为空", "category 只能是 all、topic、note、progress、core 或 policy", "since_days 不能为负数"} {
		if !strings.Contains(results, want) {
			t.Fatalf("tool results lack %q: %s", want, results)
		}
	}
}

func TestAIMemoryWriteRejectsTooLargeAndBadPath(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	_, model := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "notes/big.md", "kind": "practice", "content": strings.Repeat("a", aimemory.MaxMemoryFileBytes+1)}),
		toolTurn("memory_write", map[string]any{"path": "../x.md", "content": "x"}),
		finishTurn())
	results := strings.Join(lastToolResults(model), "\n")
	for _, want := range []string{"内容超过 16384 字节", "路径只能是 instructions.md、core.md、index.md、reported.md、notes/<名>.md、progress/<名>.md 或 topics/<名>.md；名字用小写字母、数字、下划线和横线，不超过 64 个字符"} {
		if !strings.Contains(results, want) {
			t.Fatalf("tool results lack %q: %s", want, results)
		}
	}
}

func TestStoreRunMemoryToolsActOnTheStoreInbox(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	owner := staffInbox(t, shop, shop.Res.OwnerID)
	store, _ := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "notes/s.md", "kind": "practice", "content": "门店层面的了解"}),
		finishTurn())
	if got := memoryPaths(t, shop, store.ID); !sameStrings(got, []string{"index.md", "notes/s.md"}) {
		t.Fatalf("store files = %v", got)
	}
	if got := memoryPaths(t, shop, owner.ID); len(got) != 0 {
		t.Fatalf("owner staff inbox files = %v", got)
	}
}

func TestEmployeeRunMemoryToolsActOnTheirOwnInbox(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	staffID, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	other, _ := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staffID, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}})
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("memory_write", map[string]any{"path": "progress/q1.md", "content": "券 A：等员工处理"}),
		toolTurn("finish", map[string]any{"status": "waiting", "waiting_for": "员工处理"}),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if got := memoryPaths(t, shop, staffInbox(t, shop, staffID).ID); !sameStrings(got, []string{"index.md", "progress/q1.md"}) {
		t.Fatalf("employee files = %v", got)
	}
	for name, inbox := range map[string]uuid.UUID{"store": storeInbox(t, shop).ID, "other staff": staffInbox(t, shop, other).ID} {
		if got := memoryPaths(t, shop, inbox); len(got) != 0 {
			t.Fatalf("%s inbox files = %v", name, got)
		}
	}
}

func TestConversationMemoryToolsActOnTheConversationOwnersInbox(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("memory_write", map[string]any{"path": "notes/pref.md", "kind": "practice", "content": "他喜欢先看报表"}),
		finalTurn("记下了"),
	}}
	shop, now, staffID, token := chatShop(t, model)
	other, _ := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	conversationID, _ := mustSend(t, shop, token, "以后先给我看报表", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if got := memoryPaths(t, shop, staffInbox(t, shop, staffID).ID); !sameStrings(got, []string{"index.md", "notes/pref.md"}) {
		t.Fatalf("owner files = %v", got)
	}
	for name, inbox := range map[string]uuid.UUID{
		"store": storeInbox(t, shop).ID, "boss": staffInbox(t, shop, shop.Res.OwnerID).ID, "other staff": staffInbox(t, shop, other).ID,
	} {
		if got := memoryPaths(t, shop, inbox); len(got) != 0 {
			t.Fatalf("%s inbox files = %v", name, got)
		}
	}
	if got := messageSummary(getConversation(t, shop, token, conversationID)); !sameStrings(got, []string{"user:以后先给我看报表", "assistant:记下了"}) {
		t.Fatalf("conversation = %v", got)
	}
}

func TestConversationMemoryToolRejectsInstructions(t *testing.T) {
	model := aitest.NewScript(
		toolTurn("memory_write", map[string]any{"path": "instructions.md", "content": "改规矩"}),
		finalTurn("好"),
	)
	shop, now, staffID, token := chatShop(t, model)
	writeMemory(t, shop, staffInbox(t, shop, staffID).ID, "instructions.md", "我自己交代的")
	mustSend(t, shop, token, "改一下规矩", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	req := model.Request(2).Messages
	if last := req[len(req)-1]; last.Role != ai.RoleTool || !strings.Contains(last.Content, "instructions.md 是人写的，你只能读；要记的做法或纠正写进 notes/ 下的文件") {
		t.Fatalf("tool result = %+v", last)
	}
	if got := readMemory(t, shop, staffInbox(t, shop, staffID).ID, "instructions.md"); got != "我自己交代的" {
		t.Fatalf("instructions.md = %q", got)
	}
}

func TestConversationPromptLoadsTheEmployeesMemory(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	other, _ := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	writeMemory(t, shop, storeInbox(t, shop).ID, "instructions.md", "门店的规矩不该出现")
	writeMemory(t, shop, staffInbox(t, shop, other).ID, "instructions.md", "别人的规矩不该出现")
	mine := staffInbox(t, shop, staffID).ID
	writeMemory(t, shop, mine, "instructions.md", "先问有没有卡")
	writeMemory(t, shop, mine, "core.md", "- 报价抹零到十位（topics/quote.md）")
	writeMemory(t, shop, storeInbox(t, shop).ID, "core.md", "门店的常驻规则不该出现")
	writeMemory(t, shop, mine, "index.md", "notes/a.md — 偏好")
	writeMemory(t, shop, mine, "reported.md", "已提醒过券 A")
	mustSend(t, shop, token, "你好", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	prompt := model.systemPrompt()
	memory := "instructions.md:\n先问有没有卡\n\ncore.md:\n- 报价抹零到十位（topics/quote.md）\n\nindex.md:\nnotes/a.md — 偏好\n\nreported.md:\n已提醒过券 A"
	day, person := strings.Index(prompt, "今天是 "), strings.Index(prompt, "本次提问的员工")
	at := strings.Index(prompt, memory)
	if at < 0 || day < 0 || person < 0 || day >= at || at >= person {
		t.Fatalf("memory must sit between the daily part and the person part: %s", prompt)
	}
	if strings.Contains(prompt, "不该出现") {
		t.Fatalf("prompt leaks another inbox's memory: %s", prompt)
	}
	if !strings.Contains(prompt, "memory_write") || strings.Index(prompt, "memory_write") > day {
		t.Fatalf("the memory guide must be in the fixed part: %s", prompt)
	}
	names := model.toolNames(0)
	names = names[:len(names)-len(ai.LoopTools)-2] // 去掉 load_skill、tool_search（tool-trim）和 LoopTools
	// 员工对话在记忆工具后多给计划清单、按需知识检索、门店升级、门店流程建议和定时任务工具。
	want := []string{"memory_list", "memory_read", "memory_write", "memory_delete", "plan_update", aimemory.SearchKnowledgeName, "escalate_to_store", storeai.ProposeStoreSkillToolName, "my_tasks"}
	if len(names) < len(want) || !sameStrings(names[len(names)-len(want):], want) {
		t.Fatalf("tools = %v", names)
	}
}

func TestRunPromptsCarryTheMemoryGuide(t *testing.T) {
	for _, fixed := range []string{storeai.StoreRunFixedPrompt, storeai.EmployeeRunFixedPrompt} {
		for _, want := range []string{"progress/", "reported.md", "notes/", "只存编号", "不写顾客姓名和手机号", "core.md（夜间整理提升的常驻规则）只读、照着办"} {
			if !strings.Contains(fixed, want) {
				t.Fatalf("fixed prompt lacks %q: %s", want, fixed)
			}
		}
	}
}

func memoryAdmin(t *testing.T, shop *optest.Shop, token, op string, args map[string]any, want int) optest.Result {
	t.Helper()
	return shop.Call(t, token, op, args, want)
}

func TestOwnerSetsStoreInstructionsAndOthersCannot(t *testing.T) {
	shop, _, _, stylist := chatShop(t, nil)
	r := memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "团购单先问有没有卡"}, 200)
	if r.Body["path"] != "instructions.md" || r.Body["content"] != "团购单先问有没有卡" {
		t.Fatalf("set result = %v", r.Body)
	}
	if got := readMemory(t, shop, storeInbox(t, shop).ID, "instructions.md"); got != "团购单先问有没有卡" {
		t.Fatalf("store instructions = %q", got)
	}
	got := memoryAdmin(t, shop, shop.Owner, "get_ai_memory_file", map[string]any{"scope": "store", "path": "instructions.md"}, 200)
	if got.Body["content"] != "团购单先问有没有卡" || got.Body["exists"] != true {
		t.Fatalf("get result = %v", got.Body)
	}
	listed := memoryAdmin(t, shop, shop.Owner, "list_ai_memory", map[string]any{"scope": "store"}, 200)
	if files := listed.Body["files"].([]any); len(files) != 1 || files[0].(map[string]any)["path"] != "instructions.md" {
		t.Fatalf("list result = %v", listed.Body)
	}
	for op, args := range map[string]map[string]any{
		"list_ai_memory":        {"scope": "store"},
		"get_ai_memory_file":    {"scope": "store", "path": "instructions.md"},
		"set_ai_instructions":   {"scope": "store", "content": "店员想改"},
		"delete_ai_memory_file": {"scope": "store", "path": "notes/a.md"},
		"write_ai_memory_note":  {"scope": "store", "path": "notes/a.md", "kind": "practice", "durable": true, "content": "店员想写"},
	} {
		r := memoryAdmin(t, shop, stylist, op, args, 0)
		if r.Status != 403 || !strings.Contains(r.Detail(), ops.ErrForbidden.Error()) {
			t.Fatalf("%s as a stylist: %d %s", op, r.Status, r.Detail())
		}
	}
	if got := readMemory(t, shop, storeInbox(t, shop).ID, "instructions.md"); got != "团购单先问有没有卡" {
		t.Fatalf("a rejected write changed instructions to %q", got)
	}
}

func TestStaffReadsAndWritesOnlyTheirOwnMemory(t *testing.T) {
	shop, _, staffID, stylist := chatShop(t, nil)
	memoryAdmin(t, shop, stylist, "set_ai_instructions", map[string]any{"scope": "me", "content": "我喜欢简短回答"}, 200)
	if got := readMemory(t, shop, staffInbox(t, shop, staffID).ID, "instructions.md"); got != "我喜欢简短回答" {
		t.Fatalf("own instructions = %q", got)
	}
	mine := memoryAdmin(t, shop, stylist, "get_ai_memory_file", map[string]any{"scope": "me", "path": "instructions.md"}, 200)
	if mine.Body["content"] != "我喜欢简短回答" {
		t.Fatalf("own get = %v", mine.Body)
	}
	// 老板读「本人」是老板自己的收件箱，读「门店」是门店的：哪里都读不到员工的。
	for _, scope := range []string{"me", "store"} {
		got := memoryAdmin(t, shop, shop.Owner, "get_ai_memory_file", map[string]any{"scope": scope, "path": "instructions.md"}, 200)
		if got.Body["exists"] != false || got.Body["content"] != "" {
			t.Fatalf("owner reads %s: %v", scope, got.Body)
		}
		listed := memoryAdmin(t, shop, shop.Owner, "list_ai_memory", map[string]any{"scope": scope}, 200)
		if files := listed.Body["files"].([]any); len(files) != 0 {
			t.Fatalf("owner lists %s: %v", scope, listed.Body)
		}
	}
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "me", "content": "老板自己的"}, 200)
	if got := readMemory(t, shop, staffInbox(t, shop, staffID).ID, "instructions.md"); got != "我喜欢简短回答" {
		t.Fatalf("the owner's write reached the employee's memory: %q", got)
	}
}

func TestMemoryOperationsRejectCustomers(t *testing.T) {
	shop := open(t)
	customer := uuid.New()
	caller := &ops.Caller{TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, CustomerID: &customer}
	for op, args := range map[string]map[string]any{
		"list_ai_memory":        {"scope": "me"},
		"get_ai_memory_file":    {"scope": "me", "path": "instructions.md"},
		"set_ai_instructions":   {"scope": "me", "content": "x"},
		"delete_ai_memory_file": {"scope": "me", "path": "notes/a.md"},
		"write_ai_memory_note":  {"scope": "me", "path": "notes/a.md", "kind": "practice", "durable": true, "content": "x"},
	} {
		r := shop.HTTP(t, caller, op, args)
		if r.Status != 403 || !strings.Contains(r.Detail(), ops.ErrForbidden.Error()) {
			t.Fatalf("%s as a customer: %d %s", op, r.Status, r.Detail())
		}
	}
	if got := countRows(t, shop, "SELECT count(*) FROM ai_memory_files"); got != 0 {
		t.Fatalf("memory files = %d", got)
	}
}

func TestMemoryOperationsAreNotOfferedToAI(t *testing.T) {
	shop := open(t)
	caller := shop.MustCaller(shop.Owner)
	for op, args := range map[string]map[string]any{
		"list_ai_memory":        {"scope": "store"},
		"set_ai_instructions":   {"scope": "store", "content": "x"},
		"delete_ai_memory_file": {"scope": "store", "path": "notes/a.md"},
		"write_ai_memory_note":  {"scope": "store", "path": "notes/a.md", "kind": "practice", "durable": true, "content": "x"},
	} {
		if r := shop.AI(t, caller, op, args); r.Status != 404 {
			t.Fatalf("%s through AI: %d", op, r.Status)
		}
	}
}

func TestSetInstructionsRejectsPhoneAndOversize(t *testing.T) {
	shop := open(t)
	r := memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "有事打 " + testPhone}, 409)
	if !strings.Contains(r.Detail(), "记忆里不写手机号，存顾客编号") {
		t.Fatalf("detail = %s", r.Detail())
	}
	r = memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "me", "content": strings.Repeat("a", aimemory.MaxMemoryFileBytes+1)}, 409)
	if !strings.Contains(r.Detail(), "内容超过 16384 字节") {
		t.Fatalf("detail = %s", r.Detail())
	}
	if got := countRows(t, shop, "SELECT count(*) FROM ai_memory_files"); got != 0 {
		t.Fatalf("memory files = %d", got)
	}
}

func TestSetInstructionsEmptyContentDeletesTheFile(t *testing.T) {
	shop := open(t)
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "先问有没有卡"}, 200)
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "  \n"}, 200)
	if got := memoryPaths(t, shop, storeInbox(t, shop).ID); len(got) != 0 {
		t.Fatalf("files = %v", got)
	}
}

func TestDeleteAIMemoryFileRewritesIndexAndKeepsOtherFiles(t *testing.T) {
	shop := open(t)
	store := storeInbox(t, shop)
	now := at("2026-11-27", 10, 0)
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		for path, content := range map[string]string{"notes/a.md": "错的记忆", "notes/b.md": "对的记忆", "instructions.md": "规矩"} {
			if err := aimemory.WriteMemory(context.Background(), q, now, store.ID, path, content, testMeta(path), testChange); err != nil {
				return err
			}
		}
		return aimemory.WriteMemory(context.Background(), q, now, store.ID, "index.md", "notes/a.md [practice] — 错的记忆\nnotes/b.md [practice] — 对的记忆\n", testMeta("index.md"), testChange)
	})
	if err != nil {
		t.Fatal(err)
	}
	r := memoryAdmin(t, shop, shop.Owner, "delete_ai_memory_file", map[string]any{"scope": "store", "path": "notes/a.md"}, 200)
	if r.Body["path"] != "notes/a.md" {
		t.Fatalf("result = %v", r.Body)
	}
	if got := readMemory(t, shop, store.ID, "index.md"); got != "notes/b.md [practice] — 对的记忆\n" {
		t.Fatalf("index.md = %q", got)
	}
	for _, path := range []string{"instructions.md", "index.md", "reported.md", "../x.md"} {
		r := memoryAdmin(t, shop, shop.Owner, "delete_ai_memory_file", map[string]any{"scope": "store", "path": path}, 409)
		if !strings.Contains(r.Detail(), "只能删除 notes/ 或 progress/ 下的文件；") && !strings.Contains(r.Detail(), "路径只能是 instructions.md、core.md、index.md、reported.md、notes/<名>.md、progress/<名>.md 或 topics/<名>.md；名字用小写字母、数字、下划线和横线，不超过 64 个字符") {
			t.Fatalf("%s detail = %s", path, r.Detail())
		}
	}
	if got := memoryPaths(t, shop, store.ID); !sameStrings(got, []string{"index.md", "instructions.md", "notes/b.md"}) {
		t.Fatalf("files = %v", got)
	}
}

func TestMemoryOperationsStayInTheirOwnTenant(t *testing.T) {
	shop := open(t)
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "A 店的规矩"}, 200)
	if _, err := staff.Bootstrap(context.Background(), shop.Pool, staff.BootstrapInput{
		TenantName: "第二家", StoreName: "第二家", OwnerName: "李老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password",
	}); err != nil {
		t.Fatal(err)
	}
	_, otherToken := shop.Login(t, "other", "other-password")
	got := memoryAdmin(t, shop, otherToken, "get_ai_memory_file", map[string]any{"scope": "store", "path": "instructions.md"}, 200)
	if got.Body["exists"] != false || got.Body["content"] != "" {
		t.Fatalf("tenant B reads tenant A's memory: %v", got.Body)
	}
	memoryAdmin(t, shop, otherToken, "set_ai_instructions", map[string]any{"scope": "store", "content": "B 店的规矩"}, 200)
	if got := readMemory(t, shop, storeInbox(t, shop).ID, "instructions.md"); got != "A 店的规矩" {
		t.Fatalf("tenant A instructions = %q", got)
	}
}

const uuidWithPhoneLikeTail = "00000000-0000-4000-8000-a13812345678"

func TestAIMemoryWriteAcceptsCustomerIDsButRejectsPhones(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	store, model := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "notes/id.md", "kind": "practice", "content": "顾客 " + uuidWithPhoneLikeTail + " 喜欢深色"}),
		toolTurn("memory_write", map[string]any{"path": "notes/id2.md", "kind": "practice", "content": "顾客 " + strings.ToUpper(uuidWithPhoneLikeTail) + " 的电话 " + testPhone}),
		finishTurn())
	if got := readMemory(t, shop, store.ID, "notes/id.md"); !strings.Contains(got, uuidWithPhoneLikeTail) {
		t.Fatalf("notes/id.md = %q, a customer id must be accepted", got)
	}
	if got := readMemory(t, shop, store.ID, "notes/id2.md"); got != "" {
		t.Fatalf("notes/id2.md = %q, a real phone next to an id must still be rejected", got)
	}
	if results := strings.Join(lastToolResults(model), "\n"); !strings.Contains(results, "记忆里不写手机号，存顾客编号") {
		t.Fatalf("tool results = %s", results)
	}
}

func TestSetInstructionsAcceptsCustomerIDs(t *testing.T) {
	shop := open(t)
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "顾客 " + uuidWithPhoneLikeTail + " 要先问"}, 200)
	r := memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": uuidWithPhoneLikeTail + " " + testPhone}, 409)
	if !strings.Contains(r.Detail(), "记忆里不写手机号，存顾客编号") {
		t.Fatalf("detail = %s", r.Detail())
	}
}

func TestAIMemoryWriteToReportedDoesNotTouchIndex(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	store, _ := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "notes/a.md", "kind": "practice", "content": "记一条"}),
		finishTurn())
	stamp := func() time.Time {
		file, ok := memoryFile(t, shop, store.ID, "index.md")
		if !ok {
			t.Fatal("index.md missing")
		}
		return file.UpdatedAt
	}
	before := stamp()
	runStoreWith(t, shop, now.Add(time.Hour),
		toolTurn("memory_write", map[string]any{"path": "reported.md", "content": "已告诉小李"}),
		finishTurn())
	if after := stamp(); !after.Equal(before) {
		t.Fatalf("index.md was rewritten by a reported.md write: %v -> %v", before, after)
	}
	if got := readMemory(t, shop, store.ID, "index.md"); strings.Contains(got, "reported.md") {
		t.Fatalf("index.md = %q", got)
	}
}

func TestAIMemoryWriteRequiresAValidKindForNotes(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	store, model := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "notes/a.md", "content": "没给种类"}),
		toolTurn("memory_write", map[string]any{"path": "notes/b.md", "kind": "progress", "content": "种类不对"}),
		toolTurn("memory_write", map[string]any{"path": "notes/c.md", "kind": "whatever", "content": "乱写种类"}),
		finishTurn())
	results := strings.Join(lastToolResults(model), "\n")
	if strings.Count(results, "notes/ 下的文件要给 kind：preference（员工偏好）、correction（员工纠正）或 practice（门店做法）") != 3 {
		t.Fatalf("tool results = %s", results)
	}
	if got := memoryPaths(t, shop, store.ID); len(got) != 0 {
		t.Fatalf("files = %v, a rejected write must leave nothing", got)
	}
}

func TestAIMemoryWriteRecordsKindSourceAndDurable(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	store, _ := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "notes/a.md", "kind": "correction", "content": "纠正"}),
		toolTurn("memory_write", map[string]any{"path": "notes/b.md", "kind": "preference", "durable": false, "content": "偏好"}),
		toolTurn("memory_write", map[string]any{"path": "progress/p.md", "kind": "practice", "durable": true, "content": "进行中"}),
		toolTurn("memory_write", map[string]any{"path": "reported.md", "kind": "practice", "content": "已告知"}),
		finishTurn())
	want := map[string]aimemory.MemoryMeta{
		"notes/a.md":    {Kind: "correction", Source: "chat", Durable: true},
		"notes/b.md":    {Kind: "preference", Source: "chat", Durable: false},
		"progress/p.md": {Kind: "progress", Source: "chat", Durable: false},
		"reported.md":   {Kind: "", Source: "chat", Durable: true},
	}
	files, err := listMemory(shop, store.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if w, ok := want[f.Path]; ok && (f.Kind != w.Kind || f.Source != w.Source || f.Durable != w.Durable) {
			t.Fatalf("%s = kind %q source %q durable %v, want %+v", f.Path, f.Kind, f.Source, f.Durable, w)
		}
	}
	if got := memoryPaths(t, shop, store.ID); len(got) != 5 {
		t.Fatalf("files = %v", got)
	}
}

func TestMemoryWriteToolDescribesKindsAndDurable(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	_, model := runStoreWith(t, shop, now, finishTurn())
	model.mu.Lock()
	defer model.mu.Unlock()
	for _, tool := range model.tools[0] {
		if tool.Name != "memory_write" {
			continue
		}
		for _, want := range []string{"preference 是员工的偏好", "correction 是员工纠正过的做法", "practice 是门店的做法", "durable 默认 true"} {
			if !strings.Contains(tool.Description, want) {
				t.Fatalf("description lacks %q: %s", want, tool.Description)
			}
		}
		props := tool.Parameters["properties"].(map[string]any)
		if props["kind"] == nil || props["durable"] == nil {
			t.Fatalf("parameters = %v", tool.Parameters)
		}
		return
	}
	t.Fatal("memory_write tool not offered")
}

func TestOwnerWritesStoreNoteAndStaffWritesOwnNote(t *testing.T) {
	shop, _, staffID, stylist := chatShop(t, nil)
	r := memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", map[string]any{"scope": "store", "path": "notes/rule.md", "kind": "practice", "durable": true, "content": "# 门店规矩\n团购先问卡"}, 200)
	if r.Body["path"] != "notes/rule.md" || r.Body["kind"] != "practice" || r.Body["source"] != "manual" || r.Body["durable"] != true || r.Body["exists"] != true {
		t.Fatalf("write result = %v", r.Body)
	}
	memoryAdmin(t, shop, stylist, "write_ai_memory_note", map[string]any{"scope": "me", "path": "notes/mine.md", "kind": "preference", "durable": false, "content": "我喜欢简短"}, 200)
	store, mine := storeInbox(t, shop).ID, staffInbox(t, shop, staffID).ID
	if got := readMemory(t, shop, store, "index.md"); got != "notes/rule.md [practice] — 门店规矩\n" {
		t.Fatalf("store index = %q", got)
	}
	if got := readMemory(t, shop, mine, "index.md"); got != "notes/mine.md [preference] — 我喜欢简短\n" {
		t.Fatalf("own index = %q", got)
	}
	file, _ := memoryFile(t, shop, mine, "notes/mine.md")
	if file.Kind != "preference" || file.Source != "manual" || file.Durable {
		t.Fatalf("own note = %+v", file)
	}
	if got := memoryPaths(t, shop, mine); len(got) != 2 {
		t.Fatalf("a store write reached the employee: %v", got)
	}
	got := memoryAdmin(t, shop, stylist, "get_ai_memory_file", map[string]any{"scope": "me", "path": "notes/mine.md"}, 200)
	if got.Body["kind"] != "preference" || got.Body["source"] != "manual" || got.Body["durable"] != false || got.Body["content"] != "我喜欢简短" {
		t.Fatalf("get result = %v", got.Body)
	}
	listed := memoryAdmin(t, shop, stylist, "list_ai_memory", map[string]any{"scope": "me"}, 200)
	for _, item := range listed.Body["files"].([]any) {
		f := item.(map[string]any)
		if f["path"] == "notes/mine.md" && (f["kind"] != "preference" || f["source"] != "manual" || f["durable"] != false) {
			t.Fatalf("list item = %v", f)
		}
	}
	r = memoryAdmin(t, shop, stylist, "write_ai_memory_note", map[string]any{"scope": "me", "path": "notes/mine.md", "kind": "correction", "durable": true, "content": "改了"}, 200)
	if again, _ := memoryFile(t, shop, mine, "notes/mine.md"); again.Kind != "correction" || !again.Durable {
		t.Fatalf("rewritten note = %+v", again)
	}
}

func TestWriteAIMemoryNoteRejectsPathsKindsAndContent(t *testing.T) {
	shop := open(t)
	note := func(path, content string) map[string]any {
		return map[string]any{"scope": "store", "path": path, "kind": "practice", "durable": true, "content": content}
	}
	const notesOnly = "人只能写 notes/ 下的记忆文件；instructions.md 用 set_ai_instructions，其余由系统或 AI 维护"
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"progress":     {note("progress/p.md", "x"), notesOnly},
		"reported":     {note("reported.md", "x"), notesOnly},
		"instructions": {note("instructions.md", "x"), notesOnly},
		"index":        {note("index.md", "x"), notesOnly},
		"bad name":     {note("notes/Bad Name.md", "x"), "路径只能是"},
		"phone":        {note("notes/a.md", "电话 "+testPhone), "记忆里不写手机号，存顾客编号"},
		"oversize":     {note("notes/a.md", strings.Repeat("a", aimemory.MaxMemoryFileBytes+1)), "内容超过 16384 字节"},
	} {
		r := memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", tc.args, 409)
		if !strings.Contains(r.Detail(), tc.want) {
			t.Fatalf("%s: detail = %s, want %q", name, r.Detail(), tc.want)
		}
	}
	bad := note("notes/a.md", "x")
	bad["kind"] = "progress"
	memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", bad, 422)
	if got := countRows(t, shop, "SELECT count(*) FROM ai_memory_files"); got != 0 {
		t.Fatalf("memory files = %d", got)
	}
}

func TestWriteAIMemoryNoteStopsAtTheFileLimit(t *testing.T) {
	shop := open(t)
	store := storeInbox(t, shop)
	for i := range aimemory.MaxMemoryFiles {
		writeMemory(t, shop, store.ID, fmt.Sprintf("notes/n%03d.md", i), "x")
	}
	r := memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", map[string]any{"scope": "store", "path": "notes/over.md", "kind": "practice", "durable": true, "content": "x"}, 409)
	if !strings.Contains(r.Detail(), "记忆文件已有 200 个") {
		t.Fatalf("detail = %s", r.Detail())
	}
}
