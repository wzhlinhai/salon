package ai_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

type fixedSummaryModel struct {
	reply    string
	requests [][]ai.Message
}

func (m *fixedSummaryModel) Chat(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	m.requests = append(m.requests, append([]ai.Message(nil), messages...))
	return ai.Message{Role: ai.RoleAssistant, Content: m.reply}, nil
}

// trailingTurns 补足超过 KeepRecentMessages（5 条）的尾部对话，确保前面的测试轮次落在被摘要区 older 内。
func trailingTurns() []ai.Message {
	return []ai.Message{
		{Role: ai.RoleUser, Content: "第 1 句跟进"},
		{Role: ai.RoleAssistant, Content: "收到 1"},
		{Role: ai.RoleUser, Content: "第 2 句跟进"},
		{Role: ai.RoleAssistant, Content: "收到 2"},
		{Role: ai.RoleUser, Content: "第 3 句跟进"},
		{Role: ai.RoleAssistant, Content: "收到 3"},
	}
}

func testCompactionRules() map[string]ops.CompactionMeta {
	return map[string]ops.CompactionMeta{
		"open_order":         {Entity: "order"},
		"get_order":          {Entity: "order"},
		"void_order":         {Entity: "order", Invalidates: []string{"order_id", "id"}},
		"merge_orders":       {Entity: "order", MergeKeepKeys: []string{"order_id", "target_order_id", "keep_order_id"}, MergeDropKeys: []string{"merged_order_ids", "source_order_ids", "order_ids"}},
		"reprice_order_item": {Entity: "order", MutatesAmount: []string{"order_id"}},
		"create_appointment": {Entity: "appointment"},
		"cancel_appointment": {Entity: "appointment", Invalidates: []string{"appointment_id", "id"}},
		"create_draft":       {Entity: "draft"},
		"reject_draft":       {Entity: "draft", Invalidates: []string{"draft_id", "id"}},
		"undo_ai_action":     {Entity: "action", Invalidates: []string{"action_id", "id"}},
	}
}

// 即使模型在自然语言摘要里遗漏了关键业务编号和金额，代码级句柄区仍能保真留住当前有效单号/草稿号/金额。
func TestCompactFidelityPreservesActiveHandlesWhenSummaryDropsThem(t *testing.T) {
	orderID := uuid.NewString()
	draftID := uuid.NewString()
	model := &fixedSummaryModel{reply: "## 目标\n帮顾客继续结账\n## 关键上下文\n无"}
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 1, Reserve: 0, KeepRecent: 1}, Model: model, CompactionRules: testCompactionRules()}

	messages := append([]ai.Message{
		{Role: ai.RoleUser, Content: "先帮顾客开一张剪发单"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "open_order", Arguments: `{}`}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","payable":"188.00","business_date":"2026-12-28"}}`, orderID)},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c2", Name: "create_draft", Arguments: `{}`}}},
		{Role: ai.RoleTool, ToolCallID: "c2", Content: fmt.Sprintf(`{"draft":{"id":%q,"status":"pending"}}`, draftID)},
		{Role: ai.RoleAssistant, Content: "已为您起草"},
	}, trailingTurns()...)

	_, compaction, err := c.Force(context.Background(), messages)
	if err != nil || compaction == nil {
		t.Fatalf("Force err=%v compaction=%v", err, compaction)
	}
	if !strings.Contains(compaction.Summary, orderID) || !strings.Contains(compaction.Summary, "188.00") || !strings.Contains(compaction.Summary, draftID) {
		t.Fatalf("summary lost active handles:\n%s", compaction.Summary)
	}
}

