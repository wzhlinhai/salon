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
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 员工对话的构造设了护栏，指纹含计划和记忆说明、记忆工具和计划工具。
func TestNewConversationChatHasGuardAndGuide(t *testing.T) {
	shop := optest.OpenShop(t)
	now := time.Now()
	var rules settings.Rules
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		_, rules, err = settings.CurrentRules(context.Background(), q, shop.Res.StoreID, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	chat := storeai.NewConversationChat(storeai.ConversationChatDeps{Registry: shop.Registry, Now: func() time.Time { return now }, Rules: rules})
	if !chat.Guarded() {
		t.Fatal("员工对话没有设护栏")
	}
	caller, ok := shop.CallerFor(t, shop.Owner)
	if !ok {
		t.Fatal("no owner caller")
	}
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
	var rules settings.Rules
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		_, rules, err = settings.CurrentRules(context.Background(), q, shop.Res.StoreID, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	run := func(turns ...ai.Message) int {
		txCalls := 0
		tx := func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
			txCalls++
			return db.InTenant(ctx, shop.Pool, shop.Res.TenantID, fn)
		}
		chat := storeai.NewConversationChat(storeai.ConversationChatDeps{
			Registry: shop.Registry, Model: &scriptedModel{turns: turns}, Now: func() time.Time { return now }, Tx: tx,
			TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, ConversationID: uuid.New(), InboxID: inbox.ID, Rules: rules,
		})
		caller, ok := shop.CallerFor(t, shop.Owner)
		if !ok {
			t.Fatal("no owner caller")
		}
		if _, err := chat.Ask(context.Background(), caller, nil, []ai.Message{{Role: ai.RoleUser, Content: "看看记忆"}}); err != nil {
			t.Fatal(err)
		}
		return txCalls
	}
	once := run(toolTurn("memory_list", nil), finalTurn("好"))
	twice := run(toolTurn("memory_list", nil), ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "again", Name: "memory_list", Arguments: "null"}}}, finalTurn("好"))
	if twice != once {
		t.Fatalf("重复的 memory_list 又进了库：一次 %d 次事务，两次 %d 次", once, twice)
	}
}
