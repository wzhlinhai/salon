// Package aiconversations 保存员工本人的 AI 对话历史会话，并提供列表、查看、归档和撤回。
package aiconversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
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
	// PagePrefix 是页面上下文（工单 #616）放进模型历史时的固定开头：员工说那句话时停在哪一页、看着谁。
	// 它紧跟在员工那句话后面另起一条 user 消息，不算员工说的话（不进直接执行的授权、不当「当前请求」），按顾客代号去标识。
	PagePrefix = "【当前页面】"
	// TaskPrefix 是定时任务到点时发给模型的话的固定开头：内容是员工早先写好的，算「当前请求」，但不算本轮的授权原话，
	// 所以自动跑的任务只能起草，不会直接改数据。
	TaskPrefix = "【定时任务】"
	// SelectedSlotsPrefix 是点选卡片返回缺项/冲突后留给下一轮的已选编号上下文：只含工具名和已确定的 UUID，绝不含顾客姓名或手机号。
	SelectedSlotsPrefix = "【已选槽位】"
	// SkillPrefix 是员工在输入框选了技能时，发给模型的话的固定开头，后面是「中文名（技能名）」和一句说明，换行后才是员工的话。
	SkillPrefix = "【用技能】"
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
	Scheduled bool               `json:"scheduled" doc:"这句话是员工自己的定时任务到点发的，不是当场打的"`
	Skill     string             `json:"skill" doc:"员工发这句话时选的技能的中文名；没选时为空"`
	CreatedAt time.Time          `json:"created_at"`
	Drafts    []drafts.DraftView `json:"drafts"`
	// Attachments 是员工随这句话发的图片和文件，按发送顺序；没有时是空数组。
	Attachments []Attachment `json:"attachments"`
	// Analyses 是这条回答前 AI 跑的数据分析（#557），按运行顺序；没有时是空数组。
	Analyses []ConversationAnalysis `json:"analyses"`
	// Actions 是这条回答里 AI 直接办了的低风险操作（ADR-0014），按执行顺序；没有时是空数组。undoable 为 true 时可调 undo_ai_action 撤回。
	Actions []aidirect.ActionView `json:"actions"`
	// Choices 是这条回答里填槽位工具（工单 #615）给员工出的点选卡片，按出卡顺序；没有时是空数组。
	// 卡片的 draft_id 不为空表示已经点选过、起好了草稿（草稿在 drafts 里）；为空时员工点选后调 submit_fill。
	Choices []slotfill.FillCard `json:"choices"`
	// Cards 是这条回答里只读工具出的结果卡片（工单 #616 第三部分），按调用顺序；没有时是空数组。
	// 卡片只有操作名和参数，前端按本人权限再取数显示；没有权限的人取不到，卡片就不显示内容。
	Cards []ai.ResultCard `json:"cards"`
}

// ConversationAnalysis 是一次 AI 数据分析：用了哪些数据集、AI 写的代码、文字输出和执行结果，以及画出的图。
type ConversationAnalysis struct {
	ID        uuid.UUID           `json:"id"`
	Datasets  []string            `json:"datasets" doc:"数据集的英文名（orders、customers 等），前端自己翻成中文"`
	Code      string              `json:"code"`
	Output    string              `json:"output"`
	ExitCode  int                 `json:"exit_code" doc:"0 是成功；脚本出错非 0，被信号杀死为 -1"`
	TimedOut  bool                `json:"timed_out"`
	Truncated bool                `json:"truncated" doc:"文字输出超过上限被截断"`
	CreatedAt time.Time           `json:"created_at"`
	Images    []ConversationImage `json:"images"`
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

// OpenConversation 在调用者本人名下接回一个会话（取消归档、刷新更新时刻），id 为空时新建，标题取 content。
// 会话不是本人的或不存在返回 ops.ErrNotFound。
func OpenConversation(ctx context.Context, q *dbgen.Queries, caller ops.Caller, now time.Time, id *uuid.UUID, content string) (dbgen.AiConversation, error) {
	if id != nil {
		c, err := q.UpdateAIConversation(ctx, dbgen.UpdateAIConversationParams{StoreID: caller.StoreID, StaffID: caller.StaffID, ID: *id, UpdatedAt: stamp(now)})
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.AiConversation{}, ops.ErrNotFound
		}
		return c, err
	}
	return q.CreateAIConversation(ctx, dbgen.CreateAIConversationParams{TenantID: caller.TenantID, StoreID: caller.StoreID, StaffID: caller.StaffID, Title: conversationTitle(content), CreatedAt: stamp(now)})
}