// 红线 1：摘要与代码级句柄区必须先去掉顾客姓名、别名和手机号，绝不能借句柄或摘要把 PII 写进长期上下文。
func TestCompactFidelityStripsCustomerNamesAliasesAndPhones(t *testing.T) {
	custID := uuid.NewString()
	orderID := uuid.NewString()
	const (
		secretName  = "王小红"
		secretAlias = "小红姐"
		secretPhone = "13800138888"
		spacedPhone = "139-1234-5678"
	)
	// 故意让模型回复把顾客姓名、别名和手机号吐出来，验证压缩层强制脱敏。
	model := &fixedSummaryModel{
		reply: fmt.Sprintf("## 目标\n为%s（%s，手机 %s / %s）处理单据", secretName, secretAlias, secretPhone, spacedPhone),
	}
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 1, Reserve: 0, KeepRecent: 1}, Model: model, CompactionRules: testCompactionRules()}

	messages := append([]ai.Message{
		{Role: ai.RoleUser, Content: "查一下 " + secretName + " " + secretPhone},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "fill_order", Arguments: fmt.Sprintf(`{"customer":{"text":%q}}`, secretName)}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: fmt.Sprintf(`{"customer":{"id":%q,"name":%q,"aliases":[%q],"phone":%q},"order":{"id":%q,"status":"open","total":"260.00"}}`,
			custID, secretName, secretAlias, secretPhone, orderID)},
		{Role: ai.RoleAssistant, Content: "已查到"},
	}, trailingTurns()...)

	_, compaction, err := c.Force(context.Background(), messages)
	if err != nil || compaction == nil {
		t.Fatalf("Force err=%v compaction=%v", err, compaction)
	}
	for _, forbidden := range []string{secretName, secretAlias, secretPhone, spacedPhone} {
		if strings.Contains(compaction.Summary, forbidden) {
			t.Fatalf("PII %q leaked into summary:\n%s", forbidden, compaction.Summary)
		}
	}
	// 合法 UUID 句柄与金额仍应保留。
	if !strings.Contains(compaction.Summary, orderID) || !strings.Contains(compaction.Summary, custID) || !strings.Contains(compaction.Summary, "260.00") {
		t.Fatalf("expected non-PII handles preserved, got:\n%s", compaction.Summary)
	}
}

