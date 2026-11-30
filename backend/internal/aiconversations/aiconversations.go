// Package aiconversations 保存员工本人的 AI 对话历史会话，并提供列表、查看、归档和撤回。
package aiconversations

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

const (
	// MaxContentRunes 是一条消息最多的字符数。
	MaxContentRunes = 4000
	// MaxQueryRunes 是列表搜索内容最多的字符数。
	MaxQueryRunes = 50
	// maxTitleRunes 是自动生成的会话标题最多的字符数。
	maxTitleRunes = 30
	// RoleEvent 是对话表里系统转来的草稿处理结果（员工和 AI 之外的第三方说明）；历史里按 EventPrefix 交给模型。
	RoleEvent = "event"
	// EventPrefix 是草稿处理结果放进模型历史时的固定开头，系统提示里引用同一个文字。
	EventPrefix = "【草稿结果】"
)

var (
	// ErrEmptyContent 表示发话内容去空白后为空。
	ErrEmptyContent = errors.New("消息内容不能为空")
	// ErrContentTooLong 表示发话内容或实际发给模型的话超过 MaxContentRunes。
	ErrContentTooLong = errors.New("单条消息最多 4000 字")
)

// ValidateContent 检查一句话的内容和实际发给模型的话：内容不能为空，两者都不能超过 MaxContentRunes。
func ValidateContent(content, sent string) error {
	content = strings.TrimSpace(content)
	if content == "" {
		return ErrEmptyContent
	}
	if utf8.RuneCountInString(content) > MaxContentRunes || utf8.RuneCountInString(strings.TrimSpace(sent)) > MaxContentRunes {
		return ErrContentTooLong
	}
	return nil
}

// ChatInput 是一次 AI 对话的输入。
type ChatInput struct {
	ConversationID *uuid.UUID
	Content        string
	Sent           string
	Editing        string
	DraftID        *uuid.UUID
}

// ChatAnswer 是一次对话的最终回答、保存到的历史会话和本次保存的 user 消息。
type ChatAnswer struct {
	ai.Answer
	ConversationID uuid.UUID `json:"conversation_id"`
	Title          string    `json:"title"`
	MessageID      uuid.UUID `json:"message_id"`
}

// ConversationSummary 是本人历史会话列表里的一项。
type ConversationSummary struct {
	ID        uuid.UUID `json:"id"`
	Title     string    `json:"title"`
	UpdatedAt time.Time `json:"updated_at"`
	Archived  bool      `json:"archived"`
}

// ListConversationsInput 是历史会话列表的参数。
type ListConversationsInput struct {
	Archived bool   `json:"archived,omitempty" doc:"是否只看已归档的会话"`
	Q        string `json:"q,omitempty" doc:"按标题和消息内容搜索，最多 50 字"`
}

// ConversationList 是本人的历史会话列表，最近更新的在前。
type ConversationList struct {
	Conversations []ConversationSummary `json:"conversations"`
}

// ConversationIDInput 指定一个本人历史会话。
type ConversationIDInput struct {
	ID uuid.UUID `json:"id"`
}

// RewindConversationInput 是撤回历史会话的输入：会话 ID 和从哪一条本人消息撤回。
type RewindConversationInput struct {
	ID        uuid.UUID `json:"id"`
	MessageID uuid.UUID `json:"message_id"`
}

// RewindConversationResult 是撤回结果；Emptied 为 true 表示会话已整个删除。
type RewindConversationResult struct {
	ConversationID uuid.UUID `json:"conversation_id"`
	Emptied        bool      `json:"emptied"`
}

// ConversationMessage 是历史会话里的一条消息，含它创建或修改的草稿当前状态。
type ConversationMessage struct {
	ID        uuid.UUID          `json:"id"`
	Role      string             `json:"role" enum:"user,assistant,event" doc:"event 是系统转来的草稿处理结果，前端显示成一行灰字"`
	Content   string             `json:"content"`
	Failed    bool               `json:"failed" doc:"这条 assistant 消息是失败说明：AI 没能回答，前端据此停止等待"`
	Editing   *string            `json:"editing"`
	CreatedAt time.Time          `json:"created_at"`
	Drafts    []drafts.DraftView `json:"drafts"`
}

