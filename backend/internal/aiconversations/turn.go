package aiconversations

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// Turn 是一次员工对话运行的身份：哪位员工、哪家门店、哪个会话和哪个时刻。
// 会话的锁、消息写入、失败说明和压缩记录都从这里走，调用者传入的 q 必须在已有事务里。
type Turn struct {
	TenantID       uuid.UUID
	StoreID        uuid.UUID
	StaffID        uuid.UUID
	ConversationID uuid.UUID
	Now            time.Time
}

// Lock 锁住发起者本人的会话，和撤回、删除互斥；会话已不存在时返回 false，不当作错误。
func (t Turn) Lock(ctx context.Context, q *dbgen.Queries) (bool, error) {
	_, err := q.LockAIConversation(ctx, dbgen.LockAIConversationParams{StoreID: t.StoreID, StaffID: t.StaffID, ID: t.ConversationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// AddNote 把草稿结果、过期等系统说明写进会话历史。
func (t Turn) AddNote(ctx context.Context, q *dbgen.Queries, note string) error {
	_, err := q.AddAIConversationEvent(ctx, dbgen.AddAIConversationEventParams{
		TenantID: t.TenantID, StoreID: t.StoreID, ConversationID: t.ConversationID, Content: note, CreatedAt: stamp(t.Now),
	})
	return err
}

// CommitAnswerInput 是保存一轮回答所需的事件证据和回答。
type CommitAnswerInput struct {
	Caller     ops.Caller
	RunID      uuid.UUID
	Answer     ai.Answer
	MessageIDs []uuid.UUID
	HasChat    bool
	Notes      []string
	// AfterSave 在同一事务里追加本模块之外的落库副作用（例如工具调用记录）。
	AfterSave func(context.Context, *dbgen.Queries, dbgen.AiConversationMessage) error
}

// CommitAnswer 在同一个事务里锁会话、保存同批草稿结果和回答，并复核这轮员工话仍在。
// 会话已删除或撤回、员工话不齐时不保存，返回 false；没有新内容时也跳过。
func (t Turn) CommitAnswer(ctx context.Context, q *dbgen.Queries, in CommitAnswerInput) (bool, error) {
	saved, err := t.Lock(ctx, q)
	if err != nil || !saved {
		return false, err
	}
	for _, note := range in.Notes {
		if err := t.AddNote(ctx, q, note); err != nil {
			return false, err
		}
	}
	if len(in.MessageIDs) > 0 {
		rows, err := q.ListAIConversationMessagesByIDs(ctx, dbgen.ListAIConversationMessagesByIDsParams{
			StoreID: t.StoreID, ConversationID: t.ConversationID, Ids: in.MessageIDs,
		})
		if err != nil {
			return false, err
		}
		if len(rows) < len(in.MessageIDs) {
			return false, nil
		}
	}
	if !in.HasChat && strings.TrimSpace(in.Answer.Reply) == "" && len(in.Answer.Drafts) == 0 && len(in.Answer.Actions) == 0 {
		return false, nil
	}
	message, err := AddAssistantMessage(ctx, q, in.Caller, t.ConversationID, in.RunID, t.Now, in.Answer)
	if err != nil {
		return false, err
	}
	if err := aidirect.AttachToMessage(ctx, q, t.StoreID, t.ConversationID, in.RunID, message.ID); err != nil {
		return false, err
	}
	if in.AfterSave != nil {
		if err := in.AfterSave(ctx, q, message); err != nil {
			return false, err
		}
	}
	return true, nil
}

// SaveCompaction 锁会话并保存一条压缩记录；被摘要的原文已被撤回、会话已删除时跳过。
func (t Turn) SaveCompaction(ctx context.Context, q *dbgen.Queries, history History, compaction *ai.Compaction) error {
	found, err := t.Lock(ctx, q)
	if err != nil || !found {
		return err
	}
	firstKept := history.Ordinals[compaction.FirstKept]
	newestSummarized := slices.Max(history.Ordinals[:compaction.FirstKept])
	count, err := q.CountAIConversationOrdinals(ctx, dbgen.CountAIConversationOrdinalsParams{
		StoreID: t.StoreID, ConversationID: t.ConversationID, Ordinals: []int64{firstKept, newestSummarized},
	})
	if err != nil {
		return err
	}
	if count < 2 {
		return nil
	}
	_, err = q.AddAIConversationCompaction(ctx, dbgen.AddAIConversationCompactionParams{
		TenantID: t.TenantID, StoreID: t.StoreID, ConversationID: t.ConversationID,
		Content: compaction.Summary, FirstKeptOrdinal: &firstKept, CreatedAt: stamp(t.Now),
	})
	return err
}

// TurnStream 是某一轮对话的流式出口：所有事件、计划、直接动作和 done 都经它发布。
type TurnStream struct {
	ConversationID uuid.UUID
	RunID          string
}

// NewTurnStream 返回某轮对话的流式出口。
func NewTurnStream(conversationID uuid.UUID, runID string) TurnStream {
	return TurnStream{ConversationID: conversationID, RunID: runID}
}

// Stream 返回这个 Turn 在某一轮运行的流式出口。
func (t Turn) Stream(runID string) TurnStream {
	return NewTurnStream(t.ConversationID, runID)
}

// Event 把一个 ai 循环事件发给本会话的流式订阅者。
func (s TurnStream) Event(event ai.StreamEvent) {
	PublishStream(s.ConversationID, StreamEvent{Kind: string(event.Kind), Text: event.Text, RunID: s.RunID})
}

// Plan 发布计划清单的整份最新内容。
func (s TurnStream) Plan(raw json.RawMessage) {
	PublishStream(s.ConversationID, StreamEvent{Kind: StreamPlan, Text: string(raw), RunID: s.RunID})
}

// Action 发布一项刚办完的低风险操作。
func (s TurnStream) Action(view aidirect.ActionView) {
	raw, err := json.Marshal(view)
	if err != nil {
		return
	}
	PublishStream(s.ConversationID, StreamEvent{Kind: StreamAction, Text: string(raw), RunID: s.RunID})
}

// Done 发布这一轮的结束事件；info.RunID 为空时用流自己的 RunID。
func (s TurnStream) Done(info StreamDoneInfo) {
	if info.RunID == "" {
		info.RunID = s.RunID
	}
	PublishStreamDone(s.ConversationID, info)
}
