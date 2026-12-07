package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 夜间整理（工单 #600，ADR-0018 第一步）：每个收件箱（门店、员工）每个营业日结束后由周期定时器写一个整理事件，
// 运行只做记忆：核对当天自动写下的笔记、清理做完或过期的 progress/、合并重复，不带业务工具。
const (
	// MemoryNightly 是夜间整理的周期定时器 key，也是事件载荷里的 periodic_key。
	MemoryNightly = "memory_nightly"
	// memoryNightlyAt 是营业日结束的整理时刻：每个自然日的这个钟点之前算前一个营业日，窗口是两个这样的时刻之间。
	memoryNightlyAt = "03:00"
	// maxNightlyInputBytes 是一次夜间整理送给模型的总字节上限；超了跳过并记日志，不空烧大调用。
	maxNightlyInputBytes = 64000
	// maxEvidenceBytes 是一条笔记核对用调用过程的字节上限。
	maxEvidenceBytes = 3000
	// maxEvidenceLineRunes 是调用过程里一行（一条消息或一次工具调用）的字数上限。
	maxEvidenceLineRunes = 500
	// progressExpiry 是 progress/ 文件超过多久没更新就算过期，夜间整理直接清掉（不调模型）。
	progressExpiry = 14 * 24 * time.Hour
	// nightlyTimeout 是一次夜间整理最多花的时间。
	nightlyTimeout = 3 * time.Minute
)

const memoryNightlyPrompt = "你是门店 AI 的记忆整理员，每晚整理一次本收件箱的记忆。输入分三部分：\n" +
	"一、「待核对」：当天由 AI 自动写下的笔记，每条后面附着写下它那一轮的调用过程（员工的话、AI 的工具调用、工具结果）。" +
	"如果笔记里的说法和调用过程里的工具结果明确矛盾，就改正它（给出改后的完整正文）；矛盾而且没有可保留的内容就删掉；其余一律不动，不确定时不要改。" +
	"调用过程里没有提到的事不算矛盾。\n" +
	"二、「其他记忆」：其他 notes/、progress/ 和现有 topics/。progress/ 里已经做完的、不再需要的列进 remove；" +
	"notes/ 里内容重复的，合并成一份（merge，into 是合并后的完整文件，from 是被合并的路径，至少两份）。durable 为 true 的内容不能丢，只能原文并进合并后的文件，合并后也要 durable 为 true。\n" +
	"三、「待归并笔记」列出本窗口内的新笔记路径，内容在前两部分。把持久有用的事实归入 topics/；被判为错误而删除的笔记不要用，改正过的只用改正后的内容。" +
	"每个条目必须注明来源笔记路径，日期由代码写入。新主题页要有标题。员工改口时在 replaces 逐字填写主题页里被替代的整行（包括减号和日期），旧条目由代码保留并标已替代。" +
	"若是补充新事实就省略 replaces；已替代的条目不再生效。\n" +
	"notes/ 下 kind 只能是 preference、correction、practice；不写手机号和顾客姓名（顾客只记编号）；不要改删没出现在输入里的旧文件。\n" +
	"只输出一个 JSON 对象，不要其他文字：{\"corrections\":[{\"path\":\"notes/<名>.md\",\"action\":\"correct|delete\",\"content\":\"改后的完整正文（action 为 correct 时必填）\"}]," +
	"\"remove\":[\"progress/<名>.md\"],\"merge\":[{\"from\":[\"notes/a.md\",\"notes/b.md\"],\"into\":{\"path\":\"notes/a.md\",\"kind\":\"practice\",\"durable\":true,\"content\":\"...\"}}],\"topics\":[{\"path\":\"topics/<名>.md\",\"title\":\"主题标题\",\"entries\":[{\"note\":\"notes/<名>.md\",\"text\":\"一条事实\",\"replaces\":\"可选的旧条目整行\"}]}]}。" +
	"没有要做的就把列表留空。"

// memoryNightlyEvent 报告事件是不是夜间整理的周期事件。
func memoryNightlyEvent(event dbgen.AiInboxEvent) bool {
	if event.Kind != EventPeriodicDue {
		return false
	}
	var payload struct {
		PeriodicKey string `json:"periodic_key"`
	}
	return json.Unmarshal(event.Payload, &payload) == nil && payload.PeriodicKey == MemoryNightly
}