// ConversationDetail 是一个历史会话和它的全部消息。
type ConversationDetail struct {
	ID       uuid.UUID `json:"id"`
	Title    string    `json:"title"`
	Archived bool      `json:"archived"`
	// Pending 为 true 表示还有员工发的话或草稿处理结果在收件箱里排队或正在跑，前端据此继续轮询。
	Pending  bool                  `json:"pending"`
	Messages []ConversationMessage `json:"messages"`
}

// ChatService 执行一次 AI 对话：读取会话历史、调用模型，并在成功后保存消息。
type ChatService struct {
	pool *pgxpool.Pool
	chat *ai.Chat
	now  func() time.Time
}

// NewChatService 返回 AI 对话服务；now 是本次对话使用的时钟。
func NewChatService(pool *pgxpool.Pool, chat *ai.Chat, now func() time.Time) *ChatService {
	return &ChatService{pool: pool, chat: chat, now: now}
}

// Ask 用调用者本人的权限回答一句话，并把本次对话保存成本人的历史会话。
func (s *ChatService) Ask(ctx context.Context, caller ops.Caller, in ChatInput) (ChatAnswer, error) {
	content := strings.TrimSpace(in.Content)
	sent := TrimmedOrNil(in.Sent)
	editing := TrimmedOrNil(in.Editing)
	asked := content
	if sent != nil {
		asked = truncateRunes(strings.TrimSpace(*sent), MaxContentRunes)
	}
	now := s.now()

	var history []ai.Message
	err := db.InTenant(ctx, s.pool, caller.TenantID, func(q *dbgen.Queries) error {
		if in.ConversationID == nil {
			history = []ai.Message{{Role: ai.RoleUser, Content: asked}}
			return nil
		}
		c, err := q.GetAIConversation(ctx, dbgen.GetAIConversationParams{StoreID: caller.StoreID, StaffID: caller.StaffID, ID: *in.ConversationID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ops.ErrNotFound
		}
		if err != nil {
			return err
		}
		// 同步接口没有「之后才发的话」，截止取最大序号；它不写压缩记录，只在 Ask 里按需压缩（#411 会删掉这个入口）。
		loaded, err := LoadHistory(ctx, q, caller.StoreID, c.ID, math.MaxInt64)
		if err != nil {
			return err
		}
		history = append(loaded.Messages, ai.Message{Role: ai.RoleUser, Content: asked})
		return nil
	})
	if err != nil {
		return ChatAnswer{}, err
	}

	answer, err := s.chat.Ask(ctx, caller, in.DraftID, history)
	if err != nil {
		return ChatAnswer{}, err
	}

	var conversation dbgen.AiConversation
	var messageID uuid.UUID
	err = db.InTenant(ctx, s.pool, caller.TenantID, func(q *dbgen.Queries) error {
		c, err := OpenConversation(ctx, q, caller, now, in.ConversationID, content)
		if err != nil {
			return err
		}
		conversation = c
		userMessage, err := AddUserMessage(ctx, q, caller, c.ID, now, content, sent, editing)
		if err != nil {
			return err
		}
		messageID = userMessage.ID
		_, err = AddAssistantMessage(ctx, q, caller, c.ID, now, answer)
		return err
	})
	if err != nil {
		return ChatAnswer{}, err
	}
	return ChatAnswer{Answer: answer, ConversationID: conversation.ID, Title: conversation.Title, MessageID: messageID}, nil
}

// OpenConversation 在调用者本人名下接回一个会话（取消归档、刷新更新时刻），id 为空时新建，标题取 content。
// 会话不是本人的或不存在返回 ops.ErrNotFound。
func OpenConversation(ctx context.Context, q *dbgen.Queries, caller ops.Caller, now time.Time, id *uuid.UUID, content string) (dbgen.AiConversation, error) {
	if id != nil {
		c, err := q.TouchAIConversation(ctx, dbgen.TouchAIConversationParams{StoreID: caller.StoreID, StaffID: caller.StaffID, ID: *id, UpdatedAt: stamp(now)})
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.AiConversation{}, ops.ErrNotFound
		}
		return c, err
	}
	return q.CreateAIConversation(ctx, dbgen.CreateAIConversationParams{TenantID: caller.TenantID, StoreID: caller.StoreID, StaffID: caller.StaffID, Title: conversationTitle(content), CreatedAt: stamp(now)})
}

