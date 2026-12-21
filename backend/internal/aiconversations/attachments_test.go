package aiconversations_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

func seedChoiceMessage(t *testing.T, s *optest.Shop, callID string, candID string) (uuid.UUID, uuid.UUID) {
	t.Helper()
	caller := s.MustCaller(s.Owner)
	now := s.Now()
	card := slotfill.StoredFillCard{
		FillCard: slotfill.FillCard{
			ToolCallID: callID,
			Op:         slotfill.OpFillOrder,
			Fields: []slotfill.FillField{{
				Path:       "customer",
				Text:       "王姐",
				Candidates: []slotfill.FillCandidate{{ID: candID, Label: "王姐"}},
			}},
		},
		Payload: json.RawMessage(`{"customer":{"text":"王姐"}}`),
	}
	cardJSON, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	var convID, msgID uuid.UUID
	if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		conv, err := aiconversations.OpenConversation(context.Background(), q, caller, now, nil, "测试点选")
		if err != nil {
			return err
		}
		convID = conv.ID
		msg, err := aiconversations.AddAssistantMessage(context.Background(), q, caller, conv.ID, uuid.New(), now, ai.Answer{
			Reply:   "请选择顾客",
			Choices: []json.RawMessage{cardJSON},
		})
		if err != nil {
			return err
		}
		msgID = msg.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return convID, msgID
}