// 红线 2：已取消、已撤单、已拒绝、已合并的旧单号和改价前的旧金额绝不能补回摘要（同段内与跨切点均生效）。
func TestCompactFidelityNeverRestoresCanceledMergedOrRepricedOldValues(t *testing.T) {
	voidedOrderID := uuid.NewString()
	readVoidedOrderID := uuid.NewString()
	mergedOutOrderID := uuid.NewString()
	activeOrderID := uuid.NewString()
	canceledApptID := uuid.NewString()
	rejectedDraftID := uuid.NewString()
	undoneActionID := uuid.NewString()

	model := &fixedSummaryModel{reply: "## 目标\n处理单据更新"}
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 1, Reserve: 0, KeepRecent: 1}, Model: model, CompactionRules: testCompactionRules()}

	// 同段内撤单/合并/改价/取消预约/拒绝草稿/撤回直接执行，另含只读查询返回的已撤单记录。
	messages := append([]ai.Message{
		{Role: ai.RoleUser, Content: "开三张单并做预约和草稿"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			{ID: "c1", Name: "open_order", Arguments: `{}`},
			{ID: "c1r", Name: "get_order", Arguments: `{}`},
			{ID: "c2", Name: "open_order", Arguments: `{}`},
			{ID: "c3", Name: "open_order", Arguments: `{}`},
			{ID: "c4", Name: "create_appointment", Arguments: `{}`},
			{ID: "c5", Name: "create_draft", Arguments: `{}`},
			{ID: "c6", Name: "join_rotation", Arguments: `{}`},
		}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","total":"111.00"}}`, voidedOrderID)},
		{Role: ai.RoleTool, ToolCallID: "c1r", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"voided","total":"88.00"}}`, readVoidedOrderID)},
		{Role: ai.RoleTool, ToolCallID: "c2", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","total":"222.00"}}`, mergedOutOrderID)},
		{Role: ai.RoleTool, ToolCallID: "c3", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","total":"333.00"}}`, activeOrderID)},
		{Role: ai.RoleTool, ToolCallID: "c4", Content: fmt.Sprintf(`{"appointment":{"id":%q,"status":"confirmed"}}`, canceledApptID)},
		{Role: ai.RoleTool, ToolCallID: "c5", Content: fmt.Sprintf(`{"draft":{"id":%q,"status":"pending"}}`, rejectedDraftID)},
		{Role: ai.RoleTool, ToolCallID: "c6", Content: fmt.Sprintf(`{"action":{"id":%q,"status":"done"}}`, undoneActionID)},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			{ID: "c7", Name: "void_order", Arguments: fmt.Sprintf(`{"order_id":%q,"reason":"开错了"}`, voidedOrderID)},
			{ID: "c8", Name: "merge_orders", Arguments: fmt.Sprintf(`{"target_order_id":%q,"source_order_ids":[%q]}`, activeOrderID, mergedOutOrderID)},
			{ID: "c9", Name: "reprice_order_item", Arguments: fmt.Sprintf(`{"order_id":%q,"price":"450.00"}`, activeOrderID)},
			{ID: "c10", Name: "cancel_appointment", Arguments: fmt.Sprintf(`{"appointment_id":%q}`, canceledApptID)},
			{ID: "c11", Name: "reject_draft", Arguments: fmt.Sprintf(`{"draft_id":%q}`, rejectedDraftID)},
			{ID: "c12", Name: "undo_ai_action", Arguments: fmt.Sprintf(`{"id":%q}`, undoneActionID)},
		}},
		{Role: ai.RoleTool, ToolCallID: "c7", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"voided"}}`, voidedOrderID)},
		{Role: ai.RoleTool, ToolCallID: "c8", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","total":"333.00"}}`, activeOrderID)},
		{Role: ai.RoleTool, ToolCallID: "c9", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","payable":"450.00"}}`, activeOrderID)},
		{Role: ai.RoleTool, ToolCallID: "c10", Content: fmt.Sprintf(`{"appointment":{"id":%q,"status":"cancelled"}}`, canceledApptID)},
		{Role: ai.RoleTool, ToolCallID: "c11", Content: fmt.Sprintf(`{"draft":{"id":%q,"status":"rejected"}}`, rejectedDraftID)},
		{Role: ai.RoleTool, ToolCallID: "c12", Content: `{"ok":true}`},
		{Role: ai.RoleAssistant, Content: "已全部处理"},
	}, trailingTurns()...)

	_, compaction, err := c.Force(context.Background(), messages)
	if err != nil || compaction == nil {
		t.Fatalf("Force err=%v compaction=%v", err, compaction)
	}
	for _, stale := range []string{voidedOrderID, readVoidedOrderID, mergedOutOrderID, canceledApptID, rejectedDraftID, undoneActionID, "88.00", "111.00", "222.00", "333.00"} {
		if strings.Contains(compaction.Summary, stale) {
			t.Fatalf("stale handle or old amount %q must not be restored into summary:\n%s", stale, compaction.Summary)
		}
	}
	if !strings.Contains(compaction.Summary, activeOrderID) || !strings.Contains(compaction.Summary, "450.00") {
		t.Fatalf("active order %q with updated amount 450.00 missing:\n%s", activeOrderID, compaction.Summary)
	}

	// 跨切点场景：在 older 开的单，在 kept 保留段里被撤单/改价，摘要同样不能回填旧单号与旧金额。
	crossCutVoidID := uuid.NewString()
	crossCutRepriceID := uuid.NewString()
	keptOnlyOrderID := uuid.NewString()
	crossCut := []ai.Message{
		{Role: ai.RoleUser, Content: "先开两张单"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			{ID: "x1", Name: "open_order", Arguments: `{}`},
			{ID: "x2", Name: "open_order", Arguments: `{}`},
		}},
		{Role: ai.RoleTool, ToolCallID: "x1", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","total":"120.00"}}`, crossCutVoidID)},
		{Role: ai.RoleTool, ToolCallID: "x2", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","total":"220.00"}}`, crossCutRepriceID)},
		{Role: ai.RoleAssistant, Content: "开好了"},
		// 以下 5 条落在 kept 保留段中：撤掉第一张、改价第二张、另开第三张。
		{Role: ai.RoleUser, Content: "撤掉第一张，第二张改成 380，再新开一张"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			{ID: "x3", Name: "void_order", Arguments: fmt.Sprintf(`{"order_id":%q}`, crossCutVoidID)},
			{ID: "x4", Name: "reprice_order_item", Arguments: fmt.Sprintf(`{"order_id":%q,"price":"380.00"}`, crossCutRepriceID)},
			{ID: "x5", Name: "open_order", Arguments: `{}`},
		}},
		{Role: ai.RoleTool, ToolCallID: "x3", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"voided"}}`, crossCutVoidID)},
		{Role: ai.RoleTool, ToolCallID: "x4", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","payable":"380.00"}}`, crossCutRepriceID)},
		{Role: ai.RoleTool, ToolCallID: "x5", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","total":"500.00"}}`, keptOnlyOrderID)},
	}
	_, compCross, err := c.Force(context.Background(), crossCut)
	if err != nil || compCross == nil {
		t.Fatalf("cross-cut Force err=%v comp=%v", err, compCross)
	}
	for _, forbidden := range []string{crossCutVoidID, "120.00", "220.00", keptOnlyOrderID} {
		if strings.Contains(compCross.Summary, forbidden) {
			t.Fatalf("cross-cut summary should not contain %q:\n%s", forbidden, compCross.Summary)
		}
	}
	if !strings.Contains(compCross.Summary, crossCutRepriceID) || !strings.Contains(compCross.Summary, "380.00") {
		t.Fatalf("cross-cut summary should retain updated order %q (380.00):\n%s", crossCutRepriceID, compCross.Summary)
	}
}

