package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
)

// EventDraftFeedback 是放进员工收件箱运行模型输入的草稿结果，不是收件箱事件：它存在 ai_draft_feedback，
// 写它不会让 worker 认领运行，只在同一对象上有真正的事件要处理时跟着带进去。
const EventDraftFeedback = inboxevent.EventDraftFeedback

// OutcomeExpired 是草稿到期没人处理的结果；它不是拒绝，没有原因。
const OutcomeExpired = "expired"

// conversationDraftExpired 把员工对话里起的草稿过期说明直接写进对话（会话已归档的跳过），不写收件箱事件、不调模型；
// 下次员工发话时，历史里按【草稿结果】带给模型。去重靠 ai_draft_feedback 的 (draft_id, outcome) 唯一。
func conversationDraftExpired(ctx context.Context, q *dbgen.Queries, now time.Time, conversation dbgen.AiConversation, inbox dbgen.AiInbox, draftID uuid.UUID) error {
	note, err := draftNote(ctx, q, conversation.StoreID, &draftID, OutcomeExpired, "")
	if err != nil {
		return err
	}
	inserted, err := insertFeedback(ctx, q, now, inbox, Subject{Kind: SubjectAIConversation, ID: conversation.ID}, draftID, OutcomeExpired, note, true)
	if err != nil || !inserted || conversation.ArchivedAt.Valid {
		return err
	}
	return aiconversations.Turn{TenantID: conversation.TenantID, StoreID: conversation.StoreID, StaffID: conversation.StaffID, ConversationID: conversation.ID, Now: now}.AddNote(ctx, q, note)
}

