package aimemory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/airetention"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

// 夜间整理（工单 #600，ADR-0018 第一步；#604 起还从当天记录里提炼，见 memory_records.go；#646 起分编排、分析、整理三个角色，见 memory_nightly_roles.go）：
// 每个收件箱（门店、员工）每个营业日结束后由周期定时器写一个整理事件，运行只做记忆：核对当天自动写下的笔记、提炼当天记录进主题页、
// 清理做完或过期的 progress/、合并重复、维持主题页份数上限、提升和降级常驻规则，不带业务工具。
const (
	// MemoryNightly 是夜间整理的周期定时器 key，也是事件载荷里的 periodic_key。
	MemoryNightly = "memory_nightly"
	// nightlyDelay 是营业日结束（设置 business_day_end）后等多久开始整理，让收尾的操作先存完；整理的内容仍只到营业日结束那一刻。
	nightlyDelay = 30 * time.Minute
	// maxBatchBytes 是分析一批送给模型的字节上限（#646）：原来整晚只调一次模型时它是单次上限，超了整晚跳过（#635）；
	// 现在记录多就分多批。单条记录（maxRecordBytes）和单份笔记加它的调用过程（MaxMemoryFileBytes 加 maxEvidenceBytes）都远小于它，一条总能装进一批。
	maxBatchBytes = 64000
	// maxOrganizeBytes 是整理一次送给模型的字节上限：它要通读全部主题页（最多 MaxTopicPages 份、每份最多 MaxMemoryFileBytes）、
	// core.md 和其他记忆，主题页和 core.md 满了约 168000 字节，其余留给其他记忆（放不下先舍最旧的）。
	maxOrganizeBytes = 192000
	// maxNightlyBytes 是一晚送模型的总字节上限（编排、各批分析和整理合计），也就管住了一晚的总花费：
	// 分析做到再做一批就会挤掉整理的份额时停在当前批，已完成的批照常落盘，水位线只推到已处理的东西，余下的下一晚接着做。
	// 取 5 批满额的分析加一次满额的整理。
	maxNightlyBytes = 5*maxBatchBytes + maxOrganizeBytes
	// maxEvidenceBytes 是一条笔记核对用调用过程的字节上限。
	maxEvidenceBytes = 3000
	// maxEvidenceLineRunes 是调用过程里一行（一条消息或一次工具调用）的字数上限。
	maxEvidenceLineRunes = 500
	// progressExpiry 是 progress/ 文件超过多久没更新就算过期，夜间整理直接清掉（不调模型）。
	progressExpiry = 14 * 24 * time.Hour
	// nightlyTimeout 是一次夜间整理调模型最多花的时间：整次运行受 RunTimeout（4 分钟）管，余下的留给落盘。
	nightlyTimeout = 3 * time.Minute
	// organizeReserve 是留给整理那一次调用的时间：分析做到离期限只剩这么多就停在当前批，算没整理完。
	organizeReserve = time.Minute
	// MaxNightlyBatchBytes / MaxNightlyOrganizeBytes / MaxNightlyBytes / MaxEvidenceBytes 供测试和外层读取默认夜间整理预算上限。
	MaxNightlyBatchBytes    = maxBatchBytes
	MaxNightlyOrganizeBytes = maxOrganizeBytes
	MaxNightlyBytes         = maxNightlyBytes
	MaxEvidenceBytes        = maxEvidenceBytes
	MaxRecordBytes          = maxRecordBytes
)

// IsNightlyEvent 报告事件是不是夜间整理的周期事件。
func IsNightlyEvent(event dbgen.AiInboxEvent) bool {
	return inboxevent.PeriodicKeyOf(event) == MemoryNightly
}

// AllNightlyEvents 报告一批事件是否全部为夜间整理事件。
func AllNightlyEvents(events []dbgen.AiInboxEvent) bool {
	return inboxevent.AllEventsMatch(events, IsNightlyEvent)
}