// 改价工具结果未返回新金额、以及跨轮次压缩时撤单/改价，必须清掉旧金额与旧句柄，绝不把过时旧值硬回填。
func TestCompactFidelityEvictsStaleAmountAndCrossRoundCanceledHandle(t *testing.T) {
	orderID := uuid.NewString()
	order2ID := uuid.NewString()
	model := &fixedSummaryModel{reply: "## 目标\n继续跟进"}
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 1, Reserve: 0, KeepRecent: 1}, Model: model, CompactionRules: testCompactionRules()}

	round1 := append([]ai.Message{
		{Role: ai.RoleUser, Content: "开两张单"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			{ID: "r1a", Name: "open_order", Arguments: `{}`},
			{ID: "r1b", Name: "open_order", Arguments: `{}`},
		}},
		{Role: ai.RoleTool, ToolCallID: "r1a", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","total":"199.00"}}`, orderID)},
		{Role: ai.RoleTool, ToolCallID: "r1b", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","total":"299.00"}}`, order2ID)},
		{Role: ai.RoleAssistant, Content: "已开单"},
	}, trailingTurns()...)
	out1, comp1, err := c.Force(context.Background(), round1)
	if err != nil || comp1 == nil {
		t.Fatalf("round 1 Force err=%v comp=%v", err, comp1)
	}
	if !strings.Contains(comp1.Summary, orderID) || !strings.Contains(comp1.Summary, "199.00") || !strings.Contains(comp1.Summary, "299.00") {
		t.Fatalf("round 1 summary missing initial handles:\n%s", comp1.Summary)
	}

	// 第二轮压缩：orderID 被撤单，order2ID 改价但工具仅回 {"ok":true}（无新金额）；用户话术故意不写"改价"字样，独立验证工具层旧金额清空护栏。
	round2 := append(append([]ai.Message{out1[0]},
		ai.Message{Role: ai.RoleUser, Content: "按刚才说的处理这两张单"},
		ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			{ID: "r2a", Name: "void_order", Arguments: fmt.Sprintf(`{"order_id":%q}`, orderID)},
			{ID: "r2b", Name: "reprice_order_item", Arguments: fmt.Sprintf(`{"order_id":%q,"price":"250.00"}`, order2ID)},
		}},
		ai.Message{Role: ai.RoleTool, ToolCallID: "r2a", Content: `{"ok":true}`},
		ai.Message{Role: ai.RoleTool, ToolCallID: "r2b", Content: `{"ok":true}`},
		ai.Message{Role: ai.RoleAssistant, Content: "处理完成"},
	), trailingTurns()...)
	_, comp2, err := c.Force(context.Background(), round2)
	if err != nil || comp2 == nil {
		t.Fatalf("round 2 Force err=%v comp=%v", err, comp2)
	}
	if strings.Contains(comp2.Summary, orderID) || strings.Contains(comp2.Summary, "199.00") {
		t.Fatalf("round 2 restored cross-round voided order %q:\n%s", orderID, comp2.Summary)
	}
	if strings.Contains(comp2.Summary, "299.00") {
		t.Fatalf("round 2 restored stale pre-reprice amount 299.00:\n%s", comp2.Summary)
	}
	if !strings.Contains(comp2.Summary, order2ID) {
		t.Fatalf("round 2 lost still-active order %q:\n%s", order2ID, comp2.Summary)
	}
}

