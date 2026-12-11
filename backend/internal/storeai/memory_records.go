package storeai

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 夜间提炼（工单 #604，ADR-0018 第三步）：夜间整理除了核对笔记，还读本收件箱整理窗口内的「当天记录」，
// 从里面提炼员工的偏好和纠正、模型自己的失败写进主题页。记录只读本收件箱（员工收件箱的对话记录还要对话属于这位员工）。
const (
	// maxNightlyRecordBytes 是输入里当天记录部分的总字节上限：总输入上限 maxNightlyInputBytes 是 64000，
	// 待核对笔记（每条带最多 3000 字节的调用过程）和其他记忆也要放进去，记录取不到一半留给它们，约 8 条整长的记录。超了留最新的、整条舍掉最旧的（新的纠正更要紧，旧的更可能已经被写下）。
	maxNightlyRecordBytes = 24000
	// maxRecordBytes 是一条记录渲染后的字节上限，超出时先从前往后丢不要紧的行，员工的话、被拒绝的草稿、失败的工具结果最后才丢（见 renderMessages）。
	maxRecordBytes = 3000
	// draftRejectedMark 是草稿处理结果说明里表示被拒绝的固定词，员工对话记录靠它认出被拒绝的草稿。
	draftRejectedMark = "被拒绝"
)

const (
	recordKindChat = "员工对话"
	recordKindRun  = "运行"
)

// nightlyRecord 是一条当天记录：编号（R1、R2…，按时间从旧到新）、营业日期、来源和已去掉手机号并截短的内容。
type nightlyRecord struct {
	id   string
	date string
	kind string
	at   time.Time
	text string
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

// loadNightlyRecords 读窗口 [from, to) 内本收件箱有料的当天记录，按时间从旧到新，日期取营业日期，
// 再按 maxNightlyRecordBytes 预算整条保留最新的；返回保留的记录和被预算舍掉的条数。
// 员工收件箱读这位员工的对话调用过程和本收件箱的运行会话，门店收件箱只读运行会话；排除夜间整理自己的运行。
func loadNightlyRecords(ctx context.Context, q *dbgen.Queries, inbox dbgen.AiInbox, from, to time.Time) ([]nightlyRecord, int, error) {
	var found []nightlyRecord
	add := func(at time.Time, raw []byte, kind string, cut func([]ai.Message) []ai.Message, substance func([]ai.Message) bool) {
		var messages []ai.Message
		if json.Unmarshal(raw, &messages) != nil {
			return
		}
		if messages = cut(messages); !substance(messages) {
			return
		}
		if text := renderMessages(messages, maxRecordBytes, kind == recordKindChat, true); text != "" {
			found = append(found, nightlyRecord{kind: kind, at: at, text: text})
		}
	}
	if inbox.StaffID != nil {
		traces, err := q.ListNightlyChatTraces(ctx, dbgen.ListNightlyChatTracesParams{
			StoreID: inbox.StoreID, StaffID: *inbox.StaffID, FromAt: timestamp(from), ToAt: timestamp(to),
		})
		if err != nil {
			return nil, 0, err
		}
		for _, t := range traces {
			add(t.CreatedAt.Time, t.Messages, recordKindChat, chatThisRound, chatRecordHasSubstance)
		}
	}
	sessions, err := q.ListNightlyRunSessions(ctx, dbgen.ListNightlyRunSessionsParams{
		StoreID: inbox.StoreID, InboxID: inbox.ID, FromAt: timestamp(from), ToAt: timestamp(to),
	})
	if err != nil {
		return nil, 0, err
	}
	for _, s := range sessions {
		add(s.UpdatedAt.Time, s.Messages, recordKindRun, func(m []ai.Message) []ai.Message { return runThisWindow(m, int(s.RunsEnded)) }, runRecordHasSubstance)
	}
	if len(found) == 0 {
		return nil, 0, nil
	}
	slices.SortStableFunc(found, func(a, b nightlyRecord) int { return a.at.Compare(b.at) })
	times := make([]time.Time, len(found))
	for i, r := range found {
		times[i] = r.at
	}
	dates, err := settings.BusinessDates(ctx, q, inbox.StoreID, times)
	if err != nil {
		return nil, 0, err
	}
	for i := range found {
		found[i].id = fmt.Sprintf("R%d", i+1) // 临时编号，只用来估预算；保留下来的由 fitRecords 重新编号
		found[i].date = dates[i].Format(time.DateOnly)
	}
	kept, dropped := fitRecords(found, maxNightlyRecordBytes)
	return kept, dropped, nil
}

// fitRecords 按时间从新到旧保留记录，直到再加一条就超过预算为止，更旧的整条舍掉（不截成半条）；
// 保留的重新按时间从旧到新编号 R1、R2…（编号只会变短，不会让总量超预算）。返回保留的记录和舍掉的条数。
func fitRecords(records []nightlyRecord, budget int) ([]nightlyRecord, int) {
	used, first := 0, len(records)
	for first > 0 {
		used += len(records[first-1].section())
		if used > budget {
			break
		}
		first--
	}
	kept := slices.Clone(records[first:])
	for i := range kept {
		kept[i].id = fmt.Sprintf("R%d", i+1)
	}
	return kept, first
}
