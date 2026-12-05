package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/auth"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 员工对话进收件箱用到的事件种类和对象类别。
const (
	// EventChatMessage 是员工在 AI 对话里发的一句话，事件里只有消息编号，正文在对话表里。
	EventChatMessage = "chat_message"
	// EventDraftResolved 是员工对话里起草的草稿被确认或拒绝（过期不走事件，见 DraftResolved）。
	EventDraftResolved = "draft_resolved"
	// SubjectAIConversation 是员工 AI 对话的对象类别，对象编号是会话编号。
	SubjectAIConversation = "ai_conversation"

	maxResolvedReasonRunes = 100
	maxNoteSummaryRunes    = 60
)

// 对话失败时存给员工看的说明，不带模型或内部错误的原文。
const (
	failureTextNotConfigured = "AI 未启用"
	failureTextDailyLimit    = "今天的 AI 额度用完了，明天再试或请老板在设置里调高上限。"
	failureTextTimeout       = "AI 对话超时，请稍后再试"
	failureTextUnavailable   = "AI 暂时不可用，请稍后再试"
	// 对话太长的两种失败：说清原因，员工可以新开一个对话再问。
	failureTextContextTooLong = "这个对话的上下文太长，压缩后仍然超长，请新开一个对话再问"
	failureTextCompaction     = "这个对话太长，整理上下文时失败了，这次提问没有发出，请稍后再试或新开一个对话"
)

// SendAIMessageInput 是员工发给 AI 的一句话，字段和校验见 aiconversations.ValidateContent。
type SendAIMessageInput struct {
	ConversationID *uuid.UUID `json:"conversation_id,omitempty" format:"uuid" doc:"要接着聊的本人历史会话；不填时新建对话"`
	Content        string     `json:"content" doc:"用户说的这句话，最多 4000 字"`
	Sent           string     `json:"sent,omitempty" doc:"实际发给模型的话，修改草稿时带草稿编号；最多 4000 字"`
	Editing        string     `json:"editing,omitempty" doc:"正在修改的草稿摘要，用于显示「正在改：…」"`
	DraftID        *uuid.UUID `json:"draft_id,omitempty" doc:"人点了「修改」的那张草稿；本次对话只允许改这张和本次新起草的"`
}

// SendAIMessageResult 是已存下的消息；AI 的回答稍后由 get_ai_conversation 取。
type SendAIMessageResult struct {
	ConversationID uuid.UUID `json:"conversation_id"`
	Title          string    `json:"title"`
	MessageID      uuid.UUID `json:"message_id"`
}

// RegisterChat 声明员工对话的异步发话操作，并接入草稿确认、拒绝后送回对话的通知。
// aiConfigured 报告当前有没有可用的 AI 模型；没有时发话直接被拒绝，什么都不写。
func RegisterChat(r *ops.Registry, aiConfigured func() bool) {
	ops.Register(r, ops.Operation[SendAIMessageInput, SendAIMessageResult]{
		Name: "send_ai_message", Summary: "向 AI 发一句话：存下消息并交给本人的 AI 收件箱，回答稍后在对话里出现",
		Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *SendAIMessageInput) (*SendAIMessageResult, error) {
			return sendAIMessage(ctx, env, in, aiConfigured)
		},
	})
	r.SetDraftResolved(func(ctx context.Context, env ops.Env, id uuid.UUID, outcome, reason string) error {
		if err := DraftResolved(ctx, env.Q, env.Now, env.Caller.StoreID, id, outcome, reason); err != nil {
			return err
		}
		// 事件在提交后才对 worker 可见，所以叫醒放在提交之后。
		env.AfterCommit(Wake)
		return nil
	})
}

