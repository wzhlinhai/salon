package eval

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 评测对话和线上员工对话用同一个构造函数：评测组出的对话有护栏，指纹等于线上构造出的对话的指纹（同角色、同工具集）
// 并含扩展的固定说明（计划和记忆说明）和额外工具，评测报告的 PromptHash 也是它；只改一边就会红。
func TestEvalConversationChatMatchesOnline(t *testing.T) {
	suite := mustSuite(t)
	one := &Suite{Hash: suite.Hash, Cases: suite.Cases[:1]}
	factory := func(c Case, f *Fixture) ai.Model { return NewOracle(c, f) }
	report, err := Run(context.Background(), t, one, RunConfig{ModelName: "oracle", BaseURLHost: "offline"}, factory)
	if err != nil {
		t.Fatal(err)
	}
	f := Seed(t)
	c := one.Cases[0]
	caller := f.Callers[c.Role]
	evalChat, err := conversationChat(context.Background(), f, caller, c, idleModel{}, RunConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var rules settings.Rules
	if err := db.InTenant(context.Background(), f.Shop.Pool, caller.TenantID, func(q *dbgen.Queries) error {
		var err error
		_, rules, err = settings.CurrentRules(context.Background(), q, caller.StoreID, fixtureNow)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// 线上一侧：和 runConversation 一样的依赖形状（别的模型和记录器、没有真实收件箱）。
	online := storeai.NewConversationChat(storeai.ConversationChatDeps{
		Registry: f.Shop.Registry, Model: idleModel{},
		Now: func() time.Time { return fixtureNow }, ConversationID: uuid.New(), InboxID: uuid.New(), RunID: "run", Rules: rules,
		Record: func(context.Context, ai.ModelCall) {},
		// 线上配了执行器（ANALYSIS_SOCKET）时有 analyze_data；评测按「配了」算。
		Analysis: analysisStub{},
		// 线上门店连了美团和点评时有浏览工具；评测按「连了」算。
		Tx: noTx, Browse: browseStub{}, BrowseConnected: browseConnected,
	})
	if !evalChat.Guarded() || !online.Guarded() {
		t.Fatalf("护栏：评测 %v，线上 %v，都应有", evalChat.Guarded(), online.Guarded())
	}
	want := online.PromptFingerprint(caller)
	if got := evalChat.PromptFingerprint(caller); got != want {
		t.Fatalf("评测对话指纹 %s 不等于线上构造的指纹 %s", got, want)
	}
	if got := report.Cases[0].PromptHash; got != want {
		t.Fatalf("评测报告指纹 %s 不等于线上构造的指纹 %s", got, want)
	}
	if got := promptFingerprint(f, c.Role); got != want {
		t.Fatalf("录像用的指纹 %s 不等于线上构造的指纹 %s", got, want)
	}
	if plain := ai.PromptFingerprint("", f.Shop.Registry.ChatTools(caller)); plain == want {
		t.Fatal("指纹没有反映扩展的固定说明和额外工具")
	}
}

// idleModel 是只用来组对话、比指纹的假模型：这个测试不发问题，不会真调用它。
type idleModel struct{}

func (idleModel) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	return ai.Message{Role: ai.RoleAssistant, Content: "好"}, nil
}