// AddUserMessage 把员工说的一句话存进会话。sent 是实际发给模型的话，editing 是正在修改的草稿摘要，没有时传 nil。
// pageContext 是发话时按调用者权限渲染好的页面上下文一行（PagePrefix 之后的部分），没有时为空。
func AddUserMessage(ctx context.Context, q *dbgen.Queries, caller ops.Caller, conversationID uuid.UUID, now time.Time, content string, sent, editing, pageContext *string) (dbgen.AiConversationMessage, error) {
	return q.AddAIConversationMessage(ctx, dbgen.AddAIConversationMessageParams{
		TenantID: caller.TenantID, StoreID: caller.StoreID, ConversationID: conversationID,
		Role: ai.RoleUser, Content: content, Sent: sent, Editing: editing, DraftIds: []uuid.UUID{}, CreatedAt: stamp(now), PageContext: pageContext,
	})
}

// AddAssistantMessage 把 AI 的回答存进会话，并记下本次回答创建或修改的草稿。
func AddAssistantMessage(ctx context.Context, q *dbgen.Queries, caller ops.Caller, conversationID, runID uuid.UUID, now time.Time, answer ai.Answer) (dbgen.AiConversationMessage, error) {
	ids := make([]uuid.UUID, len(answer.Drafts))
	for i, view := range answer.Drafts {
		ids[i] = view.ID
	}
	var cards []byte
	if len(answer.Cards) > 0 {
		raw, err := json.Marshal(answer.Cards)
		if err != nil {
			return dbgen.AiConversationMessage{}, err
		}
		cards = raw
	}
	message, err := q.AddAIConversationMessage(ctx, dbgen.AddAIConversationMessageParams{
		TenantID: caller.TenantID, StoreID: caller.StoreID, ConversationID: conversationID,
		Role: ai.RoleAssistant, Content: answer.Reply, DraftIds: ids, CreatedAt: stamp(now), Cards: cards,
	})
	if err != nil {
		return dbgen.AiConversationMessage{}, err
	}
	if len(answer.Choices) > 0 {
		raw, err := AttachChoices(ctx, q, caller.StoreID, message.ID, ids, answer.Choices)
		if err != nil {
			return dbgen.AiConversationMessage{}, err
		}
		message.Choices = raw
	}
	return message, AttachAnalyses(ctx, q, caller.StoreID, conversationID, runID, message.ID)
}

// AddFailureMessage 把 AI 没能回答的失败说明存进会话，本轮（runID）已跑出的数据分析挂到这条说明上。
func AddFailureMessage(ctx context.Context, q *dbgen.Queries, tenantID, storeID, conversationID, runID uuid.UUID, now time.Time, content string) (dbgen.AiConversationMessage, error) {
	message, err := q.AddAIConversationFailure(ctx, dbgen.AddAIConversationFailureParams{
		TenantID: tenantID, StoreID: storeID, ConversationID: conversationID, Content: content, CreatedAt: stamp(now),
	})
	if err != nil {
		return dbgen.AiConversationMessage{}, err
	}
	return message, AttachAnalyses(ctx, q, storeID, conversationID, runID, message.ID)
}

// AttachAnalyses 把会话里本轮（runID）还没挂到回答上的数据分析（#557）挂到这条回答上；和存回答在同一个事务里。
func AttachAnalyses(ctx context.Context, q *dbgen.Queries, storeID, conversationID, runID, messageID uuid.UUID) error {
	_, err := q.AttachAIAnalyses(ctx, dbgen.AttachAIAnalysesParams{StoreID: storeID, ConversationID: conversationID, RunID: runID, MessageID: &messageID})
	return err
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
	attachments, err := attachmentMessages(ctx, q, storeID, rows)
	if err != nil {
		return History{}, err
	}
	messages, ordinals := historyFromRows(rows, attachments)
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
	pending, err := env.Q.ConversationHasOpenEvents(ctx, dbgen.ConversationHasOpenEventsParams{StoreID: env.Caller.StoreID, ConversationID: &c.ID})
	if err != nil {
		return nil, err
	}
	attachments, err := loadConversationAttachments(ctx, env.Q, s.registry, env, c.ID, rows, pending)
	if err != nil {
		return nil, err
	}
	files, err := attachmentsByMessage(ctx, env.Q, env.Caller.StoreID, rows)
	if err != nil {
		return nil, err
	}
	out := &ConversationDetail{ID: c.ID, Title: c.Title, Archived: c.ArchivedAt.Valid, Pending: pending, Messages: []ConversationMessage{}}
	for i, m := range rows {
		att := attachments[i]
		out.Messages = append(out.Messages, ConversationMessage{
			ID: m.ID, Role: m.Role, Content: m.Content, Failed: m.Failed, Editing: m.Editing, CreatedAt: m.CreatedAt.Time,
			Scheduled: m.Sent != nil && strings.HasPrefix(*m.Sent, TaskPrefix),
			Skill:     skillTitle(m.Sent), Attachments: append([]Attachment{}, files[m.ID]...),
			Drafts: att.Drafts, Analyses: att.Analyses, Actions: att.Actions, Choices: att.Choices, Cards: att.Cards,
		})
	}
	return out, nil
}

