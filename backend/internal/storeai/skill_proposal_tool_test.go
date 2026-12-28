package storeai_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
	"github.com/wzhlinhai/salon/backend/internal/storeskills"
)

type scriptedChatModel struct {
	turns        []ai.Message
	seenSystems  []string
	seenToolMsgs []ai.Message
	step         int
}

func (m *scriptedChatModel) Chat(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	if len(messages) > 0 && messages[0].Role == ai.RoleSystem {
		m.seenSystems = append(m.seenSystems, messages[0].Content)
	}
	for _, msg := range messages {
		if msg.Role == ai.RoleTool {
			m.seenToolMsgs = append(m.seenToolMsgs, msg)
		}
	}
	out := m.turns[m.step]
	m.step++
	return out, nil
}

func TestConversationStoreSkillProposalAndApprovalActivation(t *testing.T) {
	shop := optest.OpenShop(t)
	ctx := context.Background()
	staffID, staffTok := shop.Hire("阿雅", "006", "aya")
	caller := shop.MustCaller(staffTok)
	inbox := staffInbox(t, shop, staffID)
	tx := func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
		return db.InTenant(ctx, shop.Pool, shop.Res.TenantID, fn)
	}
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, settings.Location)

	// 建一位顾客用于验证 AI 提议工具同样拦截顾客姓名与手机号。
	if r := shop.HTTPWithToken(t, shop.Owner, "create_customer", map[string]any{"name": "周小梅", "phone": "13700137000"}); r.Status != http.StatusOK {
		t.Fatalf("create_customer failed: %d %v", r.Status, r.Body)
	}

	// 第一轮对话：AI 先尝试提交含顾客姓名的建议卡（被拦截），再提交合法建议卡，并立即尝试 load_skill（必须失败，因为尚未经老板批准）。
	m1 := &scriptedChatModel{
		turns: []ai.Message{
			{
				Role: ai.RoleAssistant,
				ToolCalls: []ai.ToolCall{
					{
						ID:        "bad_pii",
						Name:      storeai.ProposeStoreSkillToolName,
						Arguments: `{"slug":"vip_tea_sop","title":"老客茶饮规范","summary":"老客到店茶饮习惯","runs":["chat"],"body":"周小梅爱喝热红茶，其他老客先问冷热。"}`,
					},
					{
						ID:        "good_prop",
						Name:      storeai.ProposeStoreSkillToolName,
						Arguments: `{"slug":"vip_tea_sop","title":"到店茶饮接待规范","summary":"顾客到店先询问冷热饮并登记偏好","runs":["chat","store"],"body":"新老客到店先询问偏好热茶或温水，烫染超两小时主动续杯一次。","source_note":"前台接待复盘"}`,
					},
					{
						ID:        "load_before_approve",
						Name:      ai.LoadSkillName,
						Arguments: `{"name":"vip_tea_sop"}`,
					},
				},
			},
			{Role: ai.RoleAssistant, Content: "已提交到店茶饮接待规范建议卡，等待老板审批后生效。"},
		},
	}
	var approvedBefore []ai.Skill
	if err := tx(ctx, func(q *dbgen.Queries) error {
		var err error
		approvedBefore, err = storeskills.LoadApproved(ctx, q, shop.Res.StoreID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	chat1 := storeai.NewConversationChat(storeai.ConversationChatDeps{
		Registry:             shop.Registry,
		Model:                m1,
		Now:                  func() time.Time { return now },
		Tx:                   tx,
		TenantID:             shop.Res.TenantID,
		StoreID:              shop.Res.StoreID,
		ConversationID:       uuid.New(),
		InboxID:              inbox.ID,
		Rules:                settings.DefaultRules(),
		ExtraSkills:          approvedBefore,
		SkillProposalStaffID: staffID,
	})
	if _, err := chat1.Ask(ctx, caller, nil, []ai.Message{{Role: ai.RoleUser, Content: "把茶饮接待规范沉淀成门店 SOP"}}); err != nil {
		t.Fatalf("chat1.Ask failed: %v", err)
	}
	toolByID := map[string]ai.Message{}
	for _, msg := range m1.seenToolMsgs {
		toolByID[msg.ToolCallID] = msg
	}
	if !strings.Contains(toolByID["bad_pii"].Content, "顾客姓名或别名") {
		t.Fatalf("expected PII rejection in AI tool, got %+v", toolByID["bad_pii"])
	}
	var propResp struct {
		ID     uuid.UUID `json:"id"`
		Status string    `json:"status"`
	}
	if err := json.Unmarshal([]byte(toolByID["good_prop"].Content), &propResp); err != nil {
		t.Fatalf("decode good_prop result: %v (%s)", err, toolByID["good_prop"].Content)
	}
	if propResp.Status != storeskills.StatusPending {
		t.Fatalf("AI proposal status=%q, want pending", propResp.Status)
	}
	if !strings.Contains(toolByID["load_before_approve"].Content, "没有名为 vip_tea_sop 的技能") {
		t.Fatalf("unapproved AI skill must NOT be loadable, got %+v", toolByID["load_before_approve"])
	}

	// 老板批准该建议卡后，下一轮对话加载的生效技能集立即包含 vip_tea_sop，且系统提示与 load_skill 均可见。
	if r := shop.HTTPWithToken(t, shop.Owner, "approve_store_skill", map[string]any{"id": propResp.ID}); r.Status != http.StatusOK {
		t.Fatalf("owner approve failed: %d %v", r.Status, r.Body)
	}
	var approvedAfter []ai.Skill
	if err := tx(ctx, func(q *dbgen.Queries) error {
		var err error
		approvedAfter, err = storeskills.LoadApproved(ctx, q, shop.Res.StoreID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	m2 := &scriptedChatModel{
		turns: []ai.Message{
			{
				Role: ai.RoleAssistant,
				ToolCalls: []ai.ToolCall{
					{ID: "load_after_approve", Name: ai.LoadSkillName, Arguments: `{"name":"vip_tea_sop"}`},
				},
			},
			{Role: ai.RoleAssistant, Content: "按门店茶饮接待规范：到店先问热茶或温水，烫染超两小时主动续杯一次。"},
		},
	}
	chat2 := storeai.NewConversationChat(storeai.ConversationChatDeps{
		Registry:             shop.Registry,
		Model:                m2,
		Now:                  func() time.Time { return now.Add(time.Minute) },
		Tx:                   tx,
		TenantID:             shop.Res.TenantID,
		StoreID:              shop.Res.StoreID,
		ConversationID:       uuid.New(),
		InboxID:              inbox.ID,
		Rules:                settings.DefaultRules(),
		ExtraSkills:          approvedAfter,
		SkillProposalStaffID: staffID,
	})
	if _, err := chat2.Ask(ctx, caller, nil, []ai.Message{{Role: ai.RoleUser, Content: "店里茶饮接待怎么执行"}}); err != nil {
		t.Fatalf("chat2.Ask failed: %v", err)
	}
	if len(m2.seenSystems) == 0 || !strings.Contains(m2.seenSystems[0], "vip_tea_sop") {
		t.Fatalf("approved store skill should appear in system prompt catalog, got %v", m2.seenSystems)
	}
	loaded := false
	for _, msg := range m2.seenToolMsgs {
		if msg.ToolCallID == "load_after_approve" && strings.Contains(msg.Content, "主动续杯一次") {
			loaded = true
		}
	}
	if !loaded {
		t.Fatalf("approved store skill should be loadable via load_skill, got %+v", m2.seenToolMsgs)
	}
}