func allMemoryNightlyEvents(events []dbgen.AiInboxEvent) bool {
	return len(events) > 0 && !slices.ContainsFunc(events, func(e dbgen.AiInboxEvent) bool { return !memoryNightlyEvent(e) })
}

// alignMemoryNightlyTimers 每轮把本店门店收件箱和每位在职员工收件箱的夜间整理定时器对齐到每天 memoryNightlyAt。
func alignMemoryNightlyTimers(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (int64, error) {
	tenantID, err := q.StoreTenant(ctx, storeID)
	if err != nil {
		return 0, err
	}
	due, err := nextDailyDigestDue(now, memoryNightlyAt, false)
	if err != nil {
		return 0, err
	}
	staff, err := q.ListStaff(ctx, storeID)
	if err != nil {
		return 0, err
	}
	owners := []*uuid.UUID{nil}
	for _, member := range staff {
		if member.StoreID == storeID && member.Active {
			id := member.ID
			owners = append(owners, &id)
		}
	}
	var writes int64
	key, repeat := MemoryNightly, "daily"
	for _, owner := range owners {
		inbox, err := EnsureInbox(ctx, q, storeID, owner)
		if err != nil {
			return writes, err
		}
		n, err := q.EnsurePeriodicTimer(ctx, dbgen.EnsurePeriodicTimerParams{
			TenantID: tenantID, StoreID: storeID, InboxID: inbox.ID,
			PeriodicKey: &key, Repeat: &repeat, DueAt: timestamp(due), CreatedAt: timestamp(now), Now: timestamp(now),
		})
		if err != nil {
			return writes, err
		}
		writes += n
	}
	return writes, nil
}

// nightlyWindow 是这次夜间整理要看的时间窗口 [from, to)：to 是 now 之前最近的一个营业日结束点；
// from 是这个收件箱上次整理处理到的时间，漏跑的日子并在一个窗口里补；从没整理过的收件箱从保留期的起点开始。
// from 最早到 ChatTraceRetention 之前：更早的调用过程已经清掉，核对不了。
func nightlyWindow(now time.Time, until *time.Time) (from, to time.Time) {
	local := now.In(settings.Location)
	at, err := time.ParseInLocation("15:04", memoryNightlyAt, settings.Location)
	if err != nil {
		at = time.Date(0, 1, 1, 3, 0, 0, 0, settings.Location)
	}
	to = time.Date(local.Year(), local.Month(), local.Day(), at.Hour(), at.Minute(), 0, 0, settings.Location)
	if to.After(now) {
		to = to.AddDate(0, 0, -1)
	}
	from = now.Add(-ChatTraceRetention)
	if until != nil && until.After(from) {
		from = *until
	}
	return from, to
}

// nightlyNote 是一条待核对的笔记和写下它那一轮的调用过程（已去掉手机号并截短）。
type nightlyNote struct {
	memoryEntry
	Evidence string
}

// nightlyLoad 是夜间整理读到的全部输入。
type nightlyLoad struct {
	from, to   time.Time
	entries    []memoryEntry           // notes/、progress/、topics/ 全部（含人手写的，校验要用）
	verify     []nightlyNote           // 待核对：窗口内自动写下、有调用过程可核对的非人手写笔记
	candidates []nightlyTopicCandidate // 窗口内自动写下的非人手写笔记路径（含没有调用过程的）
}

// loadNightly 在一个事务里读夜间整理要用的一切；只读本收件箱：调用过程按收件箱（员工收件箱还要对话属于这位员工）取。
func loadNightly(ctx context.Context, q *dbgen.Queries, in RunInput) (nightlyLoad, error) {
	inbox, err := q.LockInbox(ctx, in.Inbox.ID)
	if err != nil {
		return nightlyLoad{}, err
	}
	var until *time.Time
	if inbox.MemoryConsolidatedUntil.Valid {
		until = &inbox.MemoryConsolidatedUntil.Time
	}
	load := nightlyLoad{}
	load.from, load.to = nightlyWindow(in.Now, until)
	rows, err := q.ListRecallMemoryFiles(ctx, inbox.ID)
	if err != nil {
		return load, err
	}
	for _, row := range rows {
		load.entries = append(load.entries, memoryEntry{Path: row.Path, Kind: stringValue(row.Kind), Source: row.Source, Durable: row.Durable, Content: row.Content, Updated: row.UpdatedAt.Time})
	}
	if !load.from.Before(load.to) {
		return load, nil
	}
	cands, err := q.ListNightlyMemoryCandidates(ctx, dbgen.ListNightlyMemoryCandidatesParams{
		InboxID: inbox.ID, FromAt: timestamp(load.from), ToAt: timestamp(load.to),
	})
	if err != nil {
		return load, err
	}
	if len(cands) == 0 {
		return load, nil
	}
	times := make([]time.Time, len(cands))
	for i, c := range cands {
		times[i] = c.UpdatedAt.Time
	}
	dates, err := settings.BusinessDates(ctx, q, in.StoreID, times)
	if err != nil {
		return load, err
	}
	for i, c := range cands {
		load.candidates = append(load.candidates, nightlyTopicCandidate{path: c.Path, date: dates[i].Format(time.DateOnly)})
		evidence, err := nightlyEvidence(ctx, q, inbox, *c.WrittenEventID)
		if err != nil {
			return load, err
		}
		if evidence == "" {
			continue
		}
		load.verify = append(load.verify, nightlyNote{
			memoryEntry: memoryEntry{Path: c.Path, Kind: stringValue(c.Kind), Source: c.Source, Durable: c.Durable, Content: c.Content, Updated: c.UpdatedAt.Time},
			Evidence:    evidence,
		})
	}
	return load, nil
}

// nightlyEvidence 取写下笔记那一轮的调用过程并渲染成文字：员工收件箱先找员工对话的调用过程（run_id 就是那一轮的第一个事件编号），
// 找不到再找运行会话（员工自己的运行）；门店收件箱只有运行会话。拿不到（已过保留期、没存）返回空串。
func nightlyEvidence(ctx context.Context, q *dbgen.Queries, inbox dbgen.AiInbox, eventID uuid.UUID) (string, error) {
	var raw []byte
	if inbox.StaffID != nil {
		trace, err := q.GetStaffChatTraceByRun(ctx, dbgen.GetStaffChatTraceByRunParams{StoreID: inbox.StoreID, StaffID: *inbox.StaffID, RunID: eventID.String()})
		switch {
		case err == nil:
			raw = trace
		case !errors.Is(err, pgx.ErrNoRows):
			return "", err
		}
	}
	if raw == nil {
		messages, err := q.GetInboxEventSessionMessages(ctx, dbgen.GetInboxEventSessionMessagesParams{StoreID: inbox.StoreID, InboxID: inbox.ID, EventID: eventID})
		switch {
		case err == nil:
			raw = messages
		case errors.Is(err, pgx.ErrNoRows):
			return "", nil
		default:
			return "", err
		}
	}
	var messages []ai.Message
	if json.Unmarshal(raw, &messages) != nil {
		return "", nil
	}
	return renderEvidence(messages), nil
}

// renderEvidence 把一轮的消息序列渲染成给核对用的文字：不要系统提示，每行去掉手机号并截短，总量有上限。
func renderEvidence(messages []ai.Message) string {
	var lines []string
	line := func(prefix, text string) {
		text = strings.TrimSpace(mobilePhone.ReplaceAllString(text, maskedPhone))
		if text != "" {
			lines = append(lines, prefix+truncateRunes(text, maxEvidenceLineRunes))
		}
	}
	for _, m := range messages {
		switch m.Role {
		case ai.RoleUser:
			line("输入：", m.Content)
		case ai.RoleAssistant:
			line("AI：", m.Content)
			for _, call := range m.ToolCalls {
				line("AI 调用 "+call.Name+"：", call.Arguments)
			}
		case ai.RoleTool:
			line("工具结果：", m.Content)
		}
	}
	// 超限时丢最前面的行、留最后的行：本轮的工具结果在末尾，最要紧。
	const cut = "…（前面的略）\n"
	size, keep := len(cut), len(lines)
	for keep > 0 && size+len(lines[keep-1])+1 <= maxEvidenceBytes {
		size += len(lines[keep-1]) + 1
		keep--
	}
	var b strings.Builder
	if keep > 0 {
		b.WriteString(cut)
	}
	for _, l := range lines[keep:] {
		b.WriteString(l + "\n")
	}
	return b.String()
}

// nightlyInput 组成发给模型的正文：待核对的笔记（附调用过程）和其他可整理的记忆。人手写的笔记不进输入。
func nightlyInput(load nightlyLoad) string {
	var b strings.Builder
	fmt.Fprintf(&b, "整理窗口：%s 至 %s\n\n待核对：\n", load.from.In(settings.Location).Format("2006-01-02 15:04"), load.to.In(settings.Location).Format("2006-01-02 15:04"))
	verifying := map[string]bool{}
	for _, n := range load.verify {
		verifying[n.Path] = true
		fmt.Fprintf(&b, "=== %s kind=%s durable=%t\n%s\n--- 写下它那一轮的调用过程：\n%s\n", n.Path, n.Kind, n.Durable, n.Content, n.Evidence)
	}
	b.WriteString("\n其他记忆：\n")
	for _, e := range consolidatable(load.entries) {
		if verifying[e.Path] {
			continue
		}
		fmt.Fprintf(&b, "=== %s kind=%s durable=%t 更新于 %s\n%s\n", e.Path, e.Kind, e.Durable, e.Updated.In(settings.Location).Format("2006-01-02"), e.Content)
	}
	b.WriteString("\n待归并笔记：\n")
	for _, candidate := range load.candidates {
		b.WriteString(candidate.path + "\n")
	}
	return b.String()
}

// nightlyReply 是模型返回的整理结果。
type nightlyReply struct {
	Corrections []struct {
		Path    string `json:"path"`
		Action  string `json:"action"`
		Content string `json:"content"`
	} `json:"corrections"`
	Remove []string `json:"remove"`
	Merge  []struct {
		From []string         `json:"from"`
		Into consolidatedFile `json:"into"`
	} `json:"merge"`
	Topics []nightlyTopicUpdate `json:"topics"`
}

// nightlyMerge 是通过校验的一次合并：into 写入，from 里其余的删掉。
type nightlyMerge struct {
	from []string
	into consolidatedFile
}

// nightlyPlan 是通过校验、可以执行的整理动作；touched 记着每个动作碰到的文件当时的样子，执行前要确认没变。
type nightlyPlan struct {
	corrected []nightlyCorrection
	deleted   []string
	removed   []string
	merges    []nightlyMerge
	topics    []nightlyTopicWrite
	dropped   []string
	touched   map[string]memoryEntry
	absent    []string // 加载时尚不存在的目标路径：执行前要确认仍不存在
}

type nightlyCorrection struct {
	path    string
	content string
}

func (p nightlyPlan) empty() bool {
	return len(p.corrected)+len(p.deleted)+len(p.removed)+len(p.merges)+len(p.topics) == 0
}

// expiredProgress 是超过期限没更新的非人手写 progress/ 文件，夜间整理直接清掉。
func expiredProgress(entries []memoryEntry, now time.Time) []string {
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Path, "progress/") && e.Source != SourceManual && now.Sub(e.Updated) > progressExpiry {
			out = append(out, e.Path)
		}
	}
	return out
}