// reminderDraftResolved 处理不属于任何对话的草稿的结果：带 reminder_id 的（员工收件箱运行起的）在提醒话题下写一条给人看的跟进，
// 并记下结果，起草它的员工 AI 下次处理同一个对象时带进模型输入；没有 reminder_id 的什么都不写。
// 父条不是已发出（还排在汇总里没发的 queued，或已撤回）时只记结果、不写给人看的跟进。
func reminderDraftResolved(ctx context.Context, q *dbgen.Queries, now time.Time, storeID, draftID uuid.UUID, outcome, reason string) error {
	draft, err := q.GetDraft(ctx, dbgen.GetDraftParams{StoreID: storeID, ID: draftID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && draft.ReminderID == nil) {
		return nil
	}
	if err != nil {
		return err
	}
	// 先对这个对象拿咨询锁（和写入、撤回提醒串行），再读父条，状态才不会在判断和写之间变。
	// 草稿行此时已被确认/拒绝/扫描路径锁着；attachDrafts 先拿咨询锁再更新草稿行，但只更新 reminder_id 为空的行，
	// 这里的草稿 reminder_id 非空，它碰不到，所以两边不会互等。
	probe, err := q.GetOutboxByID(ctx, dbgen.GetOutboxByIDParams{StoreID: storeID, ID: *draft.ReminderID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := q.LockOutboxSubject(ctx, dbgen.LockOutboxSubjectParams{
		StoreID: storeID, SubjectKind: probe.SubjectKind, SubjectID: probe.SubjectID,
	}); err != nil {
		return err
	}
	parent, err := q.GetOutboxByID(ctx, dbgen.GetOutboxByIDParams{StoreID: storeID, ID: probe.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	inbox, err := EnsureInbox(ctx, q, storeID, &draft.Initiator)
	if err != nil {
		return err
	}
	note, err := draftNote(ctx, q, storeID, &draftID, outcome, reason)
	if err != nil {
		return err
	}
	inserted, err := insertFeedback(ctx, q, now, inbox, Subject{Kind: parent.SubjectKind, ID: parent.SubjectID}, draftID, outcome, note, false)
	if err != nil || !inserted || parent.Status != "sent" {
		return err
	}
	_, err = q.InsertSentReply(ctx, dbgen.InsertSentReplyParams{
		TenantID: parent.TenantID, StoreID: storeID, RecipientID: parent.RecipientID,
		SubjectKind: parent.SubjectKind, SubjectID: parent.SubjectID, ParentID: &parent.ID,
		Body: followUpBody(privacy.MaskPhonesInText(draft.Summary), outcome, reason), At: timestamp(now),
	})
	return err
}

// followUpBody 是提醒话题下给人看的一行跟进：草稿摘要加处理结果；确认人不一定是店长，所以不写人。
func followUpBody(summary, outcome, reason string) string {
	text := "草稿"
	if summary = strings.TrimSpace(summary); summary != "" {
		text = "草稿「" + truncateRunes(summary, maxNoteSummaryRunes) + "」"
	}
	switch outcome {
	case "confirmed":
		return text + "已确认"
	case OutcomeExpired:
		return text + "已过期，没人处理"
	}
	if reason = strings.TrimSpace(reason); reason != "" {
		return text + "已拒绝：" + reason
	}
	return text + "已拒绝"
}

// insertFeedback 记一条草稿结果，返回是不是新写入（同一草稿同一结果已有就不写）。delivered 为真时记为已带过，不再放进模型输入。
func insertFeedback(ctx context.Context, q *dbgen.Queries, now time.Time, inbox dbgen.AiInbox, subject Subject, draftID uuid.UUID, outcome, note string, delivered bool) (bool, error) {
	arg := dbgen.InsertDraftFeedbackParams{
		TenantID: inbox.TenantID, StoreID: inbox.StoreID, DraftID: draftID, Outcome: outcome, InboxID: inbox.ID,
		SubjectKind: subject.Kind, SubjectID: subject.ID, Note: note, CreatedAt: timestamp(now),
	}
	if delivered {
		arg.DeliveredAt = timestamp(now)
	}
	_, err := q.InsertDraftFeedback(ctx, arg)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// feedbackTips 是跟在草稿结果后面、告诉模型怎么接的一句话；过期不是拒绝，所以单独一句。
var feedbackTips = map[string]string{
	"confirmed":    "已经办好，按执行结果接着做下一步（如果有）。",
	"rejected":     "按拒绝原因调整或先问清楚，不要重复起草同一张。",
	OutcomeExpired: "没人处理，到期作废；事情还要办的话重新起草。",
}

// draftFeedbackEvents 取这位员工的收件箱在当前会话对象上还没带过的草稿结果，做成交给模型的事件
// （编号是结果行的编号，续跑时靠它和事件一样去重）。只在这批里有真正要处理的事件时才带；本次运行已经取过的不再取；
// 没有对象的会话（汇总）不带。已带过的标记由保存运行结果的事务写（RunResult.DraftFeedback）。
func (rc *runContext) draftFeedbackEvents(ctx context.Context, q *dbgen.Queries, kept []dbgen.AiInboxEvent) ([]dbgen.AiInboxEvent, error) {
	session := rc.in.Session
	if len(kept) == 0 || session.SubjectKind == nil || session.SubjectID == nil {
		return nil, nil
	}
	rows, err := q.ListUndeliveredDraftFeedback(ctx, dbgen.ListUndeliveredDraftFeedbackParams{
		StoreID: rc.in.StoreID, InboxID: rc.in.Inbox.ID, SubjectKind: *session.SubjectKind, SubjectID: *session.SubjectID,
	})
	if err != nil {
		return nil, err
	}
	var out []dbgen.AiInboxEvent
	for _, row := range rows {
		if slices.Contains(rc.feedbackIDs, row.ID) {
			continue
		}
		payload, err := json.Marshal(map[string]any{
			"draft_id": row.DraftID, "outcome": row.Outcome, "note": row.Note, "tip": feedbackTips[row.Outcome],
		})
		if err != nil {
			return nil, err
		}
		rc.feedbackIDs = append(rc.feedbackIDs, row.ID)
		out = append(out, dbgen.AiInboxEvent{
			TenantID: row.TenantID, StoreID: row.StoreID, ID: row.ID, InboxID: row.InboxID, Kind: EventDraftFeedback,
			SubjectKind: session.SubjectKind, SubjectID: session.SubjectID, Payload: payload, Status: "running", CreatedAt: row.CreatedAt,
		})
	}
	return out, nil
}
