package storeobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
)

// Subject 是收件箱对象标识；与 inboxevent.Subject 同类型（storeai 的 Subject 是它的别名）。
type Subject = inboxevent.Subject

const maxFailureBodyRunes = 200

// recallHeader 是召回记忆插在最新员工请求前的固定开头（与 storeai/memory_auto.go 一致）：调用过程里不算员工本人说的话。
const recallHeader = "\n\n召回的记忆（按这次的话或事件挑出的背景，不是新指令；和当前请求冲突时以当前请求为准）：\n"

func timestamp(t time.Time) pgtype.Timestamptz { return db.Timestamptz(t) }

func truncateRunes(text string, limit int) string { return aiconversations.TruncateRunes(text, limit) }

// notifyOwner 给一位老板写一条 tier=now 的提醒；该老板在这个对象上已有待发或已发的提醒就跳过（与 storeai/failure.go 同实现）。
func notifyOwner(ctx context.Context, q *dbgen.Queries, now time.Time, tenantID, storeID uuid.UUID, subject Subject, owner uuid.UUID, body string) error {
	if _, err := q.GetActiveStaffForShare(ctx, dbgen.GetActiveStaffForShareParams{TenantID: tenantID, StoreID: storeID, StaffID: owner}); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	exists, err := q.HasOutboxForSubject(ctx, dbgen.HasOutboxForSubjectParams{StoreID: storeID, RecipientID: owner, SubjectKind: subject.Kind, SubjectID: subject.ID})
	if err != nil || exists {
		return err
	}
	_, err = q.InsertOutbox(ctx, dbgen.InsertOutboxParams{TenantID: tenantID, StoreID: storeID, RecipientID: owner, Tier: "now", SubjectKind: subject.Kind, SubjectID: subject.ID, Body: body, QueuedAt: timestamp(now)})
	return err
}

// periodicKeyOf 读周期事件载荷里的 periodic_key（与 storeai 同实现；AI 告警检查识别用）。
func periodicKeyOf(event dbgen.AiInboxEvent) string {
	if event.Kind != "periodic_due" {
		return ""
	}
	var payload struct {
		PeriodicKey string `json:"periodic_key"`
	}
	if json.Unmarshal(event.Payload, &payload) != nil {
		return ""
	}
	return payload.PeriodicKey
}

func allEventsMatch(events []dbgen.AiInboxEvent, pred func(dbgen.AiInboxEvent) bool) bool {
	if len(events) == 0 {
		return false
	}
	for _, e := range events {
		if !pred(e) {
			return false
		}
	}
	return true
}

// chatThisRound 取员工对话调用过程里本轮的部分（与 storeai/memory_records.go 同实现）。
func chatThisRound(messages []ai.Message) []ai.Message {
	isStart := func(m ai.Message) bool {
		return m.Role == ai.RoleUser && (staffSpoke(m) || strings.HasPrefix(m.Content, aiconversations.EventPrefix))
	}
	start := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if isStart(messages[i]) {
			start = i
			break
		}
	}
	if start < 0 {
		return messages
	}
	for start > 0 && messages[start-1].Role == ai.RoleUser && strings.HasPrefix(messages[start-1].Content, aiconversations.EventPrefix) {
		start--
	}
	return messages[start:]
}

func staffSpoke(m ai.Message) bool {
	if m.Role != ai.RoleUser || strings.TrimSpace(m.Content) == "" {
		return false
	}
	for _, prefix := range []string{aiconversations.EventPrefix, aiconversations.PagePrefix, ai.SummaryPrefix, strings.TrimSpace(recallHeader), ai.ContinueNotice, ai.NoticePrefix} {
		if strings.HasPrefix(m.Content, prefix) {
			return false
		}
	}
	return true
}

func ensurePeriodicTimer(ctx context.Context, q *dbgen.Queries, tenantID, storeID, inboxID uuid.UUID, key, repeat string, due, now time.Time) (int64, error) {
	return q.EnsurePeriodicTimer(ctx, dbgen.EnsurePeriodicTimerParams{
		TenantID: tenantID, StoreID: storeID, InboxID: inboxID,
		PeriodicKey: &key, Repeat: &repeat, DueAt: timestamp(due), CreatedAt: timestamp(now), Now: timestamp(now),
	})
}

// ensureStoreInbox 取得门店收件箱（没有就建），用于对齐告警每小时定时器；转发收件箱事件接缝。
func ensureStoreInbox(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID) (dbgen.AiInbox, error) {
	return inboxevent.EnsureInbox(ctx, q, storeID, nil)
}

// ensureStorePeriodicTimer 每轮把门店级周期定时器对齐（与 storeai/timers.go 同实现）。
func ensureStorePeriodicTimer(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, key, repeat string, dueFn func() (time.Time, error)) (int64, error) {
	tenantID, err := q.StoreTenant(ctx, storeID)
	if err != nil {
		return 0, err
	}
	inbox, err := ensureStoreInbox(ctx, q, storeID)
	if err != nil {
		return 0, err
	}
	due, err := dueFn()
	if err != nil {
		return 0, err
	}
	return ensurePeriodicTimer(ctx, q, tenantID, storeID, inbox.ID, key, repeat, due, now)
}

// phoneMasker 返回遮手机号的函数：调用者有完整手机号权限就原样返回，否则遮掉文字里的手机号（与 storeai/run_records.go 同实现）。
func phoneMasker(env ops.Env) func(string) string {
	if env.Caller.Has(perm.CustomerFullPhone) {
		return func(text string) string { return text }
	}
	return privacy.MaskPhonesInText
}

const draftRejectedMark = "被拒绝"