func TestSubmitChoiceOneCardOneDraftAndRejectDuplicate(t *testing.T) {
	s := optest.OpenShop(t)
	s.SetNow(settings.Date(time.Now()).Add(12 * time.Hour))
	candID := uuid.New().String()
	_, msgID := seedChoiceMessage(t, s, "call_1", candID)
	draftID := uuid.New()

	// 第一次点选成功：卡片记下 draft_id，消息行的 draft_ids 追加同一编号。
	if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		res, err := aiconversations.SubmitChoice(context.Background(), q, s.Res.StoreID, s.Res.OwnerID, msgID, "call_1", map[string]string{"customer": candID}, func(_ context.Context, _ *slotfill.StoredFillCard) (aiconversations.ChoiceResolution, error) {
			return aiconversations.ChoiceResolution{DraftID: &draftID}, nil
		})
		if err != nil {
			return err
		}
		if res.Card.DraftID == nil || *res.Card.DraftID != draftID {
			t.Fatalf("card draft_id = %v, want %s", res.Card.DraftID, draftID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 验证落库状态：恰好 1 个 draft_id，卡片 draft_id 对齐。
	if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		msg, err := q.LockOwnAIConversationMessage(context.Background(), dbgen.LockOwnAIConversationMessageParams{StoreID: s.Res.StoreID, ID: msgID, StaffID: s.Res.OwnerID})
		if err != nil {
			return err
		}
		if len(msg.DraftIds) != 1 || msg.DraftIds[0] != draftID {
			t.Fatalf("msg.DraftIds = %v, want [%s]", msg.DraftIds, draftID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 第二次点选同一张卡必须被拒绝，不能生成第二张草稿。
	err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		_, err := aiconversations.SubmitChoice(context.Background(), q, s.Res.StoreID, s.Res.OwnerID, msgID, "call_1", map[string]string{"customer": candID}, func(_ context.Context, _ *slotfill.StoredFillCard) (aiconversations.ChoiceResolution, error) {
			other := uuid.New()
			return aiconversations.ChoiceResolution{DraftID: &other}, nil
		})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "这张卡片已经选过、起好草稿了") {
		t.Fatalf("duplicate submit err = %v, want duplicate rejection", err)
	}
}

func TestSubmitChoiceAtomicRollbackOnFailure(t *testing.T) {
	s := optest.OpenShop(t)
	s.SetNow(settings.Date(time.Now()).Add(12 * time.Hour))
	candID := uuid.New().String()
	_, msgID := seedChoiceMessage(t, s, "call_atomic", candID)
	boom := errors.New("resolve failed midway")

	err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		_, err := aiconversations.SubmitChoice(context.Background(), q, s.Res.StoreID, s.Res.OwnerID, msgID, "call_atomic", map[string]string{"customer": candID}, func(_ context.Context, _ *slotfill.StoredFillCard) (aiconversations.ChoiceResolution, error) {
			return aiconversations.ChoiceResolution{}, boom
		})
		return err
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}

	// 失败后卡片和 draft_ids 都必须保持原样（未写草稿编号、未清字段）。
	if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		msg, err := q.LockOwnAIConversationMessage(context.Background(), dbgen.LockOwnAIConversationMessageParams{StoreID: s.Res.StoreID, ID: msgID, StaffID: s.Res.OwnerID})
		if err != nil {
			return err
		}
		if len(msg.DraftIds) != 0 {
			t.Fatalf("draft_ids mutated after failure: %v", msg.DraftIds)
		}
		var cards []slotfill.FillCard
		if err := json.Unmarshal(msg.Choices, &cards); err != nil {
			return err
		}
		if len(cards) != 1 || cards[0].DraftID != nil || len(cards[0].Fields) != 1 {
			t.Fatalf("card mutated after failure: %+v", cards)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReplayConversationAllFiveAttachmentsInOrder(t *testing.T) {
	s := optest.OpenShop(t)
	now := settings.Date(time.Now()).Add(12 * time.Hour)
	s.SetNow(now)
	caller := s.MustCaller(s.Owner)

	// 创建 2 个真实草稿用于验证顺序。
	d1 := createTestDraft(t, s, caller, now, "草稿一")
	d2 := createTestDraft(t, s, caller, now, "草稿二")

	runID := uuid.New()
	var convID, msgID uuid.UUID
	var actionID, analysisID uuid.UUID
	cardJSON, _ := json.Marshal(slotfill.StoredFillCard{
		FillCard: slotfill.FillCard{ToolCallID: "c_choice", Op: slotfill.OpFillOrder, Fields: []slotfill.FillField{{Path: "customer", Text: "王姐", Candidates: []slotfill.FillCandidate{{ID: "1", Label: "王姐"}}}}},
		Payload:  json.RawMessage(`{"customer":{"text":"王姐"}}`),
	})
	if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		conv, err := aiconversations.OpenConversation(context.Background(), q, caller, now, nil, "五种附件回放")
		if err != nil {
			return err
		}
		convID = conv.ID
		msg, err := aiconversations.AddAssistantMessage(context.Background(), q, caller, conv.ID, runID, now, ai.Answer{
			Reply:   "已全部处理",
			Drafts:  []drafts.DraftView{{Draft: *d1}, {Draft: *d2}},
			Choices: []json.RawMessage{cardJSON},
			Cards: []ai.ResultCard{
				{ToolCallID: "rc1", Kind: "report", Op: "daily_report", Params: json.RawMessage(`{}`)},
				{ToolCallID: "rc2", Kind: "customer", Op: "get_customer", Params: json.RawMessage(`{}`)},
			},
		})
		if err != nil {
			return err
		}
		msgID = msg.ID

		// 挂一条直办记录。
		day, err := settings.BusinessDate(context.Background(), q, s.Res.StoreID, now)
		if err != nil {
			return err
		}
		act, err := q.InsertAIDirectAction(context.Background(), dbgen.InsertAIDirectActionParams{
			TenantID: s.Res.TenantID, StoreID: s.Res.StoreID, StaffID: s.Res.OwnerID,
			Operation: "rest_staff", Input: []byte(`{}`), Output: []byte(`{}`),
			InverseOperation: "end_rest", InverseParams: []byte(`{}`), Summary: "小王休息 10 分钟",
			ConversationID: &convID, RunID: &runID, Verdict: []byte(`{"allowed":true}`),
			BusinessDay: pgtype.Date{Time: day, Valid: true}, ExecutedAt: pgtype.Timestamptz{Time: now, Valid: true},
		})
		if err != nil {
			return err
		}
		actionID = act.ID
		if err := aiconversations.AttachDirectActions(context.Background(), q, s.Res.StoreID, convID, runID, msgID); err != nil {
			return err
		}

		// 挂一条数据分析记录。
		an, err := q.InsertAIAnalysis(context.Background(), dbgen.InsertAIAnalysisParams{
			TenantID: s.Res.TenantID, StoreID: s.Res.StoreID,
			ConversationID: convID, RunID: runID, Datasets: []string{"orders"},
			Code: "print(1)", Output: "1", ExitCode: 0, CreatedAt: pgtype.Timestamptz{Time: now, Valid: true},
		})
		if err != nil {
			return err
		}
		analysisID = an
		return aiconversations.AttachAnalyses(context.Background(), q, s.Res.StoreID, convID, runID, msgID)
	}); err != nil {
		t.Fatal(err)
	}

	detail := call(t, s, s.Owner, "get_ai_conversation", map[string]any{"id": convID}).Body
	msgs := detail["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("messages len = %d, want 1", len(msgs))
	}
	m := msgs[0].(map[string]any)

	// 1. Drafts 齐全且按顺序
	gotDrafts := m["drafts"].([]any)
	if len(gotDrafts) != 2 || gotDrafts[0].(map[string]any)["id"] != d1.ID.String() || gotDrafts[1].(map[string]any)["id"] != d2.ID.String() {
		t.Fatalf("drafts mismatch: %+v", gotDrafts)
	}
	// 2. Actions 齐全
	gotActions := m["actions"].([]any)
	if len(gotActions) != 1 || gotActions[0].(map[string]any)["id"] != actionID.String() {
		t.Fatalf("actions mismatch: %+v", gotActions)
	}
	// 3. Choices 齐全
	gotChoices := m["choices"].([]any)
	if len(gotChoices) != 1 || gotChoices[0].(map[string]any)["tool_call_id"] != "c_choice" {
		t.Fatalf("choices mismatch: %+v", gotChoices)
	}
	// 4. Cards 齐全且按顺序
	gotCards := m["cards"].([]any)
	if len(gotCards) != 2 || gotCards[0].(map[string]any)["tool_call_id"] != "rc1" || gotCards[1].(map[string]any)["tool_call_id"] != "rc2" {
		t.Fatalf("cards mismatch: %+v", gotCards)
	}
	// 5. Analyses 齐全
	gotAnalyses := m["analyses"].([]any)
	if len(gotAnalyses) != 1 || gotAnalyses[0].(map[string]any)["id"] != analysisID.String() {
		t.Fatalf("analyses mismatch: %+v", gotAnalyses)
	}
}

func createTestDraft(t *testing.T, s *optest.Shop, caller ops.Caller, now time.Time, summary string) *drafts.Draft {
	t.Helper()
	var d *drafts.Draft
	if err := s.Registry.RunCommitted(context.Background(), caller, now, func(txCtx context.Context, env ops.Env) error {
		var err error
		d, err = drafts.Create(txCtx, s.Registry, env, "create_position", json.RawMessage(`{"name":"`+summary+`"}`), summary, summary)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return d
}
