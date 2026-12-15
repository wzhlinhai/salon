package storeai

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 夜间提炼（工单 #604，ADR-0018 第三步）：夜间整理除了核对笔记，还读本收件箱整理窗口内的「当天记录」，
// 从里面提炼员工的偏好和纠正、模型自己的失败写进主题页。记录只读本收件箱（员工收件箱的对话记录还要对话属于这位员工）。
const (
	// maxRecordBytes 是一条记录渲染后的字节上限，超出时先从前往后丢不要紧的行，员工的话、被拒绝的草稿、失败的工具结果最后才丢（见 renderMessages）。
	maxRecordBytes = 3000
	// draftRejectedMark 是草稿处理结果说明里表示被拒绝的固定词，员工对话记录靠它认出被拒绝的草稿。
	draftRejectedMark = "被拒绝"
)

const (
	recordKindChat     = "员工对话"
	recordKindRun      = "运行"
	recordKindFeedback = "业务反馈汇总"
)

// nightlyRecord 是一条当天记录：编号（R1、R2…，按时间从旧到新）、营业日期、来源和已去掉手机号并截短的内容；
// key 是它在「水位线之后已处理」里的键（#646），见 recordKey。
type nightlyRecord struct {
	id   string
	date string
	kind string
	at   time.Time
	key  string
	text string
}

// traceRecordKey 和 runRecordKey 是一条记录在 ai_inboxes.memory_consolidated_done 里的键：员工对话按调用过程编号；
// 运行按会话编号和已处理到的最后一次运行的结束时刻（会话之后又跑过，只有结束时刻在它之后的运行才是新的一条，前面已处理的部分不再送）。
func traceRecordKey(id uuid.UUID) string { return "trace:" + id.String() }

func runRecordKey(id uuid.UUID, lastEnded time.Time) string {
	return "run:" + id.String() + "@" + lastEnded.UTC().Format(time.RFC3339Nano)
}

func feedbackRecordKey(from, to time.Time) string {
	return "feedback:" + from.UTC().Format(time.RFC3339Nano) + ".." + to.UTC().Format(time.RFC3339Nano)
}

// runMarks 从已处理的键里取每个运行会话已处理到的最后一次运行的结束时刻（键是会话编号）。
func runMarks(done map[string]bool) map[string]time.Time {
	marks := map[string]time.Time{}
	for key := range done {
		rest, ok := strings.CutPrefix(key, "run:")
		if !ok {
			continue
		}
		id, stamp, ok := strings.Cut(rest, "@")
		if !ok {
			continue
		}
		if at, err := time.Parse(time.RFC3339Nano, stamp); err == nil && at.After(marks[id]) {
			marks[id] = at
		}
	}
	return marks
}

func (r nightlyRecord) section() string {
	return fmt.Sprintf("=== %s %s %s\n%s\n", r.id, r.date, r.kind, r.text)
}

// staffSpoke 判断一条 user 消息是不是员工本人说的话：系统转来的草稿结果、页面上下文、摘要、召回的记忆、续写提示和数字核对的打回提示都不算。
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

// chatRecordHasSubstance 判断一轮员工对话有没有料：员工本人说了话，或有草稿被拒绝，或有工具报错。按消息结构判断，不靠模型。
func chatRecordHasSubstance(messages []ai.Message) bool {
	return slices.ContainsFunc(messages, func(m ai.Message) bool {
		if m.Role == ai.RoleTool {
			return m.Failed
		}
		if strings.HasPrefix(m.Content, aiconversations.EventPrefix) {
			return m.Role == ai.RoleUser && strings.Contains(m.Content, draftRejectedMark)
		}
		return staffSpoke(m)
	})
}

// recordedEvent 是运行会话里 user 消息（eventBatch 的输出）中一个事件的最小形状。
type recordedEvent struct {
	Kind    string `json:"kind"`
	Payload struct {
		Outcome string `json:"outcome"`
	} `json:"payload"`
}