// planNightly 把模型回复校验成可执行的整理动作：不合规的单条丢掉（记在 dropped），其余照做。
// 改正和删除只能落在待核对的笔记上；清理只能落在非人手写的 progress/ 上；合并只能落在非人手写、没被改正或删除的 notes/ 上，
// 并且 durable 的内容要原文留在合并后的文件里。人手写的文件整个不在可动范围内。
func planNightly(parsed nightlyReply, load nightlyLoad, expired []string) nightlyPlan {
	plan := nightlyPlan{touched: map[string]memoryEntry{}}
	byPath := map[string]memoryEntry{}
	for _, e := range load.entries {
		byPath[e.Path] = e
	}
	verifying := map[string]memoryEntry{}
	for _, n := range load.verify {
		verifying[n.Path] = n.memoryEntry
	}
	drop := func(format string, args ...any) { plan.dropped = append(plan.dropped, fmt.Sprintf(format, args...)) }
	corrected := map[string]bool{}
	for _, c := range parsed.Corrections {
		old, ok := verifying[c.Path]
		current := byPath[c.Path]
		if !ok || current.Source == SourceManual || corrected[c.Path] {
			drop("correction %q is not a note under verification", c.Path)
			continue
		}
		switch c.Action {
		case "delete":
			plan.deleted = append(plan.deleted, c.Path)
		case "correct":
			if strings.TrimSpace(c.Content) == "" || strings.TrimSpace(c.Content) == strings.TrimSpace(old.Content) ||
				byteLen(c.Content) > MaxMemoryFileBytes || checkMemoryContent(c.Content) != nil {
				drop("correction %q has unusable content", c.Path)
				continue
			}
			plan.corrected = append(plan.corrected, nightlyCorrection{path: c.Path, content: c.Content})
		default:
			drop("correction %q has unknown action %q", c.Path, c.Action)
			continue
		}
		corrected[c.Path] = true
		plan.touched[c.Path] = old
	}
	removed := map[string]bool{}
	for _, path := range slices.Concat(parsed.Remove, expired) {
		e, ok := byPath[path]
		if !ok || !strings.HasPrefix(path, "progress/") || e.Source == SourceManual || removed[path] {
			if !removed[path] {
				drop("remove %q is not a removable progress file", path)
			}
			continue
		}
		removed[path] = true
		plan.removed = append(plan.removed, path)
		plan.touched[path] = e
	}
	for _, m := range parsed.Merge {
		if merge, err := planMerge(m.From, m.Into, byPath, plan.touched, plan.absent); err != nil {
			drop("merge into %q: %v", m.Into.Path, err)
		} else {
			plan.merges = append(plan.merges, merge)
			if _, exists := byPath[merge.into.Path]; !exists {
				plan.absent = append(plan.absent, merge.into.Path)
			}
			for _, path := range merge.from {
				plan.touched[path] = byPath[path]
			}
		}
	}
	candidates := map[string]string{}
	for _, candidate := range load.candidates {
		if !slices.Contains(plan.deleted, candidate.path) {
			candidates[candidate.path] = candidate.date
		}
	}
	updatedTopics := map[string]bool{}
	for _, topic := range parsed.Topics {
		old := byPath[topic.Path]
		content, err := planTopicUpdate(topic, old, candidates)
		if err != nil {
			drop("topic %q: %v", topic.Path, err)
			continue
		}
		if content == old.Content || updatedTopics[topic.Path] {
			continue
		}
		updatedTopics[topic.Path] = true
		plan.topics = append(plan.topics, nightlyTopicWrite{path: topic.Path, content: content})
		if old.Path == "" {
			plan.absent = append(plan.absent, topic.Path)
		} else {
			plan.touched[topic.Path] = old
		}
		for _, entry := range topic.Entries {
			plan.touched[entry.Note] = byPath[entry.Note]
		}
	}
	return plan
}

