package storeai_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// skillStats 以老板身份取技能使用统计；days 为 0 时不传，用默认的 30 个营业日。
func skillStats(t *testing.T, shop *optest.Shop, days int) storeai.AISkillStats {
	t.Helper()
	args := map[string]any{}
	if days > 0 {
		args["days"] = days
	}
	raw, err := json.Marshal(shop.Call(t, shop.Owner, "ai_skill_stats", args, 200).Body)
	if err != nil {
		t.Fatal(err)
	}
	var stats storeai.AISkillStats
	if err := json.Unmarshal(raw, &stats); err != nil {
		t.Fatal(err)
	}
	return stats
}

// skillRow 取统计里某份技能的一行；找不到就是测试失败。
func skillRow(t *testing.T, stats storeai.AISkillStats, name string) storeai.AISkillStat {
	t.Helper()
	for _, row := range stats.Skills {
		if row.Skill == name {
			return row
		}
	}
	t.Fatalf("skill %s missing from %+v", name, stats.Skills)
	return storeai.AISkillStat{}
}

func loadSkillCall(id, name string) ai.ToolCall {
	return ai.ToolCall{ID: id, Name: ai.LoadSkillName, Arguments: `{"name":"` + name + `"}`}
}

// skillMessages 是一次运行的会话消息：assistant 一次发出这些调用，每个调用有一条工具结果；failed 里的调用编号结果标为失败。
func skillMessages(calls []ai.ToolCall, failed ...string) []ai.Message {
	messages := []ai.Message{{Role: ai.RoleUser, Content: "事件"}, {Role: ai.RoleAssistant, ToolCalls: calls}}
	for _, call := range calls {
		messages = append(messages, ai.Message{Role: ai.RoleTool, ToolCallID: call.ID, Content: "正文", Failed: slices.Contains(failed, call.ID)})
	}
	return append(messages, ai.Message{Role: ai.RoleAssistant, Content: "好了"})
}

// draftResult 是起草工具返回的结果：草稿 JSON，第一个字段是 id。
func draftResult(callID string, draftID uuid.UUID) ai.Message {
	return ai.Message{Role: ai.RoleTool, ToolCallID: callID, Content: `{"id":"` + draftID.String() + `","status":"pending"}`}
}

// insertSkillRun 写一次门店运行或员工运行的会话：结束原因、消息和最近更新时间。
func insertSkillRun(t *testing.T, shop *optest.Shop, inboxID uuid.UUID, updatedAt time.Time, endReason string, messages []ai.Message) uuid.UUID {
	t.Helper()
	id := insertRun(t, shop, runRow{inboxID: inboxID, subject: "customer", messages: messages, updatedAt: updatedAt})
	if endReason != "" {
		tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
		dbtest.Exec(t, tx, `UPDATE ai_sessions SET end_reason = $1 WHERE store_id = $2 AND id = $3`, endReason, shop.Res.StoreID, id)
		dbtest.Commit(t, tx)
	}
	return id
}