// AddUserMessage 把员工说的一句话存进会话。sent 是实际发给模型的话，editing 是正在修改的草稿摘要，没有时传 nil。
func AddUserMessage(ctx context.Context, q *dbgen.Queries, caller ops.Caller, conversationID uuid.UUID, now time.Time, content string, sent, editing *string) (dbgen.AiConversationMessage, error) {
	return q.AddAIConversationMessage(ctx, dbgen.AddAIConversationMessageParams{
		TenantID: caller.TenantID, StoreID: caller.StoreID, ConversationID: conversationID,
		Role: ai.RoleUser, Content: content, Sent: sent, Editing: editing, DraftIds: []uuid.UUID{}, CreatedAt: stamp(now),
	})
}

// AddAssistantMessage 把 AI 的回答存进会话，并记下本次回答创建或修改的草稿。
func AddAssistantMessage(ctx context.Context, q *dbgen.Queries, caller ops.Caller, conversationID uuid.UUID, now time.Time, answer ai.Answer) (dbgen.AiConversationMessage, error) {
	ids := make([]uuid.UUID, len(answer.Drafts))
	for i, view := range answer.Drafts {
		ids[i] = view.ID
	}
	return q.AddAIConversationMessage(ctx, dbgen.AddAIConversationMessageParams{
		TenantID: caller.TenantID, StoreID: caller.StoreID, ConversationID: conversationID,
		Role: ai.RoleAssistant, Content: answer.Reply, DraftIds: ids, CreatedAt: stamp(now),
	})
}

// History 是发给模型的会话历史：Ordinals 和 Messages 一一对应，是每条消息在会话消息表里的序号；
// 开头的摘要消息不对应任何一条原文，序号为 0。
type History struct {
	Messages []ai.Message
	Ordinals []int64
}

// LoadHistory 读会话发给模型的历史：最新一条压缩记录（第一条保留消息不晚于 upTo 的）的摘要，加上从那条保留消息起的全部原文；
// 没有压缩记录时是全部原文，不再限条数。序号大于 upTo 的 user 消息除外，那是之后才发的话，留给它们自己的运行。
// 失败说明不带，草稿处理结果按 EventPrefix 当一条 user 消息带上；没有摘要时开头不是 user 的去掉。
func LoadHistory(ctx context.Context, q *dbgen.Queries, storeID, conversationID uuid.UUID, upTo int64) (History, error) {
	var history History
	var firstKept int64
	compaction, err := q.LatestAIConversationCompaction(ctx, dbgen.LatestAIConversationCompactionParams{
		StoreID: storeID, ConversationID: conversationID, UpTo: upTo,
	})
	switch {
	case err == nil && compaction.FirstKeptOrdinal != nil:
		firstKept = *compaction.FirstKeptOrdinal
		history.Messages = append(history.Messages, ai.Message{Role: ai.RoleUser, Content: ai.SummaryPrefix + compaction.Content})
		history.Ordinals = append(history.Ordinals, 0)
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return History{}, err
	}
	rows, err := q.ListAIConversationHistory(ctx, dbgen.ListAIConversationHistoryParams{
		StoreID: storeID, ConversationID: conversationID, UpTo: upTo, FirstKept: firstKept,
	})
	if err != nil {
		return History{}, err
	}
	messages, ordinals := historyFromRows(rows)
	history.Messages = append(history.Messages, messages...)
	history.Ordinals = append(history.Ordinals, ordinals...)
	if firstKept == 0 {
		history = trimLeadingHistory(history)
	}
	return history, nil
}