// planMerge 校验一次合并：来源至少两份、都是非人手写的 notes/、没被别的动作碰过；合并后的文件路径合法、不占人手写的路径、
// 种类合规、不含手机号、不超大小，来源里 durable 的内容原文留下且合并后 durable。
func planMerge(from []string, into consolidatedFile, byPath map[string]memoryEntry, touched map[string]memoryEntry, newTargets []string) (nightlyMerge, error) {
	if len(from) < 2 || len(slices.Compact(slices.Sorted(slices.Values(from)))) != len(from) {
		return nightlyMerge{}, errors.New("needs at least two distinct sources")
	}
	for _, path := range from {
		e, ok := byPath[path]
		if _, busy := touched[path]; !ok || busy || e.Source == SourceManual || !strings.HasPrefix(path, "notes/") {
			return nightlyMerge{}, fmt.Errorf("source %q cannot be merged", path)
		}
	}
	if !strings.HasPrefix(into.Path, "notes/") || !validMemoryPath(into.Path) {
		return nightlyMerge{}, errors.New("bad target path")
	}
	if slices.Contains(newTargets, into.Path) {
		return nightlyMerge{}, fmt.Errorf("target %q is already used by another merge", into.Path)
	}
	if existing, ok := byPath[into.Path]; ok && !slices.Contains(from, into.Path) {
		return nightlyMerge{}, fmt.Errorf("target %q already exists (source %s)", existing.Path, existing.Source)
	}
	if _, err := memoryMetaFor(into.Path, into.Kind, &into.Durable, SourceAuto); err != nil {
		return nightlyMerge{}, errors.New("bad kind")
	}
	if strings.TrimSpace(into.Content) == "" || byteLen(into.Content) > MaxMemoryFileBytes || checkMemoryContent(into.Content) != nil {
		return nightlyMerge{}, errors.New("unusable content")
	}
	anyDurable := false
	for _, path := range from {
		anyDurable = anyDurable || byPath[path].Durable
	}
	if into.Durable && !anyDurable {
		return nightlyMerge{}, errors.New("no source is durable, cannot make the result durable")
	}
	for _, path := range from {
		if e := byPath[path]; e.Durable && (!into.Durable || !strings.Contains(into.Content, strings.TrimSpace(e.Content))) {
			return nightlyMerge{}, fmt.Errorf("durable content of %s would be lost", path)
		}
	}
	return nightlyMerge{from: from, into: into}, nil
}