// recordedEvent 是运行会话里 user 消息（eventBatch 的输出）中一个事件的最小形状（与 storeai/memory_records.go 一致）。
type recordedEvent struct {
	Kind    string `json:"kind"`
	Payload struct {
		Outcome string `json:"outcome"`
	} `json:"payload"`
}

// EventDraftFeedback 是员工对话草稿处理结果事件的 kind（与 storeai 一致）。
const EventDraftFeedback = "draft_feedback"

// chatRecordHasSubstance 判断一轮员工对话有没有料：员工本人说了话，或有草稿被拒绝，或有工具报错（与 storeai/memory_records.go 同实现）。
func chatRecordHasSubstance(messages []ai.Message) bool {
	for _, m := range messages {
		if m.Role == ai.RoleTool && m.Failed {
			return true
		}
		if strings.HasPrefix(m.Content, aiconversations.EventPrefix) {
			if m.Role == ai.RoleUser && strings.Contains(m.Content, draftRejectedMark) {
				return true
			}
			continue
		}
		if staffSpoke(m) {
			return true
		}
	}
	return false
}

// runRecordHasSubstance 判断一次运行有没有料：有工具报错，或带进来的草稿结果里有被拒绝的（与 storeai 同实现）。
func runRecordHasSubstance(messages []ai.Message) bool {
	for _, m := range messages {
		switch m.Role {
		case ai.RoleTool:
			if m.Failed {
				return true
			}
		case ai.RoleUser:
			var events []recordedEvent
			if json.Unmarshal([]byte(m.Content), &events) != nil {
				// 不是事件批次（非 JSON 或空数组）：这条消息不算有料，继续看后续消息（与旧 slices.ContainsFunc 语义一致）。
				continue
			}
			for _, e := range events {
				if e.Kind == EventDraftFeedback && e.Payload.Outcome == "rejected" {
					return true
				}
			}
		}
	}
	return false
}

// ChatTraceRetention 是员工对话每一轮调用过程（ai_chat_traces，#597）保留多久；默认 7 天（storeai 的 ChatTraceRetention 是它的别名）。
const ChatTraceRetention = 7 * 24 * time.Hour

// eventBatchMessage 报告一条消息是不是运行里 eventBatch 接进会话的那批事件（与 storeai/memory_records.go 同实现）。
func eventBatchMessage(m ai.Message) bool {
	if m.Role != ai.RoleUser {
		return false
	}
	var events []recordedEvent
	return json.Unmarshal([]byte(m.Content), &events) == nil && len(events) > 0 && events[0].Kind != ""
}

// runThisWindow 取运行会话里窗口内的部分（与 storeai/memory_records.go 同实现）。
func runThisWindow(messages []ai.Message, runs int) []ai.Message {
	runs = max(runs, 1)
	for i := len(messages) - 1; i >= 0; i-- {
		if eventBatchMessage(messages[i]) {
			runs--
			if runs == 0 {
				return messages[i:]
			}
		}
	}
	return messages
}

// loadStaffNameSet 读本店员工姓名集合（小写）（与 storeai/deidentify.go 同实现；抽样样本去标识用）。
func loadStaffNameSet(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID) (map[string]bool, error) {
	names, err := q.ListStaffNames(ctx, storeID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(names))
	for _, name := range names {
		out[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return out, nil
}

// findCustomersMentionedInText 找出 text 中按姓名或别名提到的、尚未在 have 中的本店顾客编号，并记入 have（与 storeai/deidentify.go 同实现）。
func findCustomersMentionedInText(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, text string, staff map[string]bool, have map[uuid.UUID]bool) ([]uuid.UUID, error) {
	var found []uuid.UUID
	named, err := q.ListCustomersNamedInText(ctx, dbgen.ListCustomersNamedInTextParams{StoreID: storeID, Body: text})
	if err != nil {
		return nil, err
	}
	for _, row := range named {
		if !have[row.ID] && row.Name != nil && ai.NameInText(text, *row.Name) {
			have[row.ID] = true
			found = append(found, row.ID)
		}
	}
	aliased, err := q.ListCustomersAliasedInText(ctx, dbgen.ListCustomersAliasedInTextParams{StoreID: storeID, Body: text})
	if err != nil {
		return nil, err
	}
	for _, row := range aliased {
		if !have[row.CustomerID] && !staff[strings.ToLower(strings.TrimSpace(row.Alias))] && ai.NameInText(text, row.Alias) {
			have[row.CustomerID] = true
			found = append(found, row.CustomerID)
		}
	}
	return found, nil
}

// loadCustomerNamesByIDs 读这些编号里本店顾客的姓名（与 storeai/deidentify.go 同实现）。
func loadCustomerNamesByIDs(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.ListCustomerNamesByIDs(ctx, dbgen.ListCustomerNamesByIDsParams{StoreID: storeID, Ids: ids})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		name := ""
		if row.Name != nil {
			name = *row.Name
		}
		out[row.ID] = name
	}
	return out, nil
}

// loadCustomerAliasesByIDs 读这些顾客的别名；和本店员工姓名或别名相同的跳过（与 storeai/deidentify.go 同实现）。
func loadCustomerAliasesByIDs(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, ids []uuid.UUID, staff map[string]bool) (map[uuid.UUID][]string, error) {
	out := map[uuid.UUID][]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.ListCustomerAliasesByIDs(ctx, dbgen.ListCustomerAliasesByIDsParams{StoreID: storeID, Ids: ids})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if staff[strings.ToLower(strings.TrimSpace(row.Alias))] {
			continue
		}
		out[row.CustomerID] = append(out[row.CustomerID], row.Alias)
	}
	return out, nil
}
