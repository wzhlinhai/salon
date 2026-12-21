package aiconversations

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

// MessageAttachments 是一条回答带的五种附件：草稿、直办记录、点选卡、结果卡、数据分析。
type MessageAttachments struct {
	Drafts   []drafts.DraftView
	Actions  []aidirect.ActionView
	Choices  []slotfill.FillCard
	Cards    []ai.ResultCard
	Analyses []ConversationAnalysis
}

// ChoiceResolution 是点选回写回调返回的结局：要么成了草稿（DraftID 非空），要么换了一张继续选的卡（NextCard 非空），要么只剩问话（Ask）。
type ChoiceResolution struct {
	DraftID  *uuid.UUID
	NextCard *slotfill.StoredFillCard
	Ask      string
}

// SubmitChoiceResult 是一次点选回写的结果：包含更新后的公共卡片与所属会话编号（供遥测使用）。
type SubmitChoiceResult struct {
	ConversationID uuid.UUID
	Card           slotfill.FillCard
}

// AttachChoices 把一条回答的点选卡片和草稿编号同事务写回消息行。
// 整个后端只有本文件调用 SetAIConversationMessageChoices。
func AttachChoices(ctx context.Context, q *dbgen.Queries, storeID, messageID uuid.UUID, draftIDs []uuid.UUID, choices []json.RawMessage) ([]byte, error) {
	raw, err := json.Marshal(choices)
	if err != nil {
		return nil, err
	}
	if err := q.SetAIConversationMessageChoices(ctx, dbgen.SetAIConversationMessageChoicesParams{
		Choices: raw, DraftIds: draftIDs, StoreID: storeID, ID: messageID,
	}); err != nil {
		return nil, err
	}
	return raw, nil
}

// AttachDirectActions 把本轮（runID）直接执行的记录挂到存库的回答上。
func AttachDirectActions(ctx context.Context, q *dbgen.Queries, storeID, conversationID, runID, messageID uuid.UUID) error {
	return aidirect.AttachToMessage(ctx, q, storeID, conversationID, runID, messageID)
}