// applyNightly 在一个事务里执行整理：先锁收件箱行，确认碰到的文件还和读到时一样（人这期间改了就整批放弃），
// 再改正、删除、清理、合并（版本来源都记整理），重写 index.md，最后把处理到的时间推到窗口末尾（until 为零值时不推）。
func (m memoryRun) applyNightly(ctx context.Context, plan nightlyPlan, until time.Time) error {
	return m.tx(ctx, func(q *dbgen.Queries) error {
		if _, err := q.LockInbox(ctx, m.inbox); err != nil {
			return err
		}
		rows, err := q.ListRecallMemoryFiles(ctx, m.inbox)
		if err != nil {
			return err
		}
		current := map[string]memoryEntry{}
		for _, row := range rows {
			current[row.Path] = memoryEntry{Path: row.Path, Kind: stringValue(row.Kind), Source: row.Source, Durable: row.Durable, Content: row.Content, Updated: row.UpdatedAt.Time}
		}
		for path, seen := range plan.touched {
			if c, ok := current[path]; !ok || !c.sameContent(seen) {
				return errMemoryChanged
			}
		}
		for _, path := range plan.absent {
			if _, ok := current[path]; ok {
				return errMemoryChanged
			}
		}
		by := MemoryChange{Origin: OriginConsolidate, EventID: m.eventID}
		for _, c := range plan.corrected {
			old := current[c.path]
			meta := MemoryMeta{Kind: old.Kind, Source: old.Source, Durable: old.Durable}
			if err := WriteMemory(ctx, q, m.now, m.inbox, c.path, c.content, meta, by); err != nil {
				return err
			}
		}
		for _, path := range slices.Concat(plan.deleted, plan.removed) {
			if err := DeleteMemory(ctx, q, m.now, m.inbox, path, by); err != nil {
				return err
			}
		}
		for _, merge := range plan.merges {
			meta, err := memoryMetaFor(merge.into.Path, merge.into.Kind, &merge.into.Durable, SourceAuto)
			if err != nil {
				return err
			}
			if err := WriteMemory(ctx, q, m.now, m.inbox, merge.into.Path, merge.into.Content, meta, by); err != nil {
				return err
			}
			for _, path := range merge.from {
				if path != merge.into.Path {
					if err := DeleteMemory(ctx, q, m.now, m.inbox, path, by); err != nil {
						return err
					}
				}
			}
		}
		for _, topic := range plan.topics {
			if err := WriteMemory(ctx, q, m.now, m.inbox, topic.path, topic.content, MemoryMeta{Source: SourceAuto, Durable: true}, by); err != nil {
				return err
			}
		}
		if !plan.empty() {
			if err := reindexMemory(ctx, q, m.now, m.inbox); err != nil {
				return err
			}
		}
		if until.IsZero() {
			return nil
		}
		return q.SetMemoryConsolidatedUntil(ctx, dbgen.SetMemoryConsolidatedUntilParams{Until: timestamp(until), InboxID: m.inbox, StoreID: m.store})
	})
}