// runRecordHasSubstance 判断一次运行有没有料：有工具报错，或带进来的草稿结果里有被拒绝的。
// 运行里没有员工本人的话（输入是事件），全部成功又没有被拒草稿的周期运行（汇总、回访等）不算。
func runRecordHasSubstance(messages []ai.Message) bool {
	return slices.ContainsFunc(messages, func(m ai.Message) bool {
		switch m.Role {
		case ai.RoleTool:
			return m.Failed
		case ai.RoleUser:
			var events []recordedEvent
			if json.Unmarshal([]byte(m.Content), &events) != nil {
				return false
			}
			return slices.ContainsFunc(events, func(e recordedEvent) bool {
				return e.Kind == EventDraftFeedback && e.Payload.Outcome == "rejected"
			})
		}
		return false
	})
}

// chatThisRound 取员工对话调用过程里本轮的部分：trace 存的是整段对话历史加本轮，没有记本轮的起点，
// 所以从最后一条员工的话或草稿结果消息截起（再往前接上紧挨着的草稿结果消息）；没有这样的消息（只有 AI 和工具）就整段都算本轮。
// 代价：一轮里员工在工具调用之间又插话时只取最后一句起的部分。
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

// eventBatchMessage 报告一条消息是不是运行里 eventBatch 接进会话的那批事件（user 消息，内容是带 kind 的 JSON 数组）。
func eventBatchMessage(m ai.Message) bool {
	if m.Role != ai.RoleUser {
		return false
	}
	var events []recordedEvent
	return json.Unmarshal([]byte(m.Content), &events) == nil && len(events) > 0 && events[0].Kind != ""
}

// runThisWindow 取运行会话里窗口内的部分：会话消息只增不减，每次运行从一批新事件开始，
// 窗口内结束了 runs 次运行（没有记录时按一次算），就从倒数第 runs 批事件起取。会话里没有事件批次就整段都算。
// 代价：一次运行中途又接进的事件批次也按一批数，所以这样的会话会比实际运行少取前面一点。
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

// loadNightlyRecords 读窗口 [from, to) 内本收件箱有料的当天记录，按时间从旧到新编号 R1、R2…，日期取营业日期；
// 键在 done 里的（水位线之后已处理过的，#646）不读，按 nightlyItem 返回在 skipped 里，写进度时照样记着。
// 员工收件箱读这位员工的对话调用过程和本收件箱的运行会话，门店收件箱只读运行会话；排除夜间整理自己的运行。
func loadNightlyRecords(ctx context.Context, q *dbgen.Queries, inbox dbgen.AiInbox, from, to time.Time, done map[string]bool) (records []nightlyRecord, skipped []nightlyItem, err error) {
	var found []nightlyRecord
	add := func(key string, at time.Time, raw []byte, kind string, cut func([]ai.Message) []ai.Message, substance func([]ai.Message) bool) {
		if done[key] {
			skipped = append(skipped, nightlyItem{key: key, at: at})
			return
		}
		var messages []ai.Message
		if json.Unmarshal(raw, &messages) != nil {
			return
		}
		if messages = cut(messages); !substance(messages) {
			return
		}
		if text := renderMessages(messages, maxRecordBytes, kind == recordKindChat, true); text != "" {
			found = append(found, nightlyRecord{kind: kind, at: at, key: key, text: text})
		}
	}
	if inbox.StaffID != nil {
		traces, err := q.ListNightlyChatTraces(ctx, dbgen.ListNightlyChatTracesParams{
			StoreID: inbox.StoreID, StaffID: *inbox.StaffID, FromAt: timestamp(from), ToAt: timestamp(to),
		})
		if err != nil {
			return nil, nil, err
		}
		for _, t := range traces {
			add(traceRecordKey(t.ID), t.CreatedAt.Time, t.Messages, recordKindChat, chatThisRound, chatRecordHasSubstance)
		}
	}
	sessions, err := q.ListNightlyRunSessions(ctx, dbgen.ListNightlyRunSessionsParams{
		StoreID: inbox.StoreID, InboxID: inbox.ID, FromAt: timestamp(from), ToAt: timestamp(to),
	})
	if err != nil {
		return nil, nil, err
	}
	marks := runMarks(done)
	for _, s := range sessions {
		// 没有结束记录的会话按更新时间算一次运行。
		ends := make([]time.Time, 0, len(s.RunEnds))
		for _, e := range s.RunEnds {
			ends = append(ends, e.Time)
		}
		if len(ends) == 0 {
			ends = append(ends, s.UpdatedAt.Time)
		}
		// 前几晚已经处理过的运行（结束时刻不晚于上次处理到的）不再读，只把那一晚的键留着；只取之后新结束的运行。
		mark, marked := marks[s.ID.String()]
		if marked {
			skipped = append(skipped, nightlyItem{key: runRecordKey(s.ID, mark), at: s.UpdatedAt.Time})
			ends = slices.DeleteFunc(ends, func(e time.Time) bool { return !e.After(mark) })
			if len(ends) == 0 {
				continue
			}
		}
		runs := len(ends)
		add(runRecordKey(s.ID, ends[len(ends)-1]), s.UpdatedAt.Time, s.Messages, recordKindRun, func(m []ai.Message) []ai.Message { return runThisWindow(m, runs) }, runRecordHasSubstance)
	}
	fbText, err := loadNightlyBusinessFeedback(ctx, q, inbox, from, to)
	if err != nil {
		return nil, nil, err
	}
	if fbText != "" {
		fbAt := to.Add(-time.Second)
		if fbAt.Before(from) {
			fbAt = from
		}
		fbKey := feedbackRecordKey(from, to)
		if done[fbKey] {
			skipped = append(skipped, nightlyItem{key: fbKey, at: fbAt})
		} else {
			found = append(found, nightlyRecord{kind: recordKindFeedback, at: fbAt, key: fbKey, text: fbText})
		}
	}
	if len(found) == 0 {
		return nil, skipped, nil
	}
	slices.SortStableFunc(found, func(a, b nightlyRecord) int { return a.at.Compare(b.at) })
	times := make([]time.Time, len(found))
	for i, r := range found {
		times[i] = r.at
	}
	dates, err := settings.BusinessDates(ctx, q, inbox.StoreID, times)
	if err != nil {
		return nil, nil, err
	}
	for i := range found {
		found[i].id = fmt.Sprintf("R%d", i+1)
		found[i].date = dates[i].Format(time.DateOnly)
	}
	return found, skipped, nil
}