// SubmitChoice 在同一事务里锁住本人消息行，校验「一卡一草稿」，应用选择并调用 resolve；
// 成功后把更新后的卡片和草稿编号（若起草）原子写回消息行。resolve 或写回任一步失败都会由外层事务整批回滚。
func SubmitChoice(
	ctx context.Context,
	q *dbgen.Queries,
	storeID, staffID, messageID uuid.UUID,
	toolCallID string,
	selections map[string]string,
	resolve func(ctx context.Context, card *slotfill.StoredFillCard) (ChoiceResolution, error),
) (SubmitChoiceResult, error) {
	msg, err := q.LockOwnAIConversationMessage(ctx, dbgen.LockOwnAIConversationMessageParams{
		StoreID: storeID, ID: messageID, StaffID: staffID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return SubmitChoiceResult{}, ops.ErrNotFound
	}
	if err != nil {
		return SubmitChoiceResult{}, err
	}
	// 保留同一条回答里其他卡片的原格式。
	var cards []json.RawMessage
	if err := json.Unmarshal(msg.Choices, &cards); err != nil {
		return SubmitChoiceResult{}, err
	}
	for i, raw := range cards {
		card, err := slotfill.DecodeCard(raw)
		if err != nil {
			return SubmitChoiceResult{}, err
		}
		if card.ToolCallID != toolCallID {
			continue
		}
		if card.DraftID != nil {
			return SubmitChoiceResult{}, ops.Rule("这张卡片已经选过、起好草稿了")
		}
		if selections == nil || !card.ApplySelections(selections) {
			return SubmitChoiceResult{}, ops.Rule("请按卡片上的选项逐项选择，每项选一个")
		}
		res, err := resolve(ctx, &card)
		if err != nil {
			return SubmitChoiceResult{}, err
		}
		card.Ask = res.Ask
		card.Fields = []slotfill.FillField{}
		draftIDs := msg.DraftIds
		switch {
		case res.DraftID != nil:
			id := *res.DraftID
			card.DraftID = &id
			draftIDs = append(draftIDs, id)
		case res.NextCard != nil:
			card = *res.NextCard
			card.ToolCallID = toolCallID
		}
		cards[i], err = json.Marshal(card)
		if err != nil {
			return SubmitChoiceResult{}, err
		}
		if _, err := AttachChoices(ctx, q, storeID, msg.ID, draftIDs, cards); err != nil {
			return SubmitChoiceResult{}, err
		}
		return SubmitChoiceResult{
			ConversationID: msg.ConversationID,
			Card:           card.FillCard,
		}, nil
	}
	return SubmitChoiceResult{}, ops.Rule("这条回答里没有这张点选卡片")
}

// loadConversationAttachments 按批读取会话里全部消息的五种附件，返回与 rows 一一对应的切片。
func loadConversationAttachments(
	ctx context.Context,
	q *dbgen.Queries,
	registry *ops.Registry,
	env ops.Env,
	conversationID uuid.UUID,
	rows []dbgen.AiConversationMessage,
	pending bool,
) ([]MessageAttachments, error) {
	ids := []uuid.UUID{}
	seen := map[uuid.UUID]bool{}
	for _, m := range rows {
		for _, id := range m.DraftIds {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	views, err := drafts.ViewsByIDs(ctx, registry, env, ids)
	if err != nil {
		return nil, err
	}
	images, err := q.ListAIAnalysisImages(ctx, dbgen.ListAIAnalysisImagesParams{StoreID: env.Caller.StoreID, ConversationID: conversationID})
	if err != nil {
		return nil, err
	}
	analyses, err := q.ListAIAnalyses(ctx, dbgen.ListAIAnalysesParams{StoreID: env.Caller.StoreID, ConversationID: conversationID})
	if err != nil {
		return nil, err
	}
	actionRows, err := q.ListAIDirectActionsByConversation(ctx, dbgen.ListAIDirectActionsByConversationParams{StoreID: env.Caller.StoreID, ConversationID: &conversationID})
	if err != nil {
		return nil, err
	}
	actionViews, err := aidirect.Views(ctx, q, registry, env.Caller, env.Now, actionRows)
	if err != nil {
		return nil, err
	}
	actionsOf := actionsByMessage(rows, actionRows, actionViews, pending)
	imagesOf := map[uuid.UUID][]ConversationImage{}
	for _, image := range images {
		if image.AnalysisID != nil { // 没有分析记录的旧图只能用读图接口取
			imagesOf[*image.AnalysisID] = append(imagesOf[*image.AnalysisID], ConversationImage{ID: image.ID, Title: image.Title, CreatedAt: image.CreatedAt.Time})
		}
	}
	byMessage := map[uuid.UUID][]ConversationAnalysis{}
	for _, a := range analyses {
		if a.MessageID == nil {
			continue
		}
		item := ConversationAnalysis{
			ID: a.ID, Datasets: a.Datasets, Code: a.Code, Output: a.Output, ExitCode: int(a.ExitCode),
			TimedOut: a.TimedOut, Truncated: a.Truncated, CreatedAt: a.CreatedAt.Time, Images: imagesOf[a.ID],
		}
		if item.Images == nil {
			item.Images = []ConversationImage{}
		}
		byMessage[*a.MessageID] = append(byMessage[*a.MessageID], item)
	}
	out := make([]MessageAttachments, len(rows))
	for i, m := range rows {
		att := MessageAttachments{
			Drafts:   []drafts.DraftView{},
			Actions:  actionsOf[m.ID],
			Choices:  []slotfill.FillCard{},
			Cards:    []ai.ResultCard{},
			Analyses: byMessage[m.ID],
		}
		if att.Actions == nil {
			att.Actions = []aidirect.ActionView{}
		}
		if att.Analyses == nil {
			att.Analyses = []ConversationAnalysis{}
		}
		if len(m.Choices) > 0 {
			if err := json.Unmarshal(m.Choices, &att.Choices); err != nil {
				return nil, err
			}
		}
		if len(m.Cards) > 0 {
			if err := json.Unmarshal(m.Cards, &att.Cards); err != nil {
				return nil, err
			}
		}
		for _, id := range m.DraftIds {
			if view, ok := views[id]; ok {
				att.Drafts = append(att.Drafts, view)
			}
		}
		out[i] = att
	}
	return out, nil
}

// actionsByMessage 把直接执行的记录按回答分组。记录没有挂上回答（那一轮失败了、回答没存下来，或挂的回答已被回退删掉）时，
// 数据照样改了，员工需要撤回入口：挂到最后一条 assistant 消息上，没有 assistant 消息就挂最后一条消息。
// 这一轮还在跑时记录是刚办的、回答还没存，先不挂：流里已经推给前端了。
func actionsByMessage(messages []dbgen.AiConversationMessage, rows []dbgen.AiDirectAction, views []aidirect.ActionView, pending bool) map[uuid.UUID][]aidirect.ActionView {
	out := map[uuid.UUID][]aidirect.ActionView{}
	if len(messages) == 0 {
		return out
	}
	known := make(map[uuid.UUID]bool, len(messages))
	host := messages[len(messages)-1].ID
	for _, m := range messages {
		known[m.ID] = true
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == ai.RoleAssistant {
			host = messages[i].ID
			break
		}
	}
	for i, row := range rows {
		switch {
		case row.MessageID != nil && known[*row.MessageID]:
			out[*row.MessageID] = append(out[*row.MessageID], views[i])
		case !pending:
			out[host] = append(out[host], views[i])
		}
	}
	return out
}

// selectedSlotsContext 从助手消息的点选卡片里提取已选定但尚未起草（缺项/冲突）的去标识编号，绝不带顾客姓名或手机号。
func selectedSlotsContext(raw []byte) string {
	var cards []json.RawMessage
	if json.Unmarshal(raw, &cards) != nil {
		return ""
	}
	var parts []string
	for _, raw := range cards {
		c, err := slotfill.DecodeCard(raw)
		if err != nil || c.DraftID != nil || c.Ask == "" {
			continue
		}
		ids := c.SelectedIDs()
		if len(ids) == 0 {
			continue
		}
		encoded, err := json.Marshal(struct {
			Op  string            `json:"op"`
			IDs map[string]string `json:"ids"`
		}{Op: c.Op, IDs: ids})
		if err == nil {
			parts = append(parts, string(encoded))
		}
	}
	return strings.Join(parts, "；")
}
