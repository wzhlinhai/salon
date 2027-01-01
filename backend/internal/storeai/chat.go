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
	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/privacy"

	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/auth"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeskills"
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
	// AttachmentIDs 是先用附件接口传好的图片和文件；修改一句话时，原来那句带的附件由后端接过来，不用再传。
	AttachmentIDs []uuid.UUID `json:"attachment_ids,omitempty" doc:"随这句话发的附件编号，按显示顺序，最多 4 个"`
	Skill         string      `json:"skill,omitempty" doc:"员工选的技能名（list_ai_skills 的 name）：AI 先读它再办；修改一句话时不填就沿用原来的"`
	DraftID       *uuid.UUID  `json:"draft_id,omitempty" doc:"人点了「修改」的那张草稿；本次对话只允许改这张和本次新起草的"`
	// ReplaceMessageID 不为空就是「修改」：先删掉这句和之后的消息，再发这句，一次提交里完成。
	ReplaceMessageID *uuid.UUID            `json:"replace_message_id,omitempty" format:"uuid" doc:"修改自己说过的一句话：这句和之后的消息换成这次发的；要带 conversation_id，AI 还在处理时不能改"`
	Context          *aibriefs.PageContext `json:"context,omitempty" doc:"员工说这句话时页面的焦点（工单 #616）；只是提示，后端按调用者权限重新查"`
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
			return sendAIMessage(ctx, env, r, in, aiConfigured)
		},
	})
	ops.Register(r, ops.Operation[StopAIConversationInput, StopAIConversationResult]{
		Name: "stop_ai_conversation", Summary: "停止本人 AI 对话里正在进行的回答；停止前已经办完的不撤回",
		Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone, Handle: stopAIConversation,
	})
	ops.Register(r, ops.Operation[ListAISkillsInput, AISkillList]{
		Name: "list_ai_skills", Summary: "列出 AI 对话里能选的技能：系统自带的和本店已批准的门店流程",
		Kind: ops.Read, Permission: ops.LoggedIn, AI: ops.AINone, Handle: listAISkills,
	})
	registerStaffTasks(r)
	r.SetDraftResolved(func(ctx context.Context, env ops.Env, id uuid.UUID, outcome, reason string) error {
		if err := DraftResolved(ctx, env.Q, env.Now, env.Caller.StoreID, id, outcome, reason); err != nil {
			return err
		}
		// 事件在提交后才对 worker 可见，所以叫醒放在提交之后。
		env.AfterCommit(Wake)
		return nil
	})
}

func sendAIMessage(ctx context.Context, env ops.Env, r *ops.Registry, in *SendAIMessageInput, aiConfigured func() bool) (*SendAIMessageResult, error) {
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
	draftID := in.DraftID
	attachments := slices.Clone(in.AttachmentIDs)
	intro := ""
	if in.Skill != "" {
		skill, err := chatSkill(ctx, env, in.Skill)
		if err != nil {
			return nil, err
		}
		intro = aiconversations.SkillIntro(skill)
	}
	if in.ReplaceMessageID != nil {
		if in.ConversationID == nil {
			return nil, ops.Rule("修改一句话时要指明它在哪个对话")
		}
		old, kept, err := aiconversations.ReplaceFrom(ctx, env, *in.ConversationID, *in.ReplaceMessageID, content)
		if err != nil {
			return nil, err
		}
		attachments = append(kept, attachments...)
		if intro == "" {
			intro = aiconversations.SentSkillIntro(old.Sent)
		}
		if editing == nil && old.Editing != nil {
			// 原来那句是在改一张草稿，改完的这句仍然是在改它。
			if sent, editing, draftID, err = keepDraftEditing(ctx, env, old, content); err != nil {
				return nil, err
			}
		}
	}
	if intro != "" {
		body := content
		if sent != nil {
			body = strings.TrimPrefix(*sent, aiconversations.SentSkillIntro(sent))
		}
		body = intro + body
		if err := aiconversations.ValidateContent(content, body); err != nil {
			return nil, &ops.ToolError{Messages: []string{err.Error()}}
		}
		sent = &body
	}
	conversation, err := aiconversations.OpenConversation(ctx, env.Q, caller, env.Now, in.ConversationID, content)
	if err != nil {
		return nil, err
	}
	pageContext, err := aibriefs.RenderPageContext(ctx, env, r, in.Context)
	if err != nil {
		return nil, err
	}
	message, err := aiconversations.AddUserMessage(ctx, env.Q, caller, conversation.ID, env.Now, content, sent, editing, pageContext)
	if err != nil {
		return nil, err
	}
	if err := aiconversations.SendAttachments(ctx, env, message.ID, attachments); err != nil {
		return nil, err
	}
	if err := emitChatMessage(ctx, env.Q, env.Now, caller, conversation.ID, inboxevent.ChatMessagePayload{MessageID: message.ID, DraftID: draftID}); err != nil {
		return nil, err
	}
	// 事件在提交后才对 worker 可见，所以叫醒放在提交之后；员工发话不必等下一次轮询。
	env.AfterCommit(Wake)
	return &SendAIMessageResult{ConversationID: conversation.ID, Title: conversation.Title, MessageID: message.ID}, nil
}

