package storeai

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

const stoppedReply = "已停止。"

// StopAIConversationInput 指明要停止哪个本人的对话。
type StopAIConversationInput struct {
	ID uuid.UUID `json:"id" format:"uuid" doc:"本人的 AI 对话编号"`
}

// StopAIConversationResult 是停止的结果。
type StopAIConversationResult struct {
	Stopped bool `json:"stopped" doc:"false 表示这个对话已经没有在处理的话"`
}

// stopAIConversation 记下停止时刻，提交后叫停正在跑的这次回答。
// 时刻落库是为了还没开始跑的那次：它开始时看到自己的话都早于停止时刻，就不再调模型。
func stopAIConversation(ctx context.Context, env ops.Env, in *StopAIConversationInput) (*StopAIConversationResult, error) {
	caller := env.Caller
	conversation, err := env.Q.LockAIConversation(ctx, dbgen.LockAIConversationParams{StoreID: caller.StoreID, StaffID: caller.StaffID, ID: in.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	open, err := env.Q.ConversationHasOpenEvents(ctx, dbgen.ConversationHasOpenEventsParams{StoreID: caller.StoreID, ConversationID: &conversation.ID})
	if err != nil || !open {
		return &StopAIConversationResult{}, err
	}
	if err := env.Q.SetAIConversationStopped(ctx, dbgen.SetAIConversationStoppedParams{StoppedAt: timestamp(env.Now), StoreID: caller.StoreID, ID: conversation.ID}); err != nil {
		return nil, err
	}
	now := env.Now
	env.AfterCommit(func() {
		conversationStops.signal(conversation.ID, now)
		Wake()
	})
	return &StopAIConversationResult{Stopped: true}, nil
}

// stopRegistry 按对话记下正在跑的回答的停止信号：worker 和 HTTP 在同一个进程里（和流式订阅一样）。
type stopRegistry struct {
	mu   sync.Mutex
	runs map[uuid.UUID]*stoppableRun
}

type stoppableRun struct {
	latest time.Time
	stop   chan struct{}
	once   sync.Once
}

var conversationStops = stopRegistry{runs: map[uuid.UUID]*stoppableRun{}}

// watch 登记一次运行；latest 是它处理的话里最晚的时刻，早于它的停止不算数。必须先登记再读对话的停止时刻，两边才不会都错过。
func (r *stopRegistry) watch(conversationID uuid.UUID, latest time.Time) (<-chan struct{}, func()) {
	run := &stoppableRun{latest: latest, stop: make(chan struct{})}
	r.mu.Lock()
	r.runs[conversationID] = run
	r.mu.Unlock()
	return run.stop, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.runs[conversationID] == run {
			delete(r.runs, conversationID)
		}
	}
}

func (r *stopRegistry) signal(conversationID uuid.UUID, at time.Time) {
	r.mu.Lock()
	run := r.runs[conversationID]
	r.mu.Unlock()
	if run != nil && !run.latest.After(at) {
		run.once.Do(func() { close(run.stop) })
	}
}

// stoppedReplySaved 返回最近一次停止的时刻，以及这次停止是否已经存过一条回答（「已停止」的写入时刻就是停止时刻）。
func stoppedReplySaved(ctx context.Context, q *dbgen.Queries, turn aiconversations.Turn) (bool, time.Time, error) {
	conversation, err := q.GetAIConversationByID(ctx, dbgen.GetAIConversationByIDParams{StoreID: turn.StoreID, ID: turn.ConversationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, turn.Now, nil
	}
	if err != nil {
		return false, turn.Now, err
	}
	said, err := q.AIConversationAnsweredAt(ctx, dbgen.AIConversationAnsweredAtParams{
		StoreID: turn.StoreID, ConversationID: turn.ConversationID, CreatedAt: conversation.StoppedAt,
	})
	return said, conversation.StoppedAt.Time, err
}

// stoppedText 是停止后存进对话的回答：写明停止前已经办了什么，员工和之后的 AI 都看得到。
func stoppedText(answer ai.Answer) string {
	text := stoppedReply
	var done, drafted []string
	for _, action := range answer.Actions {
		// 摘要自带「已改：」，和这里的「已执行」重复。
		done = append(done, strings.TrimPrefix(action.Summary, "已改："))
	}
	for _, draft := range answer.Drafts {
		drafted = append(drafted, draft.Summary)
	}
	if len(done) > 0 {
		text += "停止前已执行：" + strings.Join(done, "；") + "。"
	}
	if len(drafted) > 0 {
		text += "停止前已起草，待确认：" + strings.Join(drafted, "；") + "。"
	}
	return text
}