// insertStatusDraft 写一张处理状态为 status 的草稿，返回编号。
func insertStatusDraft(t *testing.T, shop *optest.Shop, status string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_drafts (id, tenant_id, store_id, initiator, operation, utterance, params, original_params, summary, status, business_date, expires_at, created_at)
		VALUES ($1, $2, $3, $4, 'create_customer', '口述', '{}', '{}', '草稿', $5, '2026-11-27', now(), now())`,
		id, shop.Res.TenantID, shop.Res.StoreID, shop.Res.OwnerID, status)
	dbtest.Commit(t, tx)
	return id
}

func wantOutcomes(t *testing.T, what string, got, want storeai.AISkillOutcomes) {
	t.Helper()
	if got != want {
		t.Fatalf("%s outcomes = %+v, want %+v", what, got, want)
	}
}

// 门店运行和员工运行：每份技能的加载次数、运行数和结局都数对；同一次运行加载两份技能各算一个运行；
// 失败的加载（技能不存在）不算；起草的草稿结局优先于运行失败；没加载技能的运行单独给一行对照；
// 别的门店、时间段外、员工对话的会话不算进来。
func TestSkillStatsCountsRuns(t *testing.T) {
	shop, now, stylistID, _ := chatShop(t, nil)
	store := storeInbox(t, shop).ID
	staff := staffInbox(t, shop, stylistID).ID
	recent := now.Add(-time.Hour)

	// 加载 revisit 两次、groupbuy 一次，草稿已确认：两份技能各一个「草稿被确认」的运行。
	confirmed := insertStatusDraft(t, shop, "confirmed_modified")
	insertSkillRun(t, shop, staff, recent, "natural", append(skillMessages([]ai.ToolCall{
		loadSkillCall("a1", "revisit"), loadSkillCall("a2", "groupbuy"), loadSkillCall("a3", "revisit"),
	}), draftResult("d1", confirmed)))
	// revisit 正常结束；它的结果里夹了别的门店的草稿编号（已被拒绝），不能当成这家店的草稿。
	other := optest.OpenShop(t)
	foreign := insertStatusDraft(t, other, "rejected")
	insertSkillRun(t, shop, store, recent, "natural", append(skillMessages([]ai.ToolCall{loadSkillCall("b1", "revisit")}), draftResult("b2", foreign)))
	// revisit 失败。
	insertSkillRun(t, shop, store, recent, "failed", skillMessages([]ai.ToolCall{loadSkillCall("c1", "revisit")}))
	// payroll_explain 撞期限，但起草的草稿被拒绝：按草稿算。
	rejected := insertStatusDraft(t, shop, "rejected")
	insertSkillRun(t, shop, staff, recent, "deadline", append(skillMessages([]ai.ToolCall{loadSkillCall("d1", "payroll_explain")}), draftResult("e1", rejected)))
	// groupbuy 的草稿一张已确认、一张还待处理：算待处理。
	pending := insertStatusDraft(t, shop, "pending")
	insertSkillRun(t, shop, staff, recent, "wrap_up_time", append(skillMessages([]ai.ToolCall{loadSkillCall("f1", "groupbuy")}), draftResult("f2", confirmed), draftResult("f3", pending)))
	// payroll_explain 的草稿过期。
	expired := insertStatusDraft(t, shop, "expired")
	insertSkillRun(t, shop, staff, recent, "natural", append(skillMessages([]ai.ToolCall{loadSkillCall("g1", "payroll_explain")}), draftResult("g2", expired)))
	// 已删掉的技能名只要成功加载过，也单列一行。
	insertSkillRun(t, shop, store, recent, "natural", skillMessages([]ai.ToolCall{loadSkillCall("h1", "retired_skill")}))
	// 加载失败的调用（结果标为失败）不算加载，这次运行算没加载技能；它的结束原因没记（旧运行）也算正常结束。
	insertSkillRun(t, shop, store, recent, "", skillMessages([]ai.ToolCall{loadSkillCall("i1", "no_such_skill")}, "i1"))
	// 没加载技能：一次失败，一次正常结束。
	insertSkillRun(t, shop, store, recent, "deadline", skillMessages(nil))
	insertSkillRun(t, shop, store, recent, "natural", skillMessages(nil))

	// 不该算进来的：时间段外的、员工对话的会话、别的门店的。
	insertSkillRun(t, shop, store, now.AddDate(0, 0, -40), "natural", skillMessages([]ai.ToolCall{loadSkillCall("o1", "revisit")}))
	insertRun(t, shop, runRow{inboxID: staff, subject: "ai_conversation", messages: skillMessages([]ai.ToolCall{loadSkillCall("o2", "revisit")}), updatedAt: recent})
	insertSkillRun(t, other, storeInbox(t, other).ID, recent, "natural", skillMessages([]ai.ToolCall{loadSkillCall("o3", "revisit")}))

	stats := skillStats(t, shop, 0)
	if stats.To != "2026-11-27" || stats.From != "2026-10-29" || stats.TotalRuns != 10 {
		t.Fatalf("window and total = %s..%s %d runs", stats.From, stats.To, stats.TotalRuns)
	}
	revisit := skillRow(t, stats, "revisit")
	if revisit.Loads != 4 || revisit.Runs != 3 {
		t.Fatalf("revisit = %+v, want 4 loads in 3 runs", revisit)
	}
	wantOutcomes(t, "revisit", revisit.Outcomes, storeai.AISkillOutcomes{Finished: 1, Failed: 1, DraftConfirmed: 1})
	groupbuy := skillRow(t, stats, "groupbuy")
	if groupbuy.Loads != 2 || groupbuy.Runs != 2 {
		t.Fatalf("groupbuy = %+v, want 2 loads in 2 runs", groupbuy)
	}
	wantOutcomes(t, "groupbuy", groupbuy.Outcomes, storeai.AISkillOutcomes{DraftConfirmed: 1, DraftPending: 1})
	payroll := skillRow(t, stats, "payroll_explain")
	if payroll.Loads != 2 || payroll.Runs != 2 {
		t.Fatalf("payroll_explain = %+v, want 2 loads in 2 runs", payroll)
	}
	wantOutcomes(t, "payroll_explain", payroll.Outcomes, storeai.AISkillOutcomes{DraftRejected: 1, DraftExpired: 1})
	retired := skillRow(t, stats, "retired_skill")
	if retired.Loads != 1 || retired.Runs != 1 {
		t.Fatalf("retired_skill = %+v", retired)
	}
	if untouched := skillRow(t, stats, "aftersale"); untouched.Loads != 0 || untouched.Runs != 0 || untouched.Outcomes != (storeai.AISkillOutcomes{}) {
		t.Fatalf("a skill nobody loaded = %+v, want an all-zero row", untouched)
	}
	if stats.NoSkill.Runs != 3 {
		t.Fatalf("no-skill runs = %d, want 3", stats.NoSkill.Runs)
	}
	wantOutcomes(t, "no skill", stats.NoSkill.Outcomes, storeai.AISkillOutcomes{Finished: 2, Failed: 1})
}

// days 限定时间段：只看最近几个营业日。
func TestSkillStatsDaysWindow(t *testing.T) {
	shop, now, _, _ := chatShop(t, nil)
	store := storeInbox(t, shop).ID
	insertSkillRun(t, shop, store, now.Add(-time.Hour), "natural", skillMessages([]ai.ToolCall{loadSkillCall("a", "revisit")}))
	insertSkillRun(t, shop, store, now.AddDate(0, 0, -10), "natural", skillMessages([]ai.ToolCall{loadSkillCall("b", "revisit")}))
	insertSkillRun(t, shop, store, now.AddDate(0, 0, -29), "natural", skillMessages([]ai.ToolCall{loadSkillCall("c", "revisit")}))

	for days, want := range map[int]int64{1: 1, 5: 1, 11: 2, 0: 3, 366: 3} {
		stats := skillStats(t, shop, days)
		if got := skillRow(t, stats, "revisit").Runs; got != want || stats.TotalRuns != want {
			t.Fatalf("days %d: revisit runs %d, total %d, want %d", days, got, stats.TotalRuns, want)
		}
	}
	if stats := skillStats(t, shop, 1); stats.From != "2026-11-27" || stats.To != "2026-11-27" {
		t.Fatalf("one-day window = %s..%s", stats.From, stats.To)
	}
}

// 员工对话：AI 的回答里成功加载的技能存进 ai_skill_loads（失败的加载不存），统计按它算；一条回答一次运行。
func TestSkillStatsCountsChatAnswers(t *testing.T) {
	loadCall := func(id, name string) ai.Message {
		return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{loadSkillCall(id, name)}}
	}
	model := &scriptedModel{turns: []ai.Message{
		loadCall("c1", "order_checkout"), finalTurn("先查再开单"),
		finalTurn("没用技能"),
		loadCall("c2", "aftersale"), loadCall("c3", "schedule"), loadCall("c4", "no_such_skill"), finalTurn("售后"),
	}}
	shop, now, _, token := chatShop(t, model)
	runner := newRunner(shop, model)
	for i, text := range []string{"开单", "你好", "售后"} {
		mustSend(t, shop, token, text, nil)
		runOnce(t, shop, now.Add(time.Duration(i)*time.Minute), runner.Run)
	}
	if model.calls != len(model.turns) {
		t.Fatalf("model calls = %d, want %d", model.calls, len(model.turns))
	}

	stats := skillStats(t, shop, 0)
	if stats.TotalRuns != 3 {
		t.Fatalf("total runs = %d, want 3", stats.TotalRuns)
	}
	if row := skillRow(t, stats, "order_checkout"); row.Loads != 1 || row.Runs != 1 {
		t.Fatalf("order_checkout = %+v", row)
	}
	for _, name := range []string{"aftersale", "schedule"} {
		row := skillRow(t, stats, name)
		if row.Loads != 1 || row.Runs != 1 {
			t.Fatalf("%s = %+v, want 1 load in 1 run", name, row)
		}
		wantOutcomes(t, name, row.Outcomes, storeai.AISkillOutcomes{Finished: 1})
	}
	if stats.NoSkill.Runs != 1 {
		t.Fatalf("no-skill runs = %d, want 1", stats.NoSkill.Runs)
	}
	for _, row := range stats.Skills {
		if row.Skill == "no_such_skill" {
			t.Fatalf("a failed load was counted: %+v", row)
		}
	}
}

// 员工对话回答的结局：草稿按回答里记的草稿编号算，失败说明算失败；时间段外的回答、别的门店的回答不算。
func TestSkillStatsChatOutcomes(t *testing.T) {
	shop, now, _, token := chatShop(t, &scriptedModel{})
	conversationID, _ := mustSend(t, shop, token, "开单", nil)
	conversation := uuid.MustParse(conversationID)
	answer := func(at time.Time, failed bool, drafts []uuid.UUID, skill string) {
		t.Helper()
		id := uuid.New()
		tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
		dbtest.Exec(t, tx, `INSERT INTO ai_conversation_messages (tenant_id, store_id, id, conversation_id, role, content, failed, draft_ids, created_at)
			VALUES ($1, $2, $3, $4, 'assistant', '回答', $5, $6, $7)`, shop.Res.TenantID, shop.Res.StoreID, id, conversation, failed, drafts, at)
		if skill != "" {
			dbtest.Exec(t, tx, `INSERT INTO ai_skill_loads (tenant_id, store_id, message_id, skill, loads) VALUES ($1, $2, $3, $4, 1)`, shop.Res.TenantID, shop.Res.StoreID, id, skill)
		}
		dbtest.Commit(t, tx)
	}
	confirmed, pending, rejected := insertStatusDraft(t, shop, "confirmed"), insertStatusDraft(t, shop, "pending"), insertStatusDraft(t, shop, "rejected")
	recent := now.Add(-time.Hour)
	answer(recent, false, []uuid.UUID{confirmed}, "order_checkout")
	answer(recent, false, []uuid.UUID{confirmed, pending}, "order_checkout")
	answer(recent, false, []uuid.UUID{rejected}, "order_checkout")
	answer(recent, true, []uuid.UUID{}, "")
	answer(now.AddDate(0, 0, -40), false, []uuid.UUID{confirmed}, "order_checkout")

	stats := skillStats(t, shop, 0)
	row := skillRow(t, stats, "order_checkout")
	if row.Loads != 3 || row.Runs != 3 {
		t.Fatalf("order_checkout = %+v, want 3 loads in 3 runs", row)
	}
	wantOutcomes(t, "order_checkout", row.Outcomes, storeai.AISkillOutcomes{DraftConfirmed: 1, DraftPending: 1, DraftRejected: 1})
	if stats.NoSkill.Runs != 1 {
		t.Fatalf("no-skill runs = %d, want 1", stats.NoSkill.Runs)
	}
	wantOutcomes(t, "no skill", stats.NoSkill.Outcomes, storeai.AISkillOutcomes{Failed: 1})

	// 别的门店的回答、草稿不算进来：换一家店，统计是空的。
	if empty := skillStats(t, optest.OpenShop(t), 0); empty.TotalRuns != 0 || skillRow(t, empty, "order_checkout").Runs != 0 {
		t.Fatalf("another store's stats = %+v", empty)
	}
}

// 只有老板能看；统计不向 AI 开放。
func TestSkillStatsOwnerOnly(t *testing.T) {
	shop, _, _, stylist := chatShop(t, nil)
	if r := shop.Call(t, stylist, "ai_skill_stats", map[string]any{}, 0); r.Status != 403 || !strings.Contains(r.Detail(), ops.ErrForbidden.Error()) {
		t.Fatalf("stylist: %d %s", r.Status, r.Detail())
	}
	for _, tool := range shop.Registry.ChatTools(shop.MustCaller(shop.Owner)) {
		if tool.Name == "ai_skill_stats" {
			t.Fatal("ai_skill_stats must not be offered to the AI")
		}
	}
}

// skillLoadMessages 以 salon_app 身份、本店租户的上下文，列出 ai_skill_loads 里还在的回答编号。
func skillLoadMessages(t *testing.T, shop *optest.Shop, tenantID uuid.UUID) []uuid.UUID {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, tenantID)
	rows, err := tx.Query(context.Background(), `SELECT message_id FROM ai_skill_loads ORDER BY skill`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

// 加载记录随回答一起删：应用角色对 ai_skill_loads 只有查和插，撤回（裁剪消息）和删整个会话都靠外键级联带走它们。
func TestSkillLoadsGoWithTheirMessages(t *testing.T) {
	loadCall := func(id, name string) ai.Message {
		return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{loadSkillCall(id, name)}}
	}
	model := &scriptedModel{turns: []ai.Message{
		loadCall("c1", "order_checkout"), finalTurn("一"),
		loadCall("c2", "aftersale"), finalTurn("二"),
	}}
	shop, now, _, token := chatShop(t, model)
	runner := newRunner(shop, model)
	conversationID, firstMessage := mustSend(t, shop, token, "开单", nil)
	runOnce(t, shop, now, runner.Run)
	_, secondMessage := mustSend(t, shop, token, "售后", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now.Add(time.Minute), runner.Run)
	if got := skillLoadMessages(t, shop, shop.Res.TenantID); len(got) != 2 {
		t.Fatalf("loads before rewind = %d, want 2", len(got))
	}

	// 从第二句撤回：只裁掉第二条回答，它的加载记录跟着没了，第一条的还在。
	shop.Call(t, token, "rewind_ai_conversation", map[string]any{"id": conversationID, "message_id": secondMessage}, 200)
	if got := skillLoadMessages(t, shop, shop.Res.TenantID); len(got) != 1 {
		t.Fatalf("loads after trimming the second answer = %d, want 1", len(got))
	}
	// 从第一句撤回：会话一条消息不剩，连会话一起删，剩下的加载记录也跟着没了。
	shop.Call(t, token, "rewind_ai_conversation", map[string]any{"id": conversationID, "message_id": firstMessage}, 200)
	if got := skillLoadMessages(t, shop, shop.Res.TenantID); len(got) != 0 {
		t.Fatalf("loads after deleting the conversation = %d, want 0", len(got))
	}
}

// 别家门店、别的租户的加载记录看不见也写不进：按门店查别家门店的回答编号得到空，应用角色在本租户上下文里写另一租户的行被行级安全拒绝。
func TestSkillLoadsStayInTheirOwnStoreAndTenant(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{loadSkillCall("c1", "order_checkout")}}, finalTurn("本店"),
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{loadSkillCall("c2", "aftersale")}}, finalTurn("别家"),
	}}
	shop, now, _, token := chatShop(t, model)
	runner := newRunner(shop, model)
	mustSend(t, shop, token, "开单", nil)
	runOnce(t, shop, now, runner.Run)
	mine := skillLoadMessages(t, shop, shop.Res.TenantID)
	if len(mine) != 1 {
		t.Fatalf("own loads = %d, want 1", len(mine))
	}

	other, err := staff.Bootstrap(context.Background(), shop.Pool, staff.BootstrapInput{
		TenantName: "另租户", StoreName: "另店", OwnerName: "别老板", OwnerNumber: "001", OwnerAccount: "other-boss", OwnerPassword: "other-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, otherToken := shop.Login(t, "other-boss", "other-password")
	mustSend(t, shop, otherToken, "售后", nil)
	runOnce(t, shop, now.Add(time.Minute), runner.Run)
	theirs := skillLoadMessages(t, shop, other.TenantID)
	if len(theirs) != 1 || theirs[0] == mine[0] {
		t.Fatalf("other tenant's loads = %v, mine = %v", theirs, mine)
	}

	// 同租户里换一个门店编号查本店的回答：查询按门店过滤，得到空。
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	q := dbgen.New(tx)
	if rows, err := q.ListAISkillLoadsByMessages(context.Background(), dbgen.ListAISkillLoadsByMessagesParams{StoreID: uuid.New(), MessageIds: mine}); err != nil || len(rows) != 0 {
		t.Fatalf("loads under another store id = %v, %v", rows, err)
	}
	if rows, err := q.ListAISkillLoadsByMessages(context.Background(), dbgen.ListAISkillLoadsByMessagesParams{StoreID: shop.Res.StoreID, MessageIds: mine}); err != nil || len(rows) != 1 {
		t.Fatalf("loads under own store id = %v, %v", rows, err)
	}
	// 本租户上下文看不到另一租户的行，也写不进另一租户的行。
	if rows, err := q.ListAISkillLoadsByMessages(context.Background(), dbgen.ListAISkillLoadsByMessagesParams{StoreID: other.StoreID, MessageIds: theirs}); err != nil || len(rows) != 0 {
		t.Fatalf("other tenant's loads visible: %v, %v", rows, err)
	}
	_, err = tx.Exec(context.Background(), `INSERT INTO ai_skill_loads (tenant_id, store_id, message_id, skill, loads) VALUES ($1, $2, $3, 'schedule', 1)`, other.TenantID, other.StoreID, theirs[0])
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("cross-tenant insert error = %v, want 42501", err)
	}
}