// keepDraftEditing 从被改掉的原话取回它在改的那张草稿，返回新话要带的 sent、editing 和草稿编号。
// sent 的前半句（「请修改草稿 …：」）留着，后面换成新内容；拼出来太长或原话对不上时只发新内容，草稿编号照带。
func keepDraftEditing(ctx context.Context, env ops.Env, old dbgen.AiConversationMessage, content string) (sent, editing *string, draftID *uuid.UUID, err error) {
	inbox, err := EnsureInbox(ctx, env.Q, env.Caller.StoreID, &env.Caller.StaffID)
	if err != nil {
		return nil, nil, nil, err
	}
	raw, err := env.Q.GetChatEventPayload(ctx, dbgen.GetChatEventPayloadParams{StoreID: env.Caller.StoreID, InboxID: inbox.ID, SourceKey: old.ID.String()})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil, err
	}
	if err == nil {
		payload, err := inboxevent.DecodePayload[inboxevent.ChatMessagePayload](raw)
		if err != nil {
			return nil, nil, nil, err
		}
		draftID = payload.DraftID
	}
	if old.Sent != nil {
		if intro, ok := strings.CutSuffix(*old.Sent, old.Content); ok && aiconversations.ValidateContent(content, intro+content) == nil {
			sent = aiconversations.TrimmedOrNil(intro + content)
		}
	}
	return sent, old.Editing, draftID, nil
}

// emitChatMessage 把已存进对话的一句话交给本人的收件箱处理。
func emitChatMessage(ctx context.Context, q *dbgen.Queries, now time.Time, caller ops.Caller, conversationID uuid.UUID, payload inboxevent.ChatMessagePayload) error {
	inbox, err := EnsureInbox(ctx, q, caller.StoreID, &caller.StaffID)
	if err != nil {
		return err
	}
	_, err = inboxevent.EmitTyped(ctx, q, now, EmitInput{
		TenantID: caller.TenantID, StoreID: caller.StoreID, InboxID: inbox.ID, Kind: EventChatMessage,
		SourceKey: payload.MessageID.String(), Subject: Subject{Kind: SubjectAIConversation, ID: conversationID},
	}, payload)
	return err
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
	_, err = inboxevent.EmitTyped(ctx, q, now, EmitInput{
		TenantID: conversation.TenantID, StoreID: storeID, InboxID: inbox.ID, Kind: EventDraftResolved,
		SourceKey: fmt.Sprintf("draft:%s:%s", draftID, outcome),
		Subject:   Subject{Kind: SubjectAIConversation, ID: conversation.ID},
	}, inboxevent.DraftResolvedPayload{DraftID: &draftID, Outcome: outcome, Reason: reason})
	return err
}