// lastDayEnd 返回 now 之前最近一个营业日的结束时刻，和 now 所在营业日的结束时刻。
func lastDayEnd(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (last, next time.Time, err error) {
	day, err := settings.BusinessDate(ctx, q, storeID, now)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return settings.BusinessDayRange(ctx, q, storeID, day, day)
}

// nextNightlyDue 返回严格晚于 now 的下一次整理时刻：营业日结束后 nightlyDelay。
func nextNightlyDue(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (time.Time, error) {
	last, next, err := lastDayEnd(ctx, q, storeID, now)
	if err != nil {
		return time.Time{}, err
	}
	if due := last.Add(nightlyDelay); due.After(now) {
		return due, nil
	}
	return next.Add(nightlyDelay), nil
}

// AlignNightlyTimers 每轮把本店门店收件箱和每位在职员工收件箱的夜间整理定时器对齐到营业日结束后 nightlyDelay。
func AlignNightlyTimers(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (int64, error) {
	tenantID, err := q.StoreTenant(ctx, storeID)
	if err != nil {
		return 0, err
	}
	due, err := nextNightlyDue(ctx, q, storeID, now)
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
	for _, owner := range owners {
		inbox, err := inboxevent.EnsureInbox(ctx, q, storeID, owner)
		if err != nil {
			return writes, err
		}
		n, err := inboxevent.EnsurePeriodicTimer(ctx, q, tenantID, storeID, inbox.ID, MemoryNightly, "daily", due, now)
		if err != nil {
			return writes, err
		}
		writes += n
	}
	return writes, nil
}

// nightlyFrom 是这次夜间整理从哪里看起，看到最近一个营业日结束为止：从这个收件箱上次整理处理到的时间接着看，
// 漏跑的日子并在一个窗口里补；从没整理过的收件箱从保留期的起点开始。
// 最早到 DefaultChatTraceRetention 之前：更早的调用过程已经清掉，核对不了。
func nightlyFrom(now time.Time, until *time.Time) time.Time {
	from := now.Add(-airetention.DefaultChatTraceRetention)
	if until != nil && until.After(from) {
		return *until
	}
	return from
}

// nightlyNote 是一份窗口内自动写下、还没处理过的非人手写笔记和写下它那一轮的调用过程（已去掉手机号并截短；拿不到时为空，只归并不核对）。
type nightlyNote struct {
	memoryEntry
	Evidence string
	date     string // 营业日期
	key      string // 在「水位线之后已处理」里的键，见 noteKey
}

// noteKey 是一份笔记在 ai_inboxes.memory_consolidated_done 里的键：路径加更新时间，笔记之后又被改过就是新的一份，要再看。
func noteKey(path string, updated time.Time) string {
	return "note:" + path + "@" + updated.UTC().Format(time.RFC3339Nano)
}

// nightlyLoad 是夜间整理读到的全部输入。
type nightlyLoad struct {
	from, to   time.Time
	entries    []memoryEntry   // notes/、progress/、topics/ 全部（含人手写的，校验要用）
	notes      []nightlyNote   // 窗口内自动写下、还没处理过的非人手写笔记
	records    []nightlyRecord // 窗口内还没处理过、有料的当天记录（#604）
	core       memoryEntry     // core.md（#605）；文件不存在时 Path 为空
	index      string          // index.md 正文，给编排和整理看
	hygiene    HygieneReport   // 确定性记忆卫生预检报告（过期、重复、冲突、损坏表格、过大未索引、相似候选）
	staffNames []string        // 本店员工姓名清单，用于安全合并时识别不同人员
	skipped    []nightlyItem   // 水位线之后上次已经处理过、这次不再读的记录和笔记（#646）
	skips      int32           // 到上次为止连续没整理完的晚数（#635）
}

// loadNightly 在一个事务里读夜间整理要用的一切；只读本收件箱：调用过程按收件箱（员工收件箱还要对话属于这位员工）取。
func loadNightly(ctx context.Context, q *dbgen.Queries, in NightlyInput) (nightlyLoad, error) {
	inbox, err := q.LockInbox(ctx, in.Inbox.ID)
	if err != nil {
		return nightlyLoad{}, err
	}
	var until *time.Time
	if inbox.MemoryConsolidatedUntil.Valid {
		until = &inbox.MemoryConsolidatedUntil.Time
	}
	done := map[string]bool{}
	for _, key := range inbox.MemoryConsolidatedDone {
		done[key] = true
	}
	load := nightlyLoad{skips: inbox.MemoryNightlySkips}
	load.from = nightlyFrom(in.Now, until)
	if load.to, _, err = lastDayEnd(ctx, q, in.StoreID, in.Now); err != nil {
		return load, err
	}
	rows, err := q.ListRecallMemoryFiles(ctx, inbox.ID)
	if err != nil {
		return load, err
	}
	for _, row := range rows {
		load.entries = append(load.entries, memoryEntry{Path: row.Path, Kind: stringValue(row.Kind), Source: row.Source, Durable: row.Durable, Content: row.Content, Updated: row.UpdatedAt.Time})
	}
	if staffRows, err := q.ListStaff(ctx, in.StoreID); err != nil {
		return load, err
	} else {
		for _, member := range staffRows {
			if member.StoreID == in.StoreID && strings.TrimSpace(member.Name) != "" {
				load.staffNames = append(load.staffNames, strings.TrimSpace(member.Name))
			}
		}
	}
	if load.core, err = loadCoreMemory(ctx, q, inbox); err != nil {
		return load, err
	}
	switch index, err := q.GetMemoryFile(ctx, dbgen.GetMemoryFileParams{InboxID: inbox.ID, Path: "index.md"}); {
	case err == nil:
		load.index = index.Content
	case !errors.Is(err, pgx.ErrNoRows):
		return load, err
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
	if load.records, load.skipped, err = loadNightlyRecords(ctx, q, inbox, load.from, load.to, done); err != nil {
		return load, err
	}
	cands = slices.DeleteFunc(cands, func(c dbgen.ListNightlyMemoryCandidatesRow) bool {
		key := noteKey(c.Path, c.UpdatedAt.Time)
		if done[key] {
			load.skipped = append(load.skipped, nightlyItem{key: key, at: c.UpdatedAt.Time})
		}
		return done[key]
	})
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
		evidence, err := nightlyEvidence(ctx, q, inbox, *c.WrittenEventID)
		if err != nil {
			return load, err
		}
		load.notes = append(load.notes, nightlyNote{
			memoryEntry: memoryEntry{Path: c.Path, Kind: stringValue(c.Kind), Source: c.Source, Durable: c.Durable, Content: c.Content, Updated: c.UpdatedAt.Time},
			Evidence:    evidence, date: dates[i].Format(time.DateOnly), key: noteKey(c.Path, c.UpdatedAt.Time),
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

// renderEvidence 把一轮的消息序列渲染成给核对用的文字。
func renderEvidence(messages []ai.Message) string {
	return renderMessages(messages, maxEvidenceBytes, false, false)
}

// renderMessages 把一轮的消息序列渲染成文字：不要系统提示，每行去掉手机号并截短，总量不超过 limit 字节。
// labelStaff 为真时员工本人说的话标「员工：」，其余 user 消息（事件、草稿结果等）仍标「输入：」，让模型分得出谁说的。
// keepUrgent 为真（当天记录）时超限先丢不要紧的行，员工的话、被拒绝的草稿、失败的工具结果最后才丢，行序不变，被略处标「…（略）」；
// 为假（核对用的调用过程）时丢最前面的行。顾客姓名在发给模型时由外发去标识换成代号。
func renderMessages(messages []ai.Message, limit int, labelStaff, keepUrgent bool) string {
	var lines []string
	var urgent []bool
	line := func(prefix, text string, important bool) {
		text = strings.TrimSpace(privacy.ReplacePhones(text, maskedPhone))
		if text != "" {
			lines = append(lines, prefix+truncateRunes(text, maxEvidenceLineRunes))
			urgent = append(urgent, important)
		}
	}
	for _, m := range messages {
		switch m.Role {
		case ai.RoleUser:
			if labelStaff && aiconversations.StaffSpoke(m) {
				line("员工：", m.Content, true)
			} else {
				line("输入：", m.Content, aiconversations.HasRejectedDraft(m))
			}
		case ai.RoleAssistant:
			line("AI：", m.Content, false)
			for _, call := range m.ToolCalls {
				line("AI 调用 "+call.Name+"：", call.Arguments, false)
			}
		case ai.RoleTool:
			line("工具结果：", m.Content, m.Failed)
		}
	}
	if keepUrgent {
		return renderKeepingUrgent(lines, urgent, limit)
	}
	// 超限时丢最前面的行、留最后的行：本轮的工具结果在末尾，最要紧。
	const cut = "…（前面的略）\n"
	size, keep := len(cut), len(lines)
	for keep > 0 && size+len(lines[keep-1])+1 <= limit {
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

// renderKeepingUrgent 从前往后丢不要紧的行，直到放得下；要紧的行本身超限时再从最旧的要紧行丢起。
func renderKeepingUrgent(lines []string, urgent []bool, limit int) string {
	kept := make([]bool, len(lines))
	for i := range kept {
		kept[i] = true
	}
	render := func() string {
		var b strings.Builder
		gap := false
		for i, l := range lines {
			if !kept[i] {
				if !gap {
					b.WriteString("…（略）\n")
				}
				gap = true
				continue
			}
			gap = false
			b.WriteString(l + "\n")
		}
		return b.String()
	}
	out := render()
	for len(out) > limit {
		drop := -1
		for _, wantUrgent := range []bool{false, true} {
			for i := range lines {
				if kept[i] && urgent[i] == wantUrgent {
					drop = i
					break
				}
			}
			if drop >= 0 {
				break
			}
		}
		if drop < 0 {
			return ""
		}
		kept[drop] = false
		out = render()
	}
	return out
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
	absorbed  []string // 已吸收进主题页、整理删掉的笔记（#646）
	merges    []nightlyMerge
	topics    []nightlyTopicWrite
	// topicDeleted 是并进别的主题页后删掉的主题页（#646）。
	topicDeleted []string
	core         *nightlyCore // 整理之后 core.md 应有的样子；没有提升和降级时为空
	coreOver     int          // 提升后 core.md 会超过 MaxCoreMemoryBytes 时它的字节数（这一晚的提升因此全部不写）
	notes        []string     // 要记日志但不算丢弃的事（例如降级时主题页不存在，只从 core.md 删了这行）
	dropped      []string
	overCap      []string // 主题页超过 MaxTopicPages、这一晚没写的新开主题页（#646）
	touched      map[string]memoryEntry
	absent       []string // 加载时尚不存在的目标路径：执行前要确认仍不存在
}

type nightlyCorrection struct {
	path    string
	content string
}

func (p nightlyPlan) empty() bool {
	return len(p.corrected)+len(p.deleted)+len(p.removed)+len(p.absorbed)+len(p.merges)+len(p.topics)+len(p.topicDeleted) == 0 && p.core == nil
}

// planMerge 校验一次合并：来源至少两份、都是非人手写的 notes/、没被别的动作碰过；合并后的文件路径合法、不占人手写的路径、
// 种类合规、不含手机号、不超大小，来源里 durable 的内容原文留下且合并后 durable；非完全相同的合并必须通过语义一致闸门，
// 并在合并后正文末尾追加来源与原文留痕以便追溯和恢复。
func planMerge(from []string, into consolidatedFile, byPath map[string]memoryEntry, touched map[string]memoryEntry, newTargets []string, staffNames []string) (nightlyMerge, error) {
	if len(from) < 2 || len(slices.Compact(slices.Sorted(slices.Values(from)))) != len(from) {
		return nightlyMerge{}, errors.New("needs at least two distinct sources")
	}
	sources := make([]memoryEntry, 0, len(from))
	for _, path := range from {
		e, ok := byPath[path]
		if _, busy := touched[path]; !ok || busy || e.Source == SourceManual || !strings.HasPrefix(path, "notes/") {
			return nightlyMerge{}, fmt.Errorf("source %q cannot be merged", path)
		}
		sources = append(sources, e)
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
	if err := CheckSafeNoteMerge(sources, staffNames); err != nil {
		return nightlyMerge{}, err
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
	into.Content = AppendMergeProvenance(into.Content, sources)
	return nightlyMerge{from: from, into: into}, nil
}

// nightlyProgress 是一晚整理之后收件箱的整理进度：水位线、水位线之后已经处理过的键（#646）、连续没整理完的晚数（#635）。
type nightlyProgress struct {
	until time.Time
	done  []string
	skips int32
}

// progress 算这一晚之后的整理进度：全部处理完，水位线推到窗口末尾、清空已处理的键、连续晚数归零；
// 有没处理成的（某批失败、停在了上限、单条过大），水位线推到其中最早的那条，它之后已处理的键记下，下次不再看。
// 一晚的上限或单条过大没整理完、某批分析或整理失败（模型出错、超时、回复解不出）都算这一晚没整理完，连续晚数加一；花费用完不算（下一晚照常补）。
func (o nightlyOutcome) progress(load nightlyLoad) nightlyProgress {
	var pending []time.Time
	for _, p := range o.pieces {
		if !o.processed[p.key] {
			pending = append(pending, p.at)
		}
	}
	out := nightlyProgress{until: load.to, skips: load.skips}
	switch {
	case o.behind:
		out.skips++
	case len(pending) == 0:
		out.skips = 0
	}
	if len(pending) == 0 {
		return out
	}
	out.until = slices.MinFunc(pending, time.Time.Compare)
	for _, p := range o.pieces {
		if o.processed[p.key] && !p.at.Before(out.until) {
			out.done = append(out.done, p.key)
		}
	}
	for _, item := range load.skipped {
		if !item.at.Before(out.until) {
			out.done = append(out.done, item.key)
		}
	}
	slices.Sort(out.done)
	return out
}

// applyNightly 在一个事务里执行整理：先锁收件箱行，确认碰到的文件还和读到时一样（人这期间改了就整批放弃），
// 再改正、删除、清理、合并（版本来源都记整理），重写 index.md，最后写整理进度（progress 为空时不写）。
func (m memoryRun) applyNightly(ctx context.Context, plan nightlyPlan, progress *nightlyProgress) error {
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
		if core, err := loadCoreMemory(ctx, q, dbgen.AiInbox{ID: m.inbox}); err != nil {
			return err
		} else if core.Path != "" {
			current[core.Path] = core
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
			if err := m.write(ctx, q, c.path, c.content, meta, by); err != nil {
				return err
			}
		}
		for _, path := range slices.Concat(plan.deleted, plan.removed, plan.absorbed, plan.topicDeleted) {
			if err := StoreDeleteMemory(ctx, q, m.now, m.inbox, WriterNightly, path, by); err != nil {
				return err
			}
		}
		for _, merge := range plan.merges {
			meta, err := memoryMetaFor(merge.into.Path, merge.into.Kind, &merge.into.Durable, SourceAuto)
			if err != nil {
				return err
			}
			if err := m.write(ctx, q, merge.into.Path, merge.into.Content, meta, by); err != nil {
				return err
			}
			for _, path := range merge.from {
				if path != merge.into.Path {
					if err := StoreDeleteMemory(ctx, q, m.now, m.inbox, WriterNightly, path, by); err != nil {
						return err
					}
				}
			}
		}
		for _, topic := range plan.topics {
			if err := m.write(ctx, q, topic.path, topic.content, MemoryMeta{Source: SourceAuto, Durable: true}, by); err != nil {
				return err
			}
		}
		if plan.core != nil {
			var err error
			if plan.core.Content == "" {
				err = StoreDeleteMemory(ctx, q, m.now, m.inbox, WriterNightly, coreMemoryPath, by)
			} else {
				err = m.write(ctx, q, coreMemoryPath, plan.core.Content, MemoryMeta{Source: SourceAuto, Durable: true}, by)
			}
			if err != nil {
				return err
			}
		}
		scrubbed, err := scrubInboxMemory(ctx, q, m.now, m.store, m.inbox, by)
		if err != nil {
			return err
		}
		if scrubbed > 0 {
			m.logger.Info("store ai: memory nightly removed customer names or phone numbers left in memory", "inbox_id", m.inbox, "files", scrubbed)
		}
		if !plan.empty() || scrubbed > 0 {
			if err := reindexMemory(ctx, q, m.now, m.inbox); err != nil {
				return err
			}
		}
		if progress == nil {
			return nil
		}
		return q.SetMemoryNightlyProgress(ctx, dbgen.SetMemoryNightlyProgressParams{
			Until: timestamp(progress.until), Done: progress.done, Skips: progress.skips, InboxID: m.inbox, StoreID: m.store,
		})
	})
}

// write 是夜间整理的一次写入：走 StoreWriteMemory(WriterNightly)，统一执行路径权限、手机号检查、去顾客名和版本记录。
func (m memoryRun) write(ctx context.Context, q *dbgen.Queries, path, content string, meta MemoryMeta, by MemoryChange) error {
	return StoreWriteMemory(ctx, q, m.now, m.store, m.inbox, WriterNightly, path, content, meta, by)
}

// NightlyInput 是一次夜间记忆整理运行所需的全部输入与外部依赖注入。
type NightlyInput struct {
	TenantID    uuid.UUID
	StoreID     uuid.UUID
	Inbox       dbgen.AiInbox
	Events      []dbgen.AiInboxEvent
	Now         time.Time
	Tx          TxFunc
	Model       ai.Model
	MaxAttempts int
	Limits      NightlyLimits
	Logger      *slog.Logger
}

// NightlyResult 是夜间记忆整理运行产生的会话摘要结果。
type NightlyResult struct {
	Messages json.RawMessage
	Status   string
}

// nightlyResult 是夜间整理运行留在会话里的一句话：运行记录里点开能看到这晚做了什么或为什么没做。
func nightlyResult(summary string) (NightlyResult, error) {
	raw, err := json.Marshal([]ai.Message{{Role: ai.RoleAssistant, Content: summary}})
	if err != nil {
		return NightlyResult{}, err
	}
	return NightlyResult{Messages: raw, Status: "closed"}, nil
}

// RunNightly 执行夜间记忆整理：没有新写入就直接结束（不调模型）；有就分批分析、再整理一次（见 consolidateNight），
// 处理完的部分落盘、水位线推到已处理的地方。当天花费在第一批之前就用完时跳过（水位线不推，下次补）；
// 一批都没成、又有模型出错或回复解不出时按失败返回，运行记录里看得到。
func RunNightly(ctx context.Context, in NightlyInput) (NightlyResult, error) {
	if !AllNightlyEvents(in.Events) {
		return NightlyResult{}, fmt.Errorf("store ai: memory nightly and other events must run separately")
	}
	baseLog := in.Logger
	if baseLog == nil {
		baseLog = slog.Default()
	}
	log := baseLog.With("inbox_id", in.Inbox.ID)
	var load nightlyLoad
	if err := in.Tx(ctx, func(q *dbgen.Queries) error {
		var err error
		load, err = loadNightly(ctx, q, in)
		return err
	}); err != nil {
		return NightlyResult{}, err
	}
	mem := memoryRun{
		tx: in.Tx, tenant: in.TenantID, store: in.StoreID, inbox: in.Inbox.ID, now: in.Now, eventID: RunEventID(in.Events), logger: log,
		recordC: aiusage.TxRecorder(aiusage.Tx(in.Tx), log),
	}
	report := RunMemoryHygiene(knowledgeDocsFromEntries(load.entries), load.index, load.core.Content, in.Now, HygieneConfig{StaffNames: load.staffNames})
	load.hygiene = report
	expired := report.ExpiredProgress
	dupSet := make(map[string]bool, len(report.DuplicateNotes))
	for _, p := range report.DuplicateNotes {
		dupSet[p] = true
	}
	if !load.from.Before(load.to) {
		return nightlyResult("夜间整理：这段时间已经整理过")
	}
	if len(dupSet) > 0 {
		load.notes = slices.DeleteFunc(load.notes, func(n nightlyNote) bool { return dupSet[n.Path] })
	}
	limits := in.Limits.orDefault()
	if len(load.notes) == 0 && len(load.records) == 0 {
		out := consolidateNight(ctx, load, expired, limits, nil, log)
		applyHygieneDuplicates(&out.plan, load.entries, report.DuplicateNotes)
		if err := mem.applyNightly(ctx, out.plan, &nightlyProgress{until: load.to}); err != nil {
			return NightlyResult{}, err
		}
		return nightlyResult(fmt.Sprintf("夜间整理：没有新写入的记忆，也没有有料的当天记录，没有调用模型；清掉过期 progress/ %d 份，去重重复笔记 %d 份", len(out.plan.removed), len(report.DuplicateNotes)))
	}
	if in.Model == nil {
		return NightlyResult{}, ai.ErrNotConfigured
	}
	mem.model = in.Model
	callCtx, cancel := context.WithTimeout(ctx, nightlyTimeout)
	defer cancel()
	out := consolidateNight(callCtx, load, expired, limits, mem.ask, log)
	applyHygieneDuplicates(&out.plan, load.entries, report.DuplicateNotes)
	if len(out.processed) == 0 && out.quota != nil {
		log.Info("store ai: memory nightly skipped, daily spend limit reached", "limit_yuan", out.quota.LimitYuan)
		if err := mem.applyNightly(ctx, out.plan, nil); err != nil && !errors.Is(err, errMemoryChanged) {
			return NightlyResult{}, err
		}
		return nightlyResult(fmt.Sprintf("夜间整理：今天的 AI 花费已用完，今晚跳过；清掉过期 progress/ %d 份", len(out.plan.removed)))
	}
	if len(out.processed) == 0 && out.modelErr != nil {
		maxAttempts := in.MaxAttempts
		if maxAttempts <= 0 {
			maxAttempts = 3
		}
		// 事件会按 MaxAttempts 重试，最后一次仍然一批都没成才算这一晚没整理完：连续晚数加一（重试的几次不重复加），否则一直失败的记录永远不会告警。
		if slices.ContainsFunc(in.Events, func(e dbgen.AiInboxEvent) bool { return int(e.Attempts) >= maxAttempts }) {
			out.behind = true
			progress := out.progress(load)
			if err := mem.applyNightly(ctx, out.plan, &progress); err != nil && !errors.Is(err, errMemoryChanged) {
				return NightlyResult{}, err
			}
		}
		return NightlyResult{}, fmt.Errorf("store ai: memory nightly model: %w", out.modelErr)
	}
	plan := out.plan
	if len(plan.dropped) > 0 {
		log.Info("store ai: memory nightly dropped items", "dropped", plan.dropped)
	}
	if plan.coreOver > 0 {
		log.Info("store ai: memory nightly did not promote, core.md would be over the limit", "bytes", plan.coreOver, "limit", MaxCoreMemoryBytes)
	}
	if len(plan.notes) > 0 {
		log.Info("store ai: memory nightly core.md notes", "notes", plan.notes)
	}
	progress := out.progress(load)
	if err := mem.applyNightly(ctx, plan, &progress); err != nil {
		if errors.Is(err, errMemoryChanged) {
			log.Info("store ai: memory nightly skipped, memory changed meanwhile")
			return nightlyResult("夜间整理：整理期间记忆被改动，今晚跳过")
		}
		return NightlyResult{}, err
	}
	if out.quota != nil {
		out.notes = append(out.notes, "今天的 AI 花费用完，余下的留到下次")
	}
	if progress.skips >= storeobs.NightlyBehindAlertNights {
		log.Info("store ai: memory nightly behind for consecutive nights", "nights", progress.skips)
	}
	paths := func(list []string) string { sort.Strings(list); return strings.Join(list, "、") }
	summary := fmt.Sprintf("夜间整理：%d 条记录和笔记分 %d 批分析（失败 %d 批），处理 %d 条、留到下次 %d 条；核对后改正 %d 条，删除 %d 条（%s）；"+
		"清理 progress/ %d 份，合并笔记 %d 组，删掉已吸收的笔记 %d 份，更新主题页 %d 份、并掉 %d 份，提升常驻规则 %d 条、降级 %d 条，丢弃 %d 项不合规的",
		len(out.pieces), out.batches, out.failed, out.analyzed(), len(out.pieces)-out.analyzed(), len(plan.corrected), len(plan.deleted), paths(slices.Clone(plan.deleted)),
		len(plan.removed), len(plan.merges), len(plan.absorbed), len(plan.topics), len(plan.topicDeleted), plan.corePromoted(), plan.coreDemoted(), len(plan.dropped))
	if !out.organized {
		summary += "；没有整理"
	}
	if len(out.notes) > 0 {
		summary += "。" + strings.Join(out.notes, "；")
	}
	return nightlyResult(summary)
}

type nightlyHygiene struct {
	expired  []string
	dupNotes []string
	dupSet   map[string]bool
}

// nightlyHygienePrePass 保留给既有内部测试调用，直接委托给 RunMemoryHygiene。
func nightlyHygienePrePass(entries []memoryEntry, now time.Time) nightlyHygiene {
	report := RunMemoryHygiene(knowledgeDocsFromEntries(entries), "", "", now, HygieneConfig{})
	dupSet := make(map[string]bool, len(report.DuplicateNotes))
	for _, p := range report.DuplicateNotes {
		dupSet[p] = true
	}
	return nightlyHygiene{
		expired:  report.ExpiredProgress,
		dupNotes: report.DuplicateNotes,
		dupSet:   dupSet,
	}
}

func applyHygieneDuplicates(plan *nightlyPlan, entries []memoryEntry, dupNotes []string) {
	if len(dupNotes) == 0 {
		return
	}
	byPath := make(map[string]memoryEntry, len(entries))
	for _, e := range entries {
		byPath[e.Path] = e
	}
	if plan.touched == nil {
		plan.touched = map[string]memoryEntry{}
	}
	for _, path := range dupNotes {
		if slices.Contains(plan.deleted, path) || slices.Contains(plan.removed, path) || slices.Contains(plan.absorbed, path) {
			continue
		}
		plan.deleted = append(plan.deleted, path)
		if e, ok := byPath[path]; ok {
			plan.touched[path] = e
		}
	}
}