func sendAIMessage(ctx context.Context, env ops.Env, in *SendAIMessageInput, aiConfigured func() bool) (*SendAIMessageResult, error) {
	if err := aiconversations.ValidateContent(in.Content, in.Sent); err != nil {
		return nil, &ops.ToolError{Messages: []string{err.Error()}}
	}
	if aiConfigured == nil || !aiConfigured() {
		return nil, huma.NewError(http.StatusServiceUnavailable, failureTextNotConfigured)
	}
	caller := env.Caller
	content := strings.TrimSpace(in.Content)
	sent := aiconversations.TrimmedOrNil(in.Sent)
	editing := aiconversations.TrimmedOrNil(in.Editing)
	conversation, err := aiconversations.OpenConversation(ctx, env.Q, caller, env.Now, in.ConversationID, content)
	if err != nil {
		return nil, err
	}
	message, err := aiconversations.AddUserMessage(ctx, env.Q, caller, conversation.ID, env.Now, content, sent, editing)
	if err != nil {
		return nil, err
	}
	inbox, err := EnsureInbox(ctx, env.Q, caller.StoreID, &caller.StaffID)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{"message_id": message.ID}
	if in.DraftID != nil {
		payload["draft_id"] = *in.DraftID
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if _, err := Emit(ctx, env.Q, env.Now, EmitInput{
		TenantID: caller.TenantID, StoreID: caller.StoreID, InboxID: inbox.ID, Kind: EventChatMessage,
		SourceKey: message.ID.String(), Subject: Subject{Kind: SubjectAIConversation, ID: conversation.ID}, Payload: raw,
	}); err != nil {
		return nil, err
	}
	// 事件在提交后才对 worker 可见，所以叫醒放在提交之后；员工发话不必等下一次轮询。
	env.AfterCommit(Wake)
	return &SendAIMessageResult{ConversationID: conversation.ID, Title: conversation.Title, MessageID: message.ID}, nil
}

// DraftResolved 在草稿有了结果（确认、拒绝或过期）的同一个事务里，把结果送回起草方，不为它调用模型：
//   - 员工对话里起的草稿：确认、拒绝往对话主人的员工收件箱写一条 draft_resolved 事件（确认人是谁都一样），worker 再让模型接着做；
//     过期只往对话里写一条草稿结果说明，下次员工发话时模型历史里带着它。
//   - 员工收件箱运行起的、带 reminder_id 的草稿：提醒话题下写一条给人看的跟进，并记一条草稿结果，
//     起草它的员工 AI 下次处理同一个对象时，放进模型输入（draft_feedback.go）。
//   - 其余草稿（手工起草等）什么都不写。
//
// 同一草稿同一结果送两次只有一条。
func DraftResolved(ctx context.Context, q *dbgen.Queries, now time.Time, storeID, draftID uuid.UUID, outcome, reason string) error {
	reason = truncateRunes(strings.TrimSpace(reason), maxResolvedReasonRunes)
	conversation, err := q.ConversationForDraft(ctx, dbgen.ConversationForDraftParams{StoreID: storeID, DraftID: draftID})
	if err == nil {
		return conversationDraftResolved(ctx, q, now, conversation, draftID, outcome, reason)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return reminderDraftResolved(ctx, q, now, storeID, draftID, outcome, reason)
}

func conversationDraftResolved(ctx context.Context, q *dbgen.Queries, now time.Time, conversation dbgen.AiConversation, draftID uuid.UUID, outcome, reason string) error {
	storeID := conversation.StoreID
	inbox, err := EnsureInbox(ctx, q, storeID, &conversation.StaffID)
	if err != nil {
		return err
	}
	if outcome == OutcomeExpired {
		return conversationDraftExpired(ctx, q, now, conversation, inbox, draftID)
	}
	payload, err := json.Marshal(map[string]any{
		"draft_id": draftID, "outcome": outcome, "reason": reason,
	})
	if err != nil {
		return err
	}
	_, err = Emit(ctx, q, now, EmitInput{
		TenantID: conversation.TenantID, StoreID: storeID, InboxID: inbox.ID, Kind: EventDraftResolved,
		SourceKey: fmt.Sprintf("draft:%s:%s", draftID, outcome),
		Subject:   Subject{Kind: SubjectAIConversation, ID: conversation.ID}, Payload: payload,
	})
	return err
}

// announceConversationDone 在一组员工对话事件处理完（回答已存库，或失败说明已存、回答被丢弃）之后，
// 通知这个会话流式接口的订阅者：这次回答已有结果，重新取会话即可。必须在存库的事务提交之后调用；不是员工对话的组什么都不做。
// runErr 为空是成功（留下了草稿就是 drafts，否则 ok）；不为空是失败，reason 和存进对话的失败说明是同一句。
func announceConversationDone(group eventGroup, result RunResult, runErr error) {
	if !conversationGroup(group.subject) {
		return
	}
	info := aiconversations.StreamDoneInfo{RunID: conversationRunID(group.events), Outcome: aiconversations.OutcomeOK}
	switch {
	case runErr != nil:
		info.Outcome, info.Reason = aiconversations.OutcomeFailed, conversationFailureText(runErr)
	case len(result.DraftIDs) > 0:
		info.Outcome, info.DraftIDs = aiconversations.OutcomeDrafts, result.DraftIDs
	}
	aiconversations.PublishStreamDone(group.subject.ID, info)
}

// announceConversationFailed 在运行或保存失败、failGroup 处理完之后发 done：failGroup 返回 ErrLeaseLost 说明失败说明没存进库、
// 别的 worker 会接手重跑，这时和保存时租约丢失一样按「没有结果」发 ok（run_id 保留）；否则发 failed。
func announceConversationFailed(group eventGroup, result RunResult, runErr, failErr error) {
	if errors.Is(failErr, ErrLeaseLost) {
		announceConversationDone(group, RunResult{}, nil)
		return
	}
	announceConversationDone(group, result, runErr)
}

// conversationRunID 是员工对话这一轮运行的编号：这一组事件里排第一个的事件编号（每次发话、每张草稿结果各有自己的事件，所以每一轮不同）。
func conversationRunID(events []dbgen.AiInboxEvent) string {
	if len(events) == 0 {
		return ""
	}
	return events[0].ID.String()
}

// isConversationEvent 报告事件是不是员工对话的事件：它们失败时只在对话里告诉员工，不通知老板。
func isConversationEvent(event dbgen.AiInboxEvent) bool {
	return event.Kind == EventChatMessage || event.Kind == EventDraftResolved
}

// conversationGroup 报告一组事件是不是同一个员工对话的事件。
func conversationGroup(subject Subject) bool { return subject.Kind == SubjectAIConversation }

// noRetryError 标记不用重试的失败：同样的输入再跑结果不会变，直接让员工看到失败说明。
type noRetryError struct{ err error }

func (e *noRetryError) Error() string { return e.err.Error() }
func (e *noRetryError) Unwrap() error { return e.err }

func noRetry(err error) error {
	if errors.Is(err, ai.ErrNotConfigured) {
		return &noRetryError{err: err}
	}
	if status := ops.StatusOf(err); status >= 400 && status < 500 {
		return &noRetryError{err: err}
	}
	return err
}

// noRetryForConversation 让员工对话组的任何失败都不重试：前几轮已提交的草稿不会回滚，重跑会重复起草；
// 员工看得到失败说明，可以重发。门店和员工后台运行的重试口径不变。
func noRetryForConversation(subject Subject, err error) error {
	var fatal *noRetryError
	if !conversationGroup(subject) || errors.As(err, &fatal) {
		return err
	}
	return &noRetryError{err: err}
}

// conversationFailureText 是存进对话的失败说明：员工看得懂的中文，不带内部错误原文。
func conversationFailureText(runErr error) string {
	switch {
	case errors.Is(runErr, ai.ErrDailyLimit):
		return failureTextDailyLimit
	case errors.Is(runErr, ai.ErrNotConfigured):
		return failureTextNotConfigured
	case errors.Is(runErr, ai.ErrTimeout), errors.Is(runErr, context.DeadlineExceeded):
		return failureTextTimeout
	case errors.Is(runErr, ai.ErrContextTooLong):
		return failureTextContextTooLong
	case errors.Is(runErr, ai.ErrCompactionFailed):
		return failureTextCompaction
	}
	if runErr != nil {
		if status := ops.StatusOf(runErr); status >= 400 && status < 500 {
			return runErr.Error()
		}
	}
	return failureTextUnavailable
}

func addConversationNote(ctx context.Context, q *dbgen.Queries, tenantID, storeID, conversationID uuid.UUID, note string, now time.Time) error {
	_, err := q.AddAIConversationEvent(ctx, dbgen.AddAIConversationEventParams{
		TenantID: tenantID, StoreID: storeID, ConversationID: conversationID, Content: note, CreatedAt: timestamp(now),
	})
	return err
}

// recordFailures 处理刚置为 failed 的事件：员工对话的事件往对话里存一条失败说明（每个对话一条），
// 同批的草稿结果说明先存（会话未归档时），不通知老板；其余事件照 405b 通知老板。必须和置 failed 的更新在同一个事务里调用。
func recordFailures(ctx context.Context, q *dbgen.Queries, now time.Time, failed []dbgen.AiInboxEvent, reason string, runErr error) error {
	var others []dbgen.AiInboxEvent
	seen := map[uuid.UUID]bool{}
	for _, event := range failed {
		if !isConversationEvent(event) {
			others = append(others, event)
			continue
		}
		if event.SubjectID == nil || seen[*event.SubjectID] {
			continue
		}
		seen[*event.SubjectID] = true
		conversation, err := q.GetAIConversationByID(ctx, dbgen.GetAIConversationByIDParams{StoreID: event.StoreID, ID: *event.SubjectID})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if !conversation.ArchivedAt.Valid {
			for _, other := range failed {
				if other.Kind != EventDraftResolved || other.SubjectID == nil || *other.SubjectID != conversation.ID {
					continue
				}
				note, err := resolvedNote(ctx, q, other.StoreID, other)
				if err != nil {
					return err
				}
				if err := addConversationNote(ctx, q, conversation.TenantID, conversation.StoreID, conversation.ID, note, now); err != nil {
					return err
				}
			}
		}
		if _, err := q.AddAIConversationFailure(ctx, dbgen.AddAIConversationFailureParams{
			TenantID: conversation.TenantID, StoreID: conversation.StoreID, ConversationID: conversation.ID,
			Content: conversationFailureText(runErr), CreatedAt: timestamp(now),
		}); err != nil {
			return err
		}
	}
	var quota *ai.DailyLimitError
	if errors.As(runErr, &quota) {
		// 额度用完：不给每个事件各发一条「没办成」，只在本营业日第一次时给老板发一条额度提醒。
		if len(failed) == 0 {
			return nil
		}
		return notifyQuota(ctx, q, now, failed[0].TenantID, failed[0].StoreID, quota)
	}
	return notifyFailed(ctx, q, now, others, reason)
}

// runConversation 处理员工对话的一批事件（同一会话的 chat_message 和 draft_resolved）：
// 用员工本人的权限，历史从对话表读，调 ai.Chat.Ask，回答在保存结果的事务里存回对话。
// 运行期间员工撤回了这批话里的任何一条、或会话已被删除，回答丢弃不存；会话已归档、员工已停用就不跑。
func (r *Runner) runConversation(ctx context.Context, in RunInput) (RunResult, error) {
	if in.Inbox.StaffID == nil {
		return RunResult{}, errors.New("store ai: conversation events need a staff inbox")
	}
	model := r.conversationModel(in)
	if model == nil {
		return RunResult{}, noRetry(ai.ErrNotConfigured)
	}
	conversationID := *in.Events[0].SubjectID
	var (
		caller   ops.Caller
		messages []uuid.UUID
		draftID  *uuid.UUID
		notes    []string
		words    []string
		outcomes []draftOutcome
		history  aiconversations.History
		memory   AlwaysMemory
		skip     bool
		latestAt time.Time
		hasChat  bool
	)
	err := in.Tx(ctx, func(q *dbgen.Queries) error {
		conversation, err := q.GetAIConversationByID(ctx, dbgen.GetAIConversationByIDParams{StoreID: in.StoreID, ID: conversationID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (conversation.ArchivedAt.Valid || conversation.StaffID != *in.Inbox.StaffID)) {
			skip = true
			return nil
		}
		if err != nil {
			return err
		}
		c, ok, err := auth.LoadCaller(ctx, q, *in.Inbox.StaffID)
		if err != nil {
			return err
		}
		if !ok || c.StoreID != in.StoreID {
			skip = true
			return nil
		}
		caller = c
		if memory, err = LoadAlwaysMemory(ctx, q, in.Inbox.ID); err != nil {
			return err
		}
		for _, event := range in.Events {
			if event.CreatedAt.Time.After(latestAt) {
				latestAt = event.CreatedAt.Time
			}
			switch event.Kind {
			case EventChatMessage:
				var payload conversationPayload
				if err := json.Unmarshal(event.Payload, &payload); err != nil {
					return err
				}
				hasChat = true
				messages = append(messages, payload.MessageID)
				if payload.DraftID != nil {
					draftID = payload.DraftID
				}
			case EventDraftResolved:
				note, err := resolvedNote(ctx, q, in.StoreID, event)
				if err != nil {
					return err
				}
				notes = append(notes, note)
				outcome, err := resolvedOutcome(ctx, q, in.StoreID, event)
				if err != nil {
					return err
				}
				outcomes = append(outcomes, outcome)
			}
		}
		upTo := int64(0)
		if hasChat {
			rows, err := q.ListAIConversationMessagesByIDs(ctx, dbgen.ListAIConversationMessagesByIDsParams{
				StoreID: in.StoreID, ConversationID: conversationID, Ids: messages,
			})
			if err != nil {
				return err
			}
			if len(rows) == 0 && len(notes) == 0 {
				skip = true
				return nil
			}
			for _, row := range rows {
				if row.Role == ai.RoleUser {
					words = append(words, row.Content)
				}
				if row.Ordinal != nil && *row.Ordinal > upTo {
					upTo = *row.Ordinal
				}
			}
		}
		if upTo == 0 {
			upTo, err = q.LatestAIConversationOrdinalAt(ctx, dbgen.LatestAIConversationOrdinalAtParams{
				StoreID: in.StoreID, ConversationID: conversationID, CreatedAt: timestamp(latestAt),
			})
			if err != nil {
				return err
			}
		}
		history, err = aiconversations.LoadHistory(ctx, q, in.StoreID, conversationID, upTo)
		return err
	})
	if err != nil {
		return RunResult{}, err
	}
	if skip {
		return RunResult{}, nil
	}
	// 员工自己的话原样发，其余（历史里的回答、草稿结果说明、工具结果、摘要）去标识后才发给外部模型。
	model = r.deidentify(model, in, employeeWords(history.Messages))
	// 量这次运行的延迟（首个回复文字、整次时长、模型调用次数），结束时写一行 ai_chat_turns。
	meter := aiusage.NewTurnMeter()
	record := meter.Recorder(aiusage.TxRecorder(aiusage.Tx(in.Tx), r.logger()))
	// 跨提问的压缩：历史超过阈值就摘要、写一条压缩记录，用压缩后的历史提问；草稿结果说明还没入库，压缩后再接在末尾。
	asked, err := r.compactConversation(ctx, in, conversationID, caller, model, record, history)
	if err != nil {
		return RunResult{}, noRetry(err)
	}
	for _, note := range notes {
		asked = append(asked, ai.Message{Role: ai.RoleUser, Content: aiconversations.EventPrefix + note})
	}
	if len(asked) == 0 {
		return RunResult{}, nil
	}
	recalled := ""
	mem, memOK := r.memoryRunFor(in)
	if memOK {
		recalled = mem.recall(ctx, requestText(asked))
	}
	var rules settings.Rules
	if err := in.Tx(ctx, func(q *dbgen.Queries) error {
		var err error
		_, rules, err = settings.CurrentRules(ctx, q, in.StoreID, in.Now)
		return err
	}); err != nil {
		return RunResult{}, err
	}
	conversationGuard := ai.GuardConfig{
		Margin: time.Duration(rules.AIWrapUpMarginSeconds()) * time.Second,
		Budget: int64(rules.AIBudgetConversationCents()) * aiusage.CostPerCent, Cost: r.Limit.Cost, Clock: r.Clock,
		ReadOnly: func(name string) bool { return name == "memory_list" || name == "memory_read" },
		Mutates:  func(name string) bool { return name == "memory_write" || name == "memory_delete" },
	}
	subRunGuard := ai.GuardConfig{Budget: int64(rules.AIBudgetSubRunCents()) * aiusage.CostPerCent, Cost: r.Limit.Cost, Clock: r.Clock}
	chat := ai.NewChat(r.Registry, func() ai.Model { return model }, func() time.Time { return in.Now },
		func(ctx context.Context, caller ops.Caller, now time.Time) (time.Time, error) {
			var day time.Time
			err := in.Tx(ctx, func(q *dbgen.Queries) error {
				var err error
				day, err = settings.BusinessDate(ctx, q, caller.StoreID, now)
				return err
			})
			return day, err
		}).WithCallRecorder(record).WithStream(meter.Stream(conversationStream(conversationID, conversationRunID(in.Events)))).WithCompaction(r.Compaction).WithSleep(r.Sleep).WithRequestFilter(conversationRequest).
		WithArchive(toolArchive{tx: in.Tx, tenantID: in.TenantID, storeID: in.StoreID, conversationID: &conversationID, now: in.Now}).
		WithDelegate(r.classifierModel(in), subRunStore{tx: in.Tx, tenantID: in.TenantID, storeID: in.StoreID, conversationID: &conversationID, now: in.Now}).WithMCP(r.MCP, mcpArgsCheck(in.Tx, in.StoreID)).WithExtension(ai.Extension{
		Tools: conversationExtraTools, Guide: planGuidePrompt + memoryGuidePrompt, Memory: formatMemory(memory), Recalled: recalled,
		Call: conversationToolCall(conversationID, conversationRunID(in.Events), memoryTool{tx: in.Tx, inboxID: in.Inbox.ID, now: in.Now, eventID: runEventID(in.Events)}.call),
	})
	chat.WithGuard(conversationGuard, subRunGuard)
	answer, err := chat.Ask(ctx, caller, draftID, asked)
	meter.Save(ctx, aiusage.Tx(in.Tx), r.logger(), aiusage.Turn{TenantID: in.TenantID, StoreID: in.StoreID, ConversationID: conversationID, StartedAt: in.Now, OK: err == nil})
	if err != nil {
		return RunResult{}, noRetry(err)
	}
	staffID := *in.Inbox.StaffID
	// stored 记下回答是否真的存进了对话：员工撤回了话或会话没了，回答丢弃，也就不从里面提取记忆。
	stored := false
	draftIDs := make([]uuid.UUID, len(answer.Drafts))
	for i, view := range answer.Drafts {
		draftIDs[i] = view.ID
	}
	result := RunResult{DraftIDs: draftIDs, Commit: func(ctx context.Context, q *dbgen.Queries) error {
		// 和撤回、删除互斥：先锁会话，再确认这批话还在。
		if _, err := q.LockAIConversation(ctx, dbgen.LockAIConversationParams{StoreID: in.StoreID, StaffID: staffID, ID: conversationID}); errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		// 草稿结果说明先存：员工撤回自己的话只丢回答，不能让模型以后不知道这张草稿已经处理。
		for _, note := range notes {
			if err := addConversationNote(ctx, q, in.TenantID, in.StoreID, conversationID, note, in.Now); err != nil {
				return err
			}
		}
		if len(messages) > 0 {
			rows, err := q.ListAIConversationMessagesByIDs(ctx, dbgen.ListAIConversationMessagesByIDsParams{
				StoreID: in.StoreID, ConversationID: conversationID, Ids: messages,
			})
			if err != nil {
				return err
			}
			if len(rows) < len(messages) {
				return nil
			}
		}
		if !hasChat && strings.TrimSpace(answer.Reply) == "" && len(answer.Drafts) == 0 {
			return nil
		}
		_, err := aiconversations.AddAssistantMessage(ctx, q, caller, conversationID, in.Now, answer)
		stored = err == nil
		return err
	}}
	if memOK {
		extract := mem.afterSave(roundText(memoryRound{words: words, drafts: outcomes}))
		result.AfterSave = func(ctx context.Context) {
			if stored {
				extract(ctx)
			}
		}
	}
	return result, nil
}

// conversationStream 把这次运行的增量事件发给这个会话的流式订阅者；没人订阅就丢掉。
func conversationStream(conversationID uuid.UUID, runID string) ai.StreamFunc {
	return func(event ai.StreamEvent) {
		aiconversations.PublishStream(conversationID, aiconversations.StreamEvent{Kind: string(event.Kind), Text: event.Text, RunID: runID})
	}
}

// conversationExtraTools 是员工对话在记忆工具之后多给模型的工具：计划清单。
var conversationExtraTools = append(slices.Clone(memoryTools), planUpdateTool)

// conversationToolCall 执行员工对话的扩展工具：plan_update 成功后把整份清单发到流里（出错的那次不发），其余交给记忆工具。
func conversationToolCall(conversationID uuid.UUID, runID string, memory func(ctx context.Context, name, args string) (json.RawMessage, error)) func(ctx context.Context, name, args string) (json.RawMessage, error) {
	return func(ctx context.Context, name, args string) (json.RawMessage, error) {
		if name != planUpdateName {
			return memory(ctx, name, args)
		}
		result, err := planUpdate(args)
		if err != nil {
			return nil, err
		}
		aiconversations.PublishStream(conversationID, aiconversations.StreamEvent{Kind: aiconversations.StreamPlan, Text: string(result), RunID: runID})
		return result, nil
	}
}

// requestText 是员工这一次说的话（最后一条员工的 user 消息）加上随后转来的草稿结果说明，用来召回记忆。
func requestText(asked []ai.Message) string {
	start := len(asked)
	for i := len(asked) - 1; i >= 0; i-- {
		if asked[i].Role == ai.RoleUser {
			start = i
			if conversationRequest(asked[i]) {
				break
			}
		}
	}
	var parts []string
	for _, m := range asked[min(start, len(asked)):] {
		if m.Role == ai.RoleUser {
			parts = append(parts, m.Content)
		}
	}
	return strings.Join(parts, "\n")
}

// compactConversation 照共用的压缩函数判断这个会话的历史要不要压缩；要压缩就在会话消息表写一条压缩记录，
// 返回发给模型的历史（压缩后的，或原样）。摘要调用失败、历史又超过阈值时返回 ai.ErrCompactionFailed，这次提问不发；
// 写记录失败只记日志：这次照用压缩后的历史，下一次提问会再压缩一次。
func (r *Runner) compactConversation(ctx context.Context, in RunInput, conversationID uuid.UUID, caller ops.Caller, model ai.Model, record ai.CallRecorder, history aiconversations.History) ([]ai.Message, error) {
	compactor := ai.Compactor{
		Config: r.Compaction, Model: model, Record: record, Request: conversationRequest,
		Meta: ai.ModelCall{TenantID: in.TenantID, StoreID: in.StoreID, InboxID: &in.Inbox.ID, CalledAt: in.Now},
	}
	tools := append(r.Registry.ChatTools(caller), conversationExtraTools...)
	compacted, compaction, err := compactor.Compact(ctx, history.Messages, tools)
	if err != nil {
		return nil, err
	}
	if compaction == nil {
		return compacted, nil
	}
	err = in.Tx(ctx, func(q *dbgen.Queries) error {
		// 和撤回、删除互斥：先锁会话，再确认被摘要的原文还在，摘要才不会留下已撤回的话。
		if _, err := q.LockAIConversation(ctx, dbgen.LockAIConversationParams{StoreID: in.StoreID, StaffID: caller.StaffID, ID: conversationID}); errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		firstKept := history.Ordinals[compaction.FirstKept]
		// 撤回删掉序号不小于某条的全部消息：被摘要的原文里序号最大的那条和第一条保留的消息都还在，就说明没有哪条被撤回。
		newestSummarized := slices.Max(history.Ordinals[:compaction.FirstKept])
		count, err := q.CountAIConversationOrdinals(ctx, dbgen.CountAIConversationOrdinalsParams{
			StoreID: in.StoreID, ConversationID: conversationID, Ordinals: []int64{firstKept, newestSummarized},
		})
		if err != nil {
			return err
		}
		if count < 2 {
			return nil
		}
		_, err = q.AddAIConversationCompaction(ctx, dbgen.AddAIConversationCompactionParams{
			TenantID: in.TenantID, StoreID: in.StoreID, ConversationID: conversationID,
			Content: compaction.Summary, FirstKeptOrdinal: &firstKept, CreatedAt: timestamp(in.Now),
		})
		return err
	})
	if err != nil {
		r.logger().Warn("store ai: save conversation compaction failed", "err", err, "conversation_id", conversationID)
	}
	return compacted, nil
}

// conversationRequest 判断员工对话里哪条 user 消息算「当前请求」：员工的话算，系统转来的草稿结果说明不算。
func conversationRequest(m ai.Message) bool {
	return !strings.HasPrefix(m.Content, aiconversations.EventPrefix)
}

func (r *Runner) conversationModel(in RunInput) ai.Model {
	if r.Model == nil {
		return nil
	}
	return r.gate(r.Model(), in)
}

// gate 给模型包上每日花费上限的检查（见 Runner.Limit）；没配上限检查或没有模型时原样返回。
// 所有取模型的地方都经过它：Run、conversationModel、classifierModel。
func (r *Runner) gate(model ai.Model, in RunInput) ai.Model {
	if r.Limit == nil || model == nil {
		return model
	}
	return r.Limit.Model(model, aiusage.Tx(in.Tx), in.StoreID)
}

func (r *Runner) logger() *slog.Logger {
	if r.Logger != nil {
		return r.Logger
	}
	return slog.Default()
}

// conversationPayload 是员工对话事件载荷里用到的字段。
type conversationPayload struct {
	MessageID uuid.UUID  `json:"message_id"`
	DraftID   *uuid.UUID `json:"draft_id"`
	Outcome   string     `json:"outcome"`
	Reason    string     `json:"reason"`
}

// resolvedNote 是一条 draft_resolved 事件对应的草稿处理结果说明。
func resolvedNote(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, event dbgen.AiInboxEvent) (string, error) {
	var payload conversationPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return "", err
	}
	return draftNote(ctx, q, storeID, payload.DraftID, payload.Outcome, payload.Reason)
}

// resolvedOutcome 是一条 draft_resolved 事件给记忆提取看的结果（不含草稿摘要和执行结果）。
func resolvedOutcome(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, event dbgen.AiInboxEvent) (draftOutcome, error) {
	var payload conversationPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return draftOutcome{}, err
	}
	return draftOutcomeFor(ctx, q, storeID, payload.DraftID, payload.Outcome, payload.Reason)
}

// draftNote 是放进对话历史的一句草稿处理结果说明；草稿读不到时只说「草稿」。
// 确认了的草稿带上每一步的操作名、结果编号和状态（组合草稿按步编号，单张草稿只有一步），模型靠它接着做下一步。
func draftNote(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, draftID *uuid.UUID, outcome, reason string) (string, error) {
	summary := "草稿"
	results := ""
	if draftID != nil {
		draft, err := q.GetDraft(ctx, dbgen.GetDraftParams{StoreID: storeID, ID: *draftID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		if err == nil && strings.TrimSpace(draft.Summary) != "" {
			summary = "草稿「" + truncateRunes(strings.TrimSpace(draft.Summary), maxNoteSummaryRunes) + "」"
		}
		if err == nil && outcome == "confirmed" {
			if results, err = resultFacts(ctx, q, storeID, draft); err != nil {
				return "", err
			}
		}
	}
	if outcome == "confirmed" {
		return summary + "已确认" + results, nil
	}
	if outcome == OutcomeExpired {
		return summary + "已过期，没人处理", nil
	}
	if reason = strings.TrimSpace(reason); reason != "" {
		return summary + "被拒绝，原因：" + reason, nil
	}
	return summary + "被拒绝", nil
}

// resultFacts 是确认后各步的执行结果说明：「。执行结果：第 1 步 open_order 结果编号 … 状态 …；…」；单张草稿不写步号。
func resultFacts(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, draft dbgen.AiDraft) (string, error) {
	steps, err := drafts.ResultSteps(ctx, q, storeID, draft)
	if err != nil {
		return "", err
	}
	parts := make([]string, 0, len(steps))
	for _, step := range steps {
		part := step.Operation
		if draft.Operation == ops.ComposeDraft {
			part = fmt.Sprintf("第 %d 步 %s", step.Seq, step.Operation)
		}
		if len(step.Facts.IDs) > 0 {
			part += " 结果编号 " + strings.Join(step.Facts.IDs, "、")
		}
		if len(step.Facts.Statuses) > 0 {
			part += " 状态 " + strings.Join(step.Facts.Statuses, "、")
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return "", nil
	}
	return "。执行结果：" + strings.Join(parts, "；"), nil
}