// announceConversationDone 在一组员工对话事件处理完（回答已存库，或失败说明已存、回答被丢弃）之后，
// 通知这个会话流式接口的订阅者：这次回答已有结果，重新取会话即可。必须在存库的事务提交之后调用；不是员工对话的组什么都不做。
// runErr 为空是成功（留下了草稿就是 drafts，否则 ok）；不为空是失败，reason 和存进对话的失败说明是同一句。
func announceConversationDone(group eventGroup, result RunResult, runErr error) {
	if !conversationGroup(group.subject) {
		return
	}
	info := aiconversations.StreamDoneInfo{RunID: conversationRunID(group.events), Outcome: aiconversations.OutcomeOK, ActionIDs: result.ActionIDs}
	switch {
	case runErr != nil:
		info.Outcome, info.Reason = aiconversations.OutcomeFailed, conversationFailureText(runErr)
	case len(result.DraftIDs) > 0:
		info.Outcome, info.DraftIDs = aiconversations.OutcomeDrafts, result.DraftIDs
	}
	aiconversations.NewTurnStream(group.subject.ID, info.RunID).Done(info)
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
	return event.Kind == EventChatMessage || event.Kind == EventDraftResolved || event.Kind == EventEscalationResolved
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

// recordFailures 处理刚置为 failed 的事件：员工对话的事件往对话里存一条失败说明（每个对话一条），
// 同批的草稿结果说明先存（会话未归档时），不通知老板；其余事件照 405b 通知老板。必须和置 failed 的更新在同一个事务里调用。
func recordFailures(ctx context.Context, q *dbgen.Queries, now time.Time, failed []dbgen.AiInboxEvent, reason string, runErr error) error {
	var others []dbgen.AiInboxEvent
	seen := map[uuid.UUID]bool{}
	for _, event := range failed {
		if aimemory.IsNightlyEvent(event) || aiAlertEvent(event) {
			// 夜间整理和 AI 告警检查失败只在 AI 运行记录里看（事件失败原因和结束原因），不打扰老板。
			continue
		}
		if !isConversationEvent(event) {
			others = append(others, event)
			continue
		}
		if err := notifyStaffTask(ctx, q, now, event, false); err != nil {
			return err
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
				turn := aiconversations.Turn{TenantID: conversation.TenantID, StoreID: conversation.StoreID, StaffID: conversation.StaffID, ConversationID: conversation.ID, Now: now}
				if err := turn.AddNote(ctx, q, note); err != nil {
					return err
				}
			}
		}
		if _, err := aiconversations.AddFailureMessage(ctx, q, conversation.TenantID, conversation.StoreID, conversation.ID, event.ID, now, conversationFailureText(runErr)); err != nil {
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
// 运行期间员工补充的话在下一次调模型前接进来，和首批话一起算；员工点了停止就存「已停止」，写明停止前办了什么。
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
	turn := aiconversations.Turn{TenantID: in.TenantID, StoreID: in.StoreID, StaffID: *in.Inbox.StaffID, ConversationID: conversationID, Now: in.Now}
	var (
		caller   ops.Caller
		batch    conversationBatch
		history  aiconversations.History
		memory   aimemory.AlwaysMemory
		skip     bool
		stopped  bool
		latestAt time.Time
	)
	for _, event := range in.Events {
		if event.CreatedAt.Time.After(latestAt) {
			latestAt = event.CreatedAt.Time
		}
	}
	stop, unwatch := conversationStops.watch(conversationID, latestAt)
	defer unwatch()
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
		if memory, err = aimemory.LoadAlwaysMemory(ctx, q, in.Inbox.ID); err != nil {
			return err
		}
		if batch, err = readConversationEvents(ctx, q, in.StoreID, in.Events); err != nil {
			return err
		}
		if conversation.StoppedAt.Valid && !latestAt.After(conversation.StoppedAt.Time) {
			stopped = true
			return nil
		}
		upTo := int64(0)
		if len(batch.messages) > 0 {
			rows, err := q.ListAIConversationMessagesByIDs(ctx, dbgen.ListAIConversationMessagesByIDsParams{
				StoreID: in.StoreID, ConversationID: conversationID, Ids: batch.messages,
			})
			if err != nil {
				return err
			}
			if len(rows) == 0 && len(batch.notes) == 0 {
				skip = true
				return nil
			}
			for _, row := range rows {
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
	run := conversationRun{turn: turn, caller: caller, batch: batch, in: in}
	if stopped {
		return run.result(ai.Answer{}, true), nil
	}
	// 停止也要能打断压缩和召回，不只是回答本身。
	base := ctx
	ctx, release := ai.StopContext(base, stop)
	defer release()
	// 员工实时对话带交互优先级：上游熔断半开期即使已有后台探测在途，也不挡员工发话。
	ctx = ai.WithInteractiveCircuitPriority(ctx)
	// 员工自己的话也照常去标识（#726）：历史、回答、草稿结果说明、工具结果、摘要全部经同一去标识点发给外部模型。
	model = r.deidentify(model, in)
	// 量这次运行的延迟（首个回复文字、整次时长、模型调用次数），结束时写一行 ai_chat_turns。
	meter := aiusage.NewTurnMeter()
	record := meter.Recorder(aiusage.TxRecorder(aiusage.Tx(in.Tx), r.logger()))
	// 跨提问的压缩：历史超过阈值就摘要、写一条压缩记录，用压缩后的历史提问；草稿结果说明还没入库，压缩后再接在末尾。
	asked, err := r.compactConversation(ctx, in, turn, caller, model, record, history)
	if ai.Stopped(ctx) {
		return run.result(ai.Answer{}, true), nil
	}
	if err != nil {
		return RunResult{}, noRetry(err)
	}
	for _, note := range batch.notes {
		asked = append(asked, ai.Message{Role: ai.RoleUser, Content: aiconversations.EventPrefix + note})
	}
	if len(asked) == 0 {
		return RunResult{}, nil
	}
	recalled := ""
	if r.classifierModel(in) != nil {
		recalled = aimemory.Recall(ctx, aimemory.RecallConfig{Tx: in.Tx, InboxID: in.Inbox.ID, Now: in.Now, Logger: r.logger()}, requestText(asked))
	}
	var rules settings.Rules
	var approvedSkills []ai.Skill
	// 从这里起停止由 Ask 自己处理：它会让正在执行的写操作做完。
	ctx = ai.WithInteractiveCircuitPriority(base)
	if err := in.Tx(ctx, func(q *dbgen.Queries) error {
		var err error
		_, rules, err = settings.CurrentRules(ctx, q, in.StoreID, in.Now)
		if err != nil {
			return err
		}
		approvedSkills, err = storeskills.LoadApproved(ctx, q, in.StoreID)
		return err
	}); err != nil {
		return RunResult{}, err
	}
	var connected []platformconn.Platform
	if r.Browse != nil {
		if connected, err = r.Browse.Connected(ctx, in.TenantID, in.StoreID); err != nil {
			return RunResult{}, err
		}
	}
	stream := turn.Stream(conversationRunID(in.Events))
	chat := NewConversationChat(ConversationChatDeps{
		Registry: r.Registry, Model: model,
		Now: func() time.Time { return in.Now }, Tx: in.Tx, TenantID: in.TenantID, StoreID: in.StoreID,
		ConversationID: conversationID, InboxID: in.Inbox.ID, RunID: conversationRunID(in.Events), EventID: aimemory.RunEventID(in.Events),
		Rules: rules, Cost: r.Limit.Cost, Clock: r.Clock,
		Record: record, ToolRecord: ai.NewTxToolCallRecorder(in.Tx, r.logger()), Stream: meter.Stream(stream.Event),
		Compaction: r.Compaction, Sleep: r.Sleep, MCP: r.MCP, Memory: memory, Recalled: recalled, Analysis: r.Analysis, Off: r.ConstraintsOff,
		Browse: r.Browse, BrowseConnected: connected, BrowseGap: r.BrowseGap,
		Classifier:            NewDirectClassifier(in.Tx, r.classifierModel(in), in.TenantID, in.StoreID, in.Inbox.ID, in.Now),
		EscalateStaffID:       caller.StaffID,
		EnableKnowledgeSearch: true,
		ExtraSkills:           approvedSkills,
		SkillProposalStaffID:  caller.StaffID,
		TaskStaffID:           run.taskOwner(),
	})
	answer, err := chat.WithTrace(r.chatTraceWithOnlineEval(ctx, in, conversationID)).WithStop(stop).WithSteer(func(ctx context.Context) (ai.Steer, error) {
		return r.steerConversation(ctx, &run)
	}).Ask(ctx, caller, batch.draftID(), asked)
	halted := errors.Is(err, ai.ErrStopped)
	meter.Save(ctx, aiusage.Tx(in.Tx), r.logger(), aiusage.Turn{TenantID: in.TenantID, StoreID: in.StoreID, ConversationID: conversationID, StartedAt: in.Now, OK: err == nil || halted})
	if err != nil && !halted {
		return RunResult{}, noRetry(err)
	}
	return run.result(answer, halted), nil
}

// conversationBatch 是一批员工对话事件里的内容：员工的话（消息编号）、点了「修改」的草稿、草稿和升级的结果说明，以及定时任务到点的事件。
type conversationBatch struct {
	messages []uuid.UUID
	drafts   []uuid.UUID
	notes    []string
	tasks    []dbgen.AiInboxEvent
}

func readConversationEvents(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, events []dbgen.AiInboxEvent) (conversationBatch, error) {
	var batch conversationBatch
	for _, event := range events {
		switch event.Kind {
		case EventChatMessage:
			payload, err := inboxevent.DecodePayload[inboxevent.ChatMessagePayload](event.Payload)
			if err != nil {
				return conversationBatch{}, err
			}
			batch.messages = append(batch.messages, payload.MessageID)
			if payload.DraftID != nil {
				batch.drafts = append(batch.drafts, *payload.DraftID)
			}
			if payload.TaskTitle != "" {
				batch.tasks = append(batch.tasks, event)
			}
		case EventDraftResolved:
			note, err := resolvedNote(ctx, q, storeID, event)
			if err != nil {
				return conversationBatch{}, err
			}
			batch.notes = append(batch.notes, note)
		case EventEscalationResolved:
			batch.notes = append(batch.notes, escalationResolvedNote(event))
		}
	}
	return batch, nil
}

// draftID 是首批话里最后一张点了「修改」的草稿；没有时为 nil。
func (b conversationBatch) draftID() *uuid.UUID {
	if len(b.drafts) == 0 {
		return nil
	}
	return &b.drafts[len(b.drafts)-1]
}

// conversationRun 是一次员工对话运行到目前为止要一起存的东西；batch 随中途补充的话变长。
type conversationRun struct {
	in     RunInput
	turn   aiconversations.Turn
	caller ops.Caller
	batch  conversationBatch
	// steered 是中途补充进来的员工的话。
	steered []uuid.UUID
}

// taskOwner 是这次运行里能建定时任务的员工；只由定时任务触发的运行返回空：任务自己不能再建任务。
func (c *conversationRun) taskOwner() uuid.UUID {
	if len(c.batch.messages) == len(c.batch.tasks) {
		return uuid.Nil
	}
	return c.caller.StaffID
}

// steerConversation 取员工在这次回答进行中补充的话和新到的草稿结果，记进这次运行，并返回要接到历史末尾的消息。
// 首批话已被撤回时不取：这次回答注定要丢，新的话留给下一次运行。取事件出错只记日志，话留给下一次运行。
func (r *Runner) steerConversation(ctx context.Context, run *conversationRun) (ai.Steer, error) {
	in, turn := run.in, run.turn
	if in.FollowUp == nil {
		return ai.Steer{}, nil
	}
	intact, err := conversationMessagesExist(ctx, in, turn.ConversationID, run.batch.messages)
	if err != nil {
		return ai.Steer{}, err
	}
	if intact < len(run.batch.messages) {
		return ai.Steer{}, nil
	}
	events, err := in.FollowUp(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.logger().Error("store ai: take steering messages", "conversation_id", turn.ConversationID, "err", err)
		}
		return ai.Steer{}, nil
	}
	if len(events) == 0 {
		return ai.Steer{}, nil
	}
	var steer ai.Steer
	err = in.Tx(ctx, func(q *dbgen.Queries) error {
		added, err := readConversationEvents(ctx, q, in.StoreID, events)
		if err != nil {
			return err
		}
		rows, err := q.ListAIConversationMessagesByIDs(ctx, dbgen.ListAIConversationMessagesByIDsParams{
			StoreID: in.StoreID, ConversationID: turn.ConversationID, Ids: added.messages,
		})
		if err != nil {
			return err
		}
		// 排队时就被撤回的话不在表里，跳过。
		added.messages = added.messages[:0]
		for _, row := range rows {
			added.messages = append(added.messages, row.ID)
			// 回答排在它回应的话后面。
			if row.CreatedAt.Time.After(run.turn.Now) {
				run.turn.Now = row.CreatedAt.Time
			}
		}
		messages, err := aiconversations.MessagesFromRows(ctx, q, in.StoreID, rows)
		if err != nil {
			return err
		}
		steer = ai.Steer{Messages: messages, DraftIDs: added.drafts}
		for _, note := range added.notes {
			steer.Messages = append(steer.Messages, ai.Message{Role: ai.RoleUser, Content: aiconversations.EventPrefix + note})
		}
		run.steered = append(run.steered, added.messages...)
		run.batch.messages = append(run.batch.messages, added.messages...)
		run.batch.notes = append(run.batch.notes, added.notes...)
		run.batch.tasks = append(run.batch.tasks, added.tasks...)
		return nil
	})
	return steer, err
}

func conversationMessagesExist(ctx context.Context, in RunInput, conversationID uuid.UUID, ids []uuid.UUID) (int, error) {
	var count int
	err := in.Tx(ctx, func(q *dbgen.Queries) error {
		rows, err := q.ListAIConversationMessagesByIDs(ctx, dbgen.ListAIConversationMessagesByIDsParams{StoreID: in.StoreID, ConversationID: conversationID, Ids: ids})
		count = len(rows)
		return err
	})
	return count, err
}

// result 是这次运行的保存结果：回答、同批的草稿结果说明和定时任务的提醒在一个事务里存。
func (c *conversationRun) result(answer ai.Answer, stopped bool) RunResult {
	in, turn, batch := c.in, c.turn, c.batch
	draftIDs := make([]uuid.UUID, len(answer.Drafts))
	for i, view := range answer.Drafts {
		draftIDs[i] = view.ID
	}
	actionIDs := make([]uuid.UUID, len(answer.Actions))
	for i, view := range answer.Actions {
		actionIDs[i] = view.ID
	}
	return RunResult{DraftIDs: draftIDs, ActionIDs: actionIDs, Commit: func(ctx context.Context, q *dbgen.Queries) error {
		hasChat := len(batch.messages) > 0
		if stopped {
			answer.Reply = stoppedText(answer)
			said, at, err := stoppedReplySaved(ctx, q, turn)
			if err != nil {
				return err
			}
			turn.Now = at
			if said && len(answer.Drafts) == 0 && len(answer.Actions) == 0 {
				// 停止前排着队的话：上一次运行已经存过「已停止」，不再重复说一遍。
				hasChat, answer.Reply = false, ""
			}
		}
		saved, err := turn.CommitAnswer(ctx, q, aiconversations.CommitAnswerInput{
			Caller: c.caller, RunID: *aimemory.RunEventID(in.Events), Answer: answer,
			MessageIDs: batch.messages, HasChat: hasChat, Notes: batch.notes,
			AfterSave: func(ctx context.Context, q *dbgen.Queries, message dbgen.AiConversationMessage) error {
				return recordSkillLoads(ctx, q, message, answer.Skills)
			},
		})
		if err != nil {
			return err
		}
		if !saved && !stopped {
			return c.unanswered(ctx, q)
		}
		if saved && !stopped {
			for _, task := range batch.tasks {
				if err := notifyStaffTask(ctx, q, turn.Now, task, true); err != nil {
					return err
				}
			}
		}
		return nil
	}}
}

// unanswered 在回答没存成时检查中途补充的话：它们的事件已经并进这次运行、不会再有下一次，
// 只要还有一句留在对话里就报错，让员工看到失败说明，而不是一直没人回。
func (c *conversationRun) unanswered(ctx context.Context, q *dbgen.Queries) error {
	if len(c.steered) == 0 {
		return nil
	}
	rows, err := q.ListAIConversationMessagesByIDs(ctx, dbgen.ListAIConversationMessagesByIDsParams{
		StoreID: c.in.StoreID, ConversationID: c.turn.ConversationID, Ids: c.steered,
	})
	if err != nil || len(rows) == 0 {
		return err
	}
	return errors.New("store ai: the answer to steered messages was discarded")
}

// conversationExtraTools 是员工对话在记忆工具之后多给模型的工具：计划清单。
var conversationExtraTools = append(aimemory.Tools(), planUpdateTool)

// conversationToolCall 执行员工对话的扩展工具：plan_update 成功后把整份清单发到流里（出错的那次不发），其余交给记忆工具。
func conversationToolCall(conversationID uuid.UUID, runID string, memory func(ctx context.Context, name, args string) (json.RawMessage, error)) func(ctx context.Context, name, args string) (json.RawMessage, error) {
	stream := aiconversations.NewTurnStream(conversationID, runID)
	return func(ctx context.Context, name, args string) (json.RawMessage, error) {
		if name != planUpdateName {
			return memory(ctx, name, args)
		}
		result, err := planUpdate(args)
		if err != nil {
			return nil, err
		}
		stream.Plan(result)
		return result, nil
	}
}

// requestText 是员工这一次说的话（最后一条员工的 user 消息）加上随后转来的草稿结果说明，用来召回记忆；附件里的内容不算。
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
		if m.Role == ai.RoleUser && !ai.IsAttachment(m) {
			parts = append(parts, m.Content)
		}
	}
	return strings.Join(parts, "\n")
}

// compactConversation 照共用的压缩函数判断这个会话的历史要不要压缩；要压缩就在会话消息表写一条压缩记录，
// 返回发给模型的历史（压缩后的，或原样）。摘要调用失败、历史又超过阈值时返回 ai.ErrCompactionFailed，这次提问不发；
// 写记录失败只记日志：这次照用压缩后的历史，下一次提问会再压缩一次。
func (r *Runner) compactConversation(ctx context.Context, in RunInput, turn aiconversations.Turn, caller ops.Caller, model ai.Model, record ai.CallRecorder, history aiconversations.History) ([]ai.Message, error) {
	compactor := ai.Compactor{
		Config: r.Compaction, Model: model, Record: record, Request: conversationRequest,
		CompactionRules: r.Registry.CompactionRules(),
		Meta:            ai.ModelCall{TenantID: in.TenantID, StoreID: in.StoreID, InboxID: &in.Inbox.ID, CalledAt: in.Now},
	}
	loaded, _ := ai.SplitChatTools(r.Registry, caller, r.ConstraintsOff)
	tools := append(loaded, conversationTools(r.ConstraintsOff)...)
	compacted, compaction, err := compactor.Compact(ctx, history.Messages, tools)
	if err != nil {
		return nil, err
	}
	if compaction == nil {
		return compacted, nil
	}
	err = in.Tx(ctx, func(q *dbgen.Queries) error {
		return turn.SaveCompaction(ctx, q, history, compaction)
	})
	if err != nil {
		r.logger().Warn("store ai: save conversation compaction failed", "err", err, "conversation_id", turn.ConversationID)
	}
	return compacted, nil
}

// conversationRequest 判断员工对话里哪条 user 消息算「当前请求」：员工的话和到点的定时任务算，系统转来的草稿结果说明、页面上下文（#616）和附件不算。
// 直接执行认的授权更严，只有员工本轮自己说的话（aiconversations.StaffSpoke），定时任务不算。
func conversationRequest(m ai.Message) bool {
	return !strings.HasPrefix(m.Content, aiconversations.EventPrefix) && !strings.HasPrefix(m.Content, aiconversations.PagePrefix) && !ai.IsAttachment(m)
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

// resolvedNote 是一条 draft_resolved 事件对应的草稿处理结果说明。
func resolvedNote(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, event dbgen.AiInboxEvent) (string, error) {
	payload, err := inboxevent.DecodePayload[inboxevent.DraftResolvedPayload](event.Payload)
	if err != nil {
		return "", err
	}
	return draftNote(ctx, q, storeID, payload.DraftID, payload.Outcome, payload.Reason)
}

// draftNote 是放进对话历史的一句草稿处理结果说明；被拒绝的措辞要和 draftRejectedMark（memory_records.go）保持一致，夜间提炼靠它认出被拒绝的草稿。
// 草稿读不到时只说「草稿」。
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
			// 摘要里的完整手机号先按隐私规则打码；AI 通道（模型输入）永远看不到完整号码（ops.Caller.Has 对 AI 通道没有 FullPhone），
			// 有 customer.full_phone 的人通过 HTTP 重新读取会话/提醒时在读取端按权限还原（见 aiconversations 与 ops.go 的读取打码）。
			summary = "草稿「" + truncateRunes(strings.TrimSpace(privacy.MaskPhonesInText(draft.Summary)), maxNoteSummaryRunes) + "」"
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
		return summary + aiconversations.DraftRejectedMark + "，原因：" + reason, nil
	}
	return summary + aiconversations.DraftRejectedMark, nil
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