// loadNightlyBusinessFeedback 汇总窗口内的回访结果和草稿采纳/修改/拒绝统计（严格零隐私：只含操作名、原因类别与条数）。
func loadNightlyBusinessFeedback(ctx context.Context, q *dbgen.Queries, inbox dbgen.AiInbox, from, to time.Time) (string, error) {
	revisits, err := q.AggregateNightlyRevisitFeedback(ctx, dbgen.AggregateNightlyRevisitFeedbackParams{
		StoreID: inbox.StoreID, StaffID: inbox.StaffID, FromAt: timestamp(from), ToAt: timestamp(to),
	})
	if err != nil {
		return "", err
	}
	drafts, err := q.AggregateNightlyDraftFeedback(ctx, dbgen.AggregateNightlyDraftFeedbackParams{
		StoreID: inbox.StoreID, StaffID: inbox.StaffID, FromAt: timestamp(from), ToAt: timestamp(to),
	})
	if err != nil {
		return "", err
	}
	return formatNightlyBusinessFeedback(revisits, drafts), nil
}

func formatNightlyBusinessFeedback(revisits []dbgen.AggregateNightlyRevisitFeedbackRow, drafts []dbgen.AggregateNightlyDraftFeedbackRow) string {
	if len(revisits) == 0 && len(drafts) == 0 {
		return ""
	}
	var b strings.Builder
	if len(revisits) > 0 {
		b.WriteString("回访结果汇总（零隐私统计）：\n")
		for _, r := range revisits {
			fmt.Fprintf(&b, "- 回访原因=%s 状态=%s 反馈=%s 次数=%d\n", r.Reason, r.Status, r.ReactionBucket, r.Total)
		}
	}
	if len(drafts) > 0 {
		b.WriteString("草稿采纳与拒绝汇总（零隐私统计）：\n")
		for _, d := range drafts {
			switch d.Status {
			case "confirmed":
				mode := "原样确认"
				if d.Edited {
					mode = "改后确认"
				}
				fmt.Fprintf(&b, "- 操作=%s %s 次数=%d\n", d.Operation, mode, d.Total)
			case "rejected":
				fmt.Fprintf(&b, "- 操作=%s 被拒绝 原因类别=%s 次数=%d\n", d.Operation, d.ReasonCategory, d.Total)
			}
		}
	}
	return strings.TrimSpace(b.String())
}