// 归档和解开归档只是本人的界面整理，不改业务数据，按任务约定不写操作日志。
func (s service) archive(ctx context.Context, env ops.Env, in *ConversationIDInput) (*ConversationSummary, error) {
	return s.setArchived(ctx, env, in.ID, stamp(env.Now))
}

func (s service) unarchive(ctx context.Context, env ops.Env, in *ConversationIDInput) (*ConversationSummary, error) {
	return s.setArchived(ctx, env, in.ID, pgtype.Timestamptz{})
}

func (s service) setArchived(ctx context.Context, env ops.Env, id uuid.UUID, archivedAt pgtype.Timestamptz) (*ConversationSummary, error) {
	c, err := env.Q.UpdateAIConversation(ctx, dbgen.UpdateAIConversationParams{
		StoreID: env.Caller.StoreID, StaffID: env.Caller.StaffID, ID: id, ArchivedAt: archivedAt,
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

// 撤回和归档一样是本人的界面整理，不改业务数据，按任务约定不写操作日志。
// 被删回话里起草的草稿留在待确认；撤回的那句带的附件退回「还没发出去」，可以跟着字放回输入框，之后几句的随消息一起删；会话一条消息都不剩时连同会话一起删除。
func (s service) rewind(ctx context.Context, env ops.Env, in *RewindConversationInput) (*RewindConversationResult, error) {
	c, err := lockOwn(ctx, env, in.ID)
	if err != nil {
		return nil, err
	}
	_, _, remaining, err := deleteFrom(ctx, env, c.ID, in.MessageID, "只能从自己说的话撤回")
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
	// 撤回（或会话被删）之后流里还没存库的内容作废：提交后通知订阅者，前端重新取会话自然就没有了。
	env.AfterCommit(func() { PublishStreamDone(c.ID, StreamDoneInfo{}) })
	return &RewindConversationResult{ConversationID: c.ID, Emptied: emptied}, nil
}

// ReplaceFrom 在修改一句话时删掉它和之后的消息，会话保留；修改的是第一句时标题跟着换成新内容。新的那句由调用方在同一个事务里照常发出。
// AI 还在处理这个对话时拒绝：旧的回答会接在新的话后面。被删回话里起草的草稿留在待确认，和撤回一样。
// 返回被改掉的那句原话和它带的附件，附件要由调用方挂到新的那句上。
func ReplaceFrom(ctx context.Context, env ops.Env, conversationID, messageID uuid.UUID, content string) (dbgen.AiConversationMessage, []uuid.UUID, error) {
	var none dbgen.AiConversationMessage
	c, err := lockOwn(ctx, env, conversationID)
	if err != nil {
		return none, nil, err
	}
	open, err := env.Q.ConversationHasOpenEvents(ctx, dbgen.ConversationHasOpenEventsParams{StoreID: env.Caller.StoreID, ConversationID: &c.ID})
	if err != nil {
		return none, nil, err
	}
	if open {
		return none, nil, ops.Rule("AI 正在处理，请先停止再修改")
	}
	old, attachments, remaining, err := deleteFrom(ctx, env, c.ID, messageID, "只能修改自己说的话")
	if err != nil || remaining > 0 {
		return old, attachments, err
	}
	return old, attachments, env.Q.SetAIConversationTitle(ctx, dbgen.SetAIConversationTitleParams{Title: conversationTitle(content), StoreID: env.Caller.StoreID, ID: c.ID})
}

func lockOwn(ctx context.Context, env ops.Env, id uuid.UUID) (dbgen.AiConversation, error) {
	c, err := env.Q.LockAIConversation(ctx, dbgen.LockAIConversationParams{StoreID: env.Caller.StoreID, StaffID: env.Caller.StaffID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ops.ErrNotFound
	}
	return c, err
}

// deleteFrom 删掉会话里本人的一句话和它之后的全部消息，返回那句话、它带的附件（已退回「还没发出去」）和还剩几条；那条不是员工的话时按 notOwn 拒绝。调用前会话必须已锁住。
func deleteFrom(ctx context.Context, env ops.Env, conversationID, messageID uuid.UUID, notOwn string) (dbgen.AiConversationMessage, []uuid.UUID, int64, error) {
	message, err := env.Q.GetAIConversationMessage(ctx, dbgen.GetAIConversationMessageParams{StoreID: env.Caller.StoreID, ConversationID: conversationID, ID: messageID})
	if errors.Is(err, pgx.ErrNoRows) {
		return message, nil, 0, ops.ErrNotFound
	}
	if err != nil {
		return message, nil, 0, err
	}
	if message.Role != ai.RoleUser {
		return message, nil, 0, ops.Rule(notOwn)
	}
	if message.Ordinal == nil {
		return message, nil, 0, fmt.Errorf("AI conversation message %s has no ordinal", message.ID)
	}
	attachments, err := releaseAttachments(ctx, env, message.ID)
	if err != nil {
		return message, nil, 0, err
	}
	if err := env.Q.DeleteAIConversationMessagesFrom(ctx, dbgen.DeleteAIConversationMessagesFromParams{StoreID: env.Caller.StoreID, ConversationID: conversationID, Ordinal: message.Ordinal}); err != nil {
		return message, nil, 0, err
	}
	remaining, err := env.Q.CountAIConversationMessages(ctx, dbgen.CountAIConversationMessagesParams{StoreID: env.Caller.StoreID, ConversationID: conversationID})
	return message, attachments, remaining, err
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

// MessagesFromRows 把会话消息转成发给模型的消息，口径和 LoadHistory 一样；员工中途补充的话用它接进正在进行的回答。
func MessagesFromRows(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, rows []dbgen.AiConversationMessage) ([]ai.Message, error) {
	attachments, err := attachmentMessages(ctx, q, storeID, rows)
	if err != nil {
		return nil, err
	}
	messages, _ := historyFromRows(rows, attachments)
	return messages, nil
}

// SkillIntro 是员工选了技能时放在话前面的开头：让模型先读这份技能再办。
func SkillIntro(skill ai.Skill) string {
	return SkillPrefix + skill.Title + "（" + skill.Name + "）：先用 " + ai.LoadSkillName + " 读它，再按它办。\n"
}

// SentSkillIntro 取一句话发给模型时带的技能开头；没选技能时为空。
func SentSkillIntro(sent *string) string {
	if sent == nil || !strings.HasPrefix(*sent, SkillPrefix) {
		return ""
	}
	intro, _, ok := strings.Cut(*sent, "\n")
	if !ok {
		return ""
	}
	return intro + "\n"
}

func skillTitle(sent *string) string {
	title, _, _ := strings.Cut(strings.TrimPrefix(SentSkillIntro(sent), SkillPrefix), "）：先用 ")
	// 中文名自己可能带括号，技能名不会：取最后一个括号之前的。
	if i := strings.LastIndex(title, "（"); i >= 0 {
		title = title[:i]
	}
	return title
}

// historyFromRows 把会话消息转成模型历史：用 sent ?? content，截到 MaxContentRunes，去掉空的；
// 失败说明不是对话内容，不带；员工的话带附件时，紧跟 attachments 里它的那条消息；草稿处理结果当 user 消息带上，开头加 EventPrefix；员工的话带页面上下文时，紧跟一条 PagePrefix 开头的 user 消息。
// ordinals 和 messages 一一对应。
func historyFromRows(rows []dbgen.AiConversationMessage, attachments map[uuid.UUID]ai.Message) (messages []ai.Message, ordinals []int64) {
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
		// 附件和它的那句话同一个序号：压缩时一起留或一起进摘要。
		if attached, ok := attachments[row.ID]; ok {
			messages = append(messages, attached)
			ordinals = append(ordinals, ordinal)
		}
		// 页面上下文紧跟员工这句话另起一条，和它同一个序号：压缩时两条一起留或一起进摘要。
		if row.Role == ai.RoleUser && row.PageContext != nil && *row.PageContext != "" {
			messages = append(messages, ai.Message{Role: ai.RoleUser, Content: PagePrefix + *row.PageContext})
			ordinals = append(ordinals, ordinal)
		}
		// 员工在卡片上点选过但遇到缺项/冲突时，把已确定的编号（零 PII）带进下一轮，免得重出点选卡片。
		if row.Role == ai.RoleAssistant && len(row.Choices) > 0 {
			if summary := selectedSlotsContext(row.Choices); summary != "" {
				messages = append(messages, ai.Message{Role: ai.RoleUser, Content: SelectedSlotsPrefix + summary})
				ordinals = append(ordinals, ordinal)
			}
		}
	}
	return messages, ordinals
}

func trimLeadingHistory(h History) History {
	for len(h.Messages) > 0 && h.Messages[0].Role != ai.RoleUser {
		h.Messages, h.Ordinals = h.Messages[1:], h.Ordinals[1:]
	}
	return h
}

// TruncateRunes 按字符数把 s 截短到最多 n 个字。
func TruncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func truncateRunes(s string, n int) string { return TruncateRunes(s, n) }

func likePattern(q string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
	return "%" + escaped + "%"
}