// cleanExpired 只清过期 progress/（不调模型、不推处理到的时间）；清理期间记忆被改动就放弃，返回清掉的份数。
func (m memoryRun) cleanExpired(ctx context.Context, load nightlyLoad, expired []string) (int, error) {
	plan := planNightly(nightlyReply{}, load, expired)
	if err := m.applyNightly(ctx, plan, time.Time{}); err != nil {
		if errors.Is(err, errMemoryChanged) {
			return 0, nil
		}
		return 0, err
	}
	return len(plan.removed), nil
}

// nightlyResult 是夜间整理运行留在会话里的一句话：运行记录里点开能看到这晚做了什么或为什么没做。
func nightlyResult(summary string) (RunResult, error) {
	raw, err := json.Marshal([]ai.Message{{Role: ai.RoleAssistant, Content: summary}})
	if err != nil {
		return RunResult{}, err
	}
	return RunResult{Messages: raw, Status: "closed"}, nil
}

// runMemoryNightly 是夜间整理事件的运行：没有新写入就直接结束（不调模型）；
// 送模型的字节数超过上限或当日花费用完就跳过并记日志（处理到的时间不推，下次补）；模型出错、回复解不出按失败返回，运行记录里看得到。
func (r *Runner) runMemoryNightly(ctx context.Context, in RunInput) (RunResult, error) {
	if !allMemoryNightlyEvents(in.Events) {
		return RunResult{}, fmt.Errorf("store ai: memory nightly and other events must run separately")
	}
	ctx, cancel := context.WithTimeout(ctx, nightlyTimeout)
	defer cancel()
	log := r.logger()
	var load nightlyLoad
	if err := in.Tx(ctx, func(q *dbgen.Queries) error {
		var err error
		load, err = loadNightly(ctx, q, in)
		return err
	}); err != nil {
		return RunResult{}, err
	}
	mem := memoryRun{
		tx: in.Tx, tenant: in.TenantID, store: in.StoreID, inbox: in.Inbox.ID, now: in.Now, eventID: runEventID(in.Events), logger: log,
		recordC: aiusage.TxRecorder(aiusage.Tx(in.Tx), log),
	}
	expired := expiredProgress(load.entries, in.Now)
	if !load.from.Before(load.to) {
		return nightlyResult("夜间整理：这段时间已经整理过")
	}
	if len(consolidatable(load.entries)) == 0 || len(load.candidates) == 0 {
		plan := planNightly(nightlyReply{}, load, expired)
		if err := mem.applyNightly(ctx, plan, load.to); err != nil {
			return RunResult{}, err
		}
		return nightlyResult(fmt.Sprintf("夜间整理：没有新写入的记忆，没有调用模型；清掉过期 progress/ %d 份", len(plan.removed)))
	}
	input := nightlyInput(load)
	if len(input) > maxNightlyInputBytes {
		log.Info("store ai: memory nightly skipped, input too large", "inbox_id", in.Inbox.ID, "bytes", len(input), "limit", maxNightlyInputBytes)
		cleaned, err := mem.cleanExpired(ctx, load, expired)
		if err != nil {
			return RunResult{}, err
		}
		return nightlyResult(fmt.Sprintf("夜间整理：要送模型的内容 %d 字节超过上限 %d，今晚跳过；清掉过期 progress/ %d 份", len(input), maxNightlyInputBytes, cleaned))
	}
	model := r.classifierModel(in)
	if model == nil {
		return RunResult{}, ai.ErrNotConfigured
	}
	mem.model = model
	reply, err := mem.ask(ctx, memoryNightlyPrompt, input)
	var quota *ai.DailyLimitError
	if errors.As(err, &quota) {
		log.Info("store ai: memory nightly skipped, daily spend limit reached", "inbox_id", in.Inbox.ID, "limit_yuan", quota.LimitYuan)
		cleaned, err := mem.cleanExpired(ctx, load, expired)
		if err != nil {
			return RunResult{}, err
		}
		return nightlyResult(fmt.Sprintf("夜间整理：今天的 AI 花费已用完，今晚跳过；清掉过期 progress/ %d 份", cleaned))
	}
	if err != nil {
		return RunResult{}, fmt.Errorf("store ai: memory nightly model: %w", err)
	}
	var parsed nightlyReply
	if !parseJSONReply(reply, &parsed) {
		return RunResult{}, errors.New("store ai: memory nightly reply is not valid JSON")
	}
	plan := planNightly(parsed, load, expired)
	if len(plan.dropped) > 0 {
		log.Info("store ai: memory nightly dropped items", "inbox_id", in.Inbox.ID, "dropped", plan.dropped)
	}
	if err := mem.applyNightly(ctx, plan, load.to); err != nil {
		if errors.Is(err, errMemoryChanged) {
			log.Info("store ai: memory nightly skipped, memory changed meanwhile", "inbox_id", in.Inbox.ID)
			return nightlyResult("夜间整理：整理期间记忆被改动，今晚跳过")
		}
		return RunResult{}, err
	}
	paths := func(list []string) string { sort.Strings(list); return strings.Join(list, "、") }
	return nightlyResult(fmt.Sprintf("夜间整理：核对 %d 条，改正 %d 条，删除 %d 条（%s），清理 progress/ %d 份，合并 %d 组，更新主题页 %d 份，丢弃 %d 项不合规的",
		len(load.verify), len(plan.corrected), len(plan.deleted), paths(slices.Clone(plan.deleted)), len(plan.removed), len(plan.merges), len(plan.topics), len(plan.dropped)))
}