// 多轮膨胀上限护栏：超过 12 条句柄时只留最近 12 条，防止句柄区随轮次无限增长。
func TestCompactFidelityBoundsHandleCountAcrossManyTurns(t *testing.T) {
	model := &fixedSummaryModel{reply: "## 目标\n批量处理"}
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 1, Reserve: 0, KeepRecent: 1}, Model: model, CompactionRules: testCompactionRules()}

	var ids []string
	messages := []ai.Message{{Role: ai.RoleUser, Content: "批量开单"}}
	for i := range 20 {
		id := uuid.NewString()
		ids = append(ids, id)
		callID := fmt.Sprintf("c%d", i)
		messages = append(messages,
			ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: callID, Name: "open_order", Arguments: `{}`}}},
			ai.Message{Role: ai.RoleTool, ToolCallID: callID, Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","total":"100.00"}}`, id)},
		)
	}
	messages = append(messages, trailingTurns()...)

	_, compaction, err := c.Force(context.Background(), messages)
	if err != nil || compaction == nil {
		t.Fatalf("Force err=%v comp=%v", err, compaction)
	}
	kept := 0
	for _, id := range ids {
		if strings.Contains(compaction.Summary, id) {
			kept++
		}
	}
	if kept != 12 {
		t.Fatalf("kept handles = %d, want capped at 12\n%s", kept, compaction.Summary)
	}
	// 最早的 8 个应被淘汰，最近的 12 个保留。
	for _, oldID := range ids[:8] {
		if strings.Contains(compaction.Summary, oldID) {
			t.Fatalf("oldest handle %q should have been evicted", oldID)
		}
	}
	for _, recentID := range ids[8:] {
		if !strings.Contains(compaction.Summary, recentID) {
			t.Fatalf("recent handle %q should have been retained", recentID)
		}
	}
}

// 假设条件问句与客套话不得误杀仍在进行的活跃单号；明确已取消陈述仍正常淘汰。
func TestCompactFidelityDoesNotKillActiveHandleOnHypotheticalOrPoliteText(t *testing.T) {
	hypotheticalID := uuid.NewString()
	politeID := uuid.NewString()
	canceledID := uuid.NewString()
	model := &fixedSummaryModel{reply: "## 目标\n继续结账"}
	c := &ai.Compactor{Config: ai.CompactConfig{Window: 1, Reserve: 0, KeepRecent: 1}, Model: model, CompactionRules: testCompactionRules()}

	messages := append([]ai.Message{
		{Role: ai.RoleUser, Content: "先开三张单"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{
			{ID: "h1", Name: "open_order", Arguments: `{}`},
			{ID: "h2", Name: "open_order", Arguments: `{}`},
			{ID: "h3", Name: "open_order", Arguments: `{}`},
		}},
		{Role: ai.RoleTool, ToolCallID: "h1", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","payable":"198.00"}}`, hypotheticalID)},
		{Role: ai.RoleTool, ToolCallID: "h2", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","payable":"268.00"}}`, politeID)},
		{Role: ai.RoleTool, ToolCallID: "h3", Content: fmt.Sprintf(`{"order":{"id":%q,"status":"open","payable":"88.00"}}`, canceledID)},
		{Role: ai.RoleUser, Content: fmt.Sprintf("问下如果 %s 取消了会扣手续费吗？", hypotheticalID)},
		{Role: ai.RoleUser, Content: fmt.Sprintf("不用了谢谢，继续按 %s 结账；另外 %s 已取消。", politeID, canceledID)},
		{Role: ai.RoleAssistant, Content: "好的，按原单继续处理"},
	}, trailingTurns()...)

	_, compaction, err := c.Force(context.Background(), messages)
	if err != nil || compaction == nil {
		t.Fatalf("Force err=%v comp=%v", err, compaction)
	}
	if !strings.Contains(compaction.Summary, hypotheticalID) || !strings.Contains(compaction.Summary, "198.00") {
		t.Fatalf("hypothetical question wrongly killed active handle %q:\n%s", hypotheticalID, compaction.Summary)
	}
	if !strings.Contains(compaction.Summary, politeID) || !strings.Contains(compaction.Summary, "268.00") {
		t.Fatalf("polite phrase wrongly killed active handle %q:\n%s", politeID, compaction.Summary)
	}
	if strings.Contains(compaction.Summary, canceledID) || strings.Contains(compaction.Summary, "88.00") {
		t.Fatalf("explicitly canceled handle %q should have been deactivated:\n%s", canceledID, compaction.Summary)
	}
}
