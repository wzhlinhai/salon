package storeai_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func loadTestRules(t *testing.T, shop *optest.Shop, now time.Time) settings.Rules {
	t.Helper()
	var rules settings.Rules
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		_, rules, err = settings.CurrentRules(context.Background(), q, shop.Res.StoreID, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return rules
}

func assertConversationToolReadOnly(t *testing.T, shop *optest.Shop, now time.Time, inboxID uuid.UUID, enableKnowledge bool, userText string, first, repeat ai.Message) {
	t.Helper()
	rules := loadTestRules(t, shop, now)
	caller := shop.MustCaller(shop.Owner)
	run := func(turns ...ai.Message) int {
		txCalls := 0
		tx := func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
			txCalls++
			return db.InTenant(ctx, shop.Pool, shop.Res.TenantID, fn)
		}
		chat := storeai.NewConversationChat(storeai.ConversationChatDeps{
			Registry: shop.Registry, Model: &scriptedModel{turns: turns}, Now: func() time.Time { return now }, Tx: tx,
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, ConversationID: uuid.New(), InboxID: inboxID, Rules: rules,
			EnableKnowledgeSearch: enableKnowledge,
		})
		if _, err := chat.Ask(context.Background(), caller, nil, []ai.Message{{Role: ai.RoleUser, Content: userText}}); err != nil {
			t.Fatal(err)
		}
		return txCalls
	}
	once := run(first, finalTurn("好"))
	twice := run(first, repeat, finalTurn("好"))
	if twice != once {
		t.Fatalf("重复调用又进了库：一次 %d 次事务，两次 %d 次", once, twice)
	}
}

// 员工对话的构造设了护栏，指纹含计划和记忆说明、记忆工具和计划工具。
func TestNewConversationChatHasGuardAndGuide(t *testing.T) {
	shop := open(t)
	now := time.Now()
	rules := loadTestRules(t, shop, now)
	chat := storeai.NewConversationChat(storeai.ConversationChatDeps{Registry: shop.Registry, Now: func() time.Time { return now }, Rules: rules})
	if !chat.Guarded() {
		t.Fatal("员工对话没有设护栏")
	}
	caller := shop.MustCaller(shop.Owner)
	if chat.PromptFingerprint(caller) == ai.PromptFingerprint("", shop.Registry.ChatTools(caller)) {
		t.Fatal("指纹没有反映计划和记忆说明、额外工具")
	}
}

// 护栏把记忆的读工具当只读：同一个 memory_list 连着调两次，第二次返回上次的结果，不再进库；
// 这条判定（NewConversationChat 的 ReadOnly）改了，第二次就会再进一次库。
func TestConversationChatGuardTreatsMemoryListAsReadOnly(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	assertConversationToolReadOnly(t, shop, now, inbox.ID, false, "看看记忆",
		toolTurn("memory_list", nil),
		ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "again", Name: "memory_list", Arguments: "null"}}})
}

// 护栏同样把 search_knowledge 当只读：相同参数连调两次复用缓存、不再进库；且 EnableKnowledgeSearch 关闭时不改变基础指纹。
func TestConversationChatGuardTreatsSearchKnowledgeAsReadOnly(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	writeMemory(t, shop, inbox.ID, "notes/vip.md", "# 会员折扣\n储值卡满 3000 打 8.5 折")
	assertConversationToolReadOnly(t, shop, now, inbox.ID, true, "查一下会员折扣",
		toolTurn(aimemory.SearchKnowledgeName, map[string]any{"query": "会员折扣"}),
		ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "again", Name: aimemory.SearchKnowledgeName, Arguments: `{"query":"会员折扣"}`}}})
}

// 关掉的约束进员工对话的构造：计划、技能、教做法改提示词和工具集（指纹变），数字打回和打转检测不改请求（指纹不变）；
// 空集合和不设一样。线上从 AI_CONSTRAINTS_OFF 读，评测从 --off 读，都走 ConversationChatDeps.Off。
func TestNewConversationChatOffConstraints(t *testing.T) {
	shop := open(t)
	now := time.Now()
	caller := shop.MustCaller(shop.Owner)
	rules := loadTestRules(t, shop, now)
	fingerprint := func(off ai.ConstraintsOff) string {
		return storeai.NewConversationChat(storeai.ConversationChatDeps{Registry: shop.Registry, Now: func() time.Time { return now }, Rules: rules, Off: off}).PromptFingerprint(caller)
	}
	base := fingerprint(nil)
	if fingerprint(ai.ConstraintsOff{}) != base {
		t.Fatal("空集合应和不设一样")
	}
	changesRequest := map[string]bool{ai.ConstraintPlan: true, ai.ConstraintSkills: true, ai.ConstraintHowTo: true, ai.ConstraintToolTrim: true}
	seen := map[string]string{}
	for _, c := range ai.Constraints() {
		got := fingerprint(ai.ConstraintsOff{c.Name: true})
		if (got != base) != changesRequest[c.Name] {
			t.Errorf("%s：指纹变化 = %v，想要 %v", c.Name, got != base, changesRequest[c.Name])
		}
		if prev, dup := seen[got]; dup && changesRequest[c.Name] {
			t.Errorf("%s 和 %s 关掉后指纹相同", c.Name, prev)
		}
		seen[got] = c.Name
	}
}