// Register 声明历史会话的五个业务操作：查看列表、打开会话、归档、解开归档和撤回。
func Register(r *ops.Registry) {
	s := service{registry: r}
	ops.Register(r, ops.Operation[ListConversationsInput, ConversationList]{
		Name: "list_ai_conversations", Summary: "列出本人的 AI 历史会话", Kind: ops.Read, Permission: ops.LoggedIn, AI: ops.AINone, Handle: s.list,
	})
	ops.Register(r, ops.Operation[ConversationIDInput, ConversationDetail]{
		Name: "get_ai_conversation", Summary: "打开本人的 AI 历史会话", Kind: ops.Read, Permission: ops.LoggedIn, AI: ops.AINone, Handle: s.get,
	})
	ops.Register(r, ops.Operation[ConversationIDInput, ConversationSummary]{
		Name: "archive_ai_conversation", Summary: "归档本人的 AI 历史会话", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone, Handle: s.archive,
	})
	ops.Register(r, ops.Operation[ConversationIDInput, ConversationSummary]{
		Name: "unarchive_ai_conversation", Summary: "解开本人 AI 历史会话的归档", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone, Handle: s.unarchive,
	})
	ops.Register(r, ops.Operation[RewindConversationInput, RewindConversationResult]{
		Name: "rewind_ai_conversation", Summary: "从本人的一句 user 消息撤回它和之后的消息", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone, Handle: s.rewind,
	})
}

type service struct {
	registry *ops.Registry
}

func (s service) list(ctx context.Context, env ops.Env, in *ListConversationsInput) (*ConversationList, error) {
	query := strings.TrimSpace(in.Q)
	if utf8.RuneCountInString(query) > MaxQueryRunes {
		return nil, &ops.ToolError{Messages: []string{fmt.Sprintf("搜索内容最多 %d 字", MaxQueryRunes)}}
	}
	rows, err := env.Q.ListAIConversations(ctx, dbgen.ListAIConversationsParams{
		StoreID: env.Caller.StoreID, StaffID: env.Caller.StaffID,
		Archived: in.Archived, Query: query, Pattern: likePattern(query),
	})
	if err != nil {
		return nil, err
	}
	out := &ConversationList{Conversations: []ConversationSummary{}}
	for _, c := range rows {
		out.Conversations = append(out.Conversations, conversationSummary(c))
	}
	return out, nil
}

func (s service) get(ctx context.Context, env ops.Env, in *ConversationIDInput) (*ConversationDetail, error) {
	c, err := env.Q.GetAIConversation(ctx, dbgen.GetAIConversationParams{StoreID: env.Caller.StoreID, StaffID: env.Caller.StaffID, ID: in.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := env.Q.ListAIConversationMessages(ctx, dbgen.ListAIConversationMessagesParams{StoreID: env.Caller.StoreID, ConversationID: c.ID})
	if err != nil {
		return nil, err
	}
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
	views, err := drafts.ViewsByIDs(ctx, s.registry, env, ids)
	if err != nil {
		return nil, err
	}
	pending, err := env.Q.ConversationHasOpenEvents(ctx, dbgen.ConversationHasOpenEventsParams{StoreID: env.Caller.StoreID, ConversationID: &c.ID})
	if err != nil {
		return nil, err
	}
	out := &ConversationDetail{ID: c.ID, Title: c.Title, Archived: c.ArchivedAt.Valid, Pending: pending, Messages: []ConversationMessage{}}
	for _, m := range rows {
		item := ConversationMessage{ID: m.ID, Role: m.Role, Content: m.Content, Failed: m.Failed, Editing: m.Editing, CreatedAt: m.CreatedAt.Time, Drafts: []drafts.DraftView{}}
		for _, id := range m.DraftIds {
			if view, ok := views[id]; ok {
				item.Drafts = append(item.Drafts, view)
			}
		}
		out.Messages = append(out.Messages, item)
	}
	return out, nil
}

// 归档和解开归档只是本人的界面整理，不改业务数据，按任务约定不写操作日志。
func (s service) archive(ctx context.Context, env ops.Env, in *ConversationIDInput) (*ConversationSummary, error) {
	c, err := env.Q.SetAIConversationArchived(ctx, dbgen.SetAIConversationArchivedParams{
		StoreID: env.Caller.StoreID, StaffID: env.Caller.StaffID, ID: in.ID, ArchivedAt: stamp(env.Now),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out := conversationSummary(c)
	return &out, nil
}

func (s service) unarchive(ctx context.Context, env ops.Env, in *ConversationIDInput) (*ConversationSummary, error) {
	c, err := env.Q.SetAIConversationUnarchived(ctx, dbgen.SetAIConversationUnarchivedParams{StoreID: env.Caller.StoreID, StaffID: env.Caller.StaffID, ID: in.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out := conversationSummary(c)
	return &out, nil
}

// 撤回和归档一样是本人的界面整理，不改业务数据，按任务约定不写操作日志。
// 被删回话里起草的草稿留在待确认；会话一条消息都不剩时连同会话一起删除。
func (s service) rewind(ctx context.Context, env ops.Env, in *RewindConversationInput) (*RewindConversationResult, error) {
	c, err := env.Q.LockAIConversation(ctx, dbgen.LockAIConversationParams{StoreID: env.Caller.StoreID, StaffID: env.Caller.StaffID, ID: in.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	message, err := env.Q.GetAIConversationMessage(ctx, dbgen.GetAIConversationMessageParams{StoreID: env.Caller.StoreID, ConversationID: c.ID, ID: in.MessageID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if message.Role != ai.RoleUser {
		return nil, ops.Rule("只能从自己说的话撤回")
	}
	if message.Ordinal == nil {
		return nil, fmt.Errorf("AI conversation message %s has no ordinal", message.ID)
	}
	if err := env.Q.DeleteAIConversationMessagesFrom(ctx, dbgen.DeleteAIConversationMessagesFromParams{StoreID: env.Caller.StoreID, ConversationID: c.ID, Ordinal: message.Ordinal}); err != nil {
		return nil, err
	}
	remaining, err := env.Q.CountAIConversationMessages(ctx, dbgen.CountAIConversationMessagesParams{StoreID: env.Caller.StoreID, ConversationID: c.ID})
	if err != nil {
		return nil, err
	}
	emptied := false
	if remaining == 0 {
		deleted, err := env.Q.DeleteAIConversation(ctx, dbgen.DeleteAIConversationParams{StoreID: env.Caller.StoreID, StaffID: env.Caller.StaffID, ID: c.ID})
		if err != nil {
			return nil, err
		}
		if deleted != 1 {
			return nil, fmt.Errorf("delete AI conversation %s: deleted %d rows, want 1", c.ID, deleted)
		}
		emptied = true
	}
	return &RewindConversationResult{ConversationID: c.ID, Emptied: emptied}, nil
}

func conversationSummary(c dbgen.AiConversation) ConversationSummary {
	return ConversationSummary{ID: c.ID, Title: c.Title, UpdatedAt: c.UpdatedAt.Time, Archived: c.ArchivedAt.Valid}
}

func stamp(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

// TrimmedOrNil 去首尾空白，空串返回 nil。
func TrimmedOrNil(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

func conversationTitle(content string) string {
	title := strings.TrimSpace(content)
	title = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(title)
	if utf8.RuneCountInString(title) > maxTitleRunes {
		title = string([]rune(title)[:maxTitleRunes])
	}
	return title
}

// historyFromRows 把会话消息转成模型历史：用 sent ?? content，截到 MaxContentRunes，去掉空的；
// 失败说明不是对话内容，不带；草稿处理结果当 user 消息带上，开头加 EventPrefix。ordinals 和 messages 一一对应。
func historyFromRows(rows []dbgen.AiConversationMessage) (messages []ai.Message, ordinals []int64) {
	for _, row := range rows {
		if row.Failed {
			continue
		}
		text := row.Content
		if row.Sent != nil {
			text = *row.Sent
		}
		text = truncateRunes(strings.TrimSpace(text), MaxContentRunes)
		if text == "" {
			continue
		}
		role := row.Role
		if role == RoleEvent {
			role, text = ai.RoleUser, EventPrefix+text
		}
		messages = append(messages, ai.Message{Role: role, Content: text})
		var ordinal int64
		if row.Ordinal != nil {
			ordinal = *row.Ordinal
		}
		ordinals = append(ordinals, ordinal)
	}
	return messages, ordinals
}

func trimLeadingHistory(h History) History {
	for len(h.Messages) > 0 && h.Messages[0].Role != ai.RoleUser {
		h.Messages, h.Ordinals = h.Messages[1:], h.Ordinals[1:]
	}
	return h
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func likePattern(q string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
	return "%" + escaped + "%"
}
