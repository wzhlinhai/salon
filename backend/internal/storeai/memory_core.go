package storeai

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// 常驻规则 core.md（工单 #605，ADR-0018 第 4 层）：夜间整理把主题页里多天反复出现、没被推翻的规则提升进来，被员工推翻的降回主题页；
// 白天只读。每行一条规则「- <规则>（<主题页路径>）」，括号里的主题页路径用来在降级时找回去。
const (
	// minPromoteDays 是提升一条规则至少要引用的不同营业日数：一天是偶然，两天可能是巧合，三天才算反复。
	minPromoteDays = 3
	// coreDemotedSuffix 接在降回主题页的已替代条目末尾，说明它是从 core.md 降回来的。
	coreDemotedSuffix = "（自 core.md 降回）"
)

// nightlyPromotion 是模型要提升进 core.md 的一条规则：Entries 是 Topic 主题页里支撑它的有效条目整行。
type nightlyPromotion struct {
	Rule    string   `json:"rule"`
	Topic   string   `json:"topic"`
	Entries []string `json:"entries"`
}

// nightlyDemotion 是模型要从 core.md 降回主题页的一条规则：Line 是 core.md 里被推翻的整行，Note 是推翻它的窗口内笔记路径或记录编号。
type nightlyDemotion struct {
	Line string `json:"line"`
	Note string `json:"note"`
}

// nightlyCore 是整理之后 core.md 应有的样子；Content 为空表示 core.md 不再有规则，删掉文件。
type nightlyCore struct {
	Content  string
	Promoted int
	Demoted  int
}

func (p nightlyPlan) corePromoted() int {
	if p.core == nil {
		return 0
	}
	return p.core.Promoted
}

func (p nightlyPlan) coreDemoted() int {
	if p.core == nil {
		return 0
	}
	return p.core.Demoted
}

// loadCoreMemory 读本收件箱的 core.md；文件不存在时返回零值（Path 为空）。
func loadCoreMemory(ctx context.Context, q *dbgen.Queries, in dbgen.AiInbox) (memoryEntry, error) {
	file, err := q.GetMemoryFile(ctx, dbgen.GetMemoryFileParams{InboxID: in.ID, Path: coreMemoryPath})
	if errors.Is(err, pgx.ErrNoRows) {
		return memoryEntry{}, nil
	}
	if err != nil {
		return memoryEntry{}, err
	}
	return memoryEntry{Path: file.Path, Kind: stringValue(file.Kind), Source: file.Source, Durable: file.Durable, Content: file.Content, Updated: file.UpdatedAt.Time}, nil
}

func coreLine(rule, topic string) string { return "- " + rule + "（" + topic + "）" }

// parseCoreLine 拆开 core.md 的一行：规则和它来自的主题页路径；格式不对时 topic 为空、规则取去掉「- 」的整行。
func parseCoreLine(line string) (rule, topic string) {
	body, ok := strings.CutPrefix(line, "- ")
	if !ok {
		return line, ""
	}
	i := strings.LastIndex(body, "（")
	if i < 0 || !strings.HasSuffix(body, "）") {
		return body, ""
	}
	path := strings.TrimSuffix(body[i+len("（"):], "）")
	if !isMemoryTopic(path) || !validMemoryPath(path) {
		return body, ""
	}
	return body[:i], path
}

// nonEmptyLines 把正文拆成行，去掉空行。
func nonEmptyLines(content string) []string {
	return slices.DeleteFunc(strings.Split(content, "\n"), func(line string) bool { return strings.TrimSpace(line) == "" })
}

// topicNow 是整理计划里一个主题页写完之后的正文：本晚已经计划写它就取计划里的，没有就取读到的。
func (p nightlyPlan) topicNow(path string, byPath map[string]memoryEntry) string {
	for _, t := range p.topics {
		if t.path == path {
			return t.content
		}
	}
	return byPath[path].Content
}

// setTopic 把一个已有主题页的新正文记进计划（本晚已计划写它就改那一项），并记下它读到时的样子供执行前核对。
func (p *nightlyPlan) setTopic(path, content string, byPath map[string]memoryEntry) {
	for i := range p.topics {
		if p.topics[i].path == path {
			p.topics[i].content = content
			return
		}
	}
	p.topics = append(p.topics, nightlyTopicWrite{path: path, content: content})
	p.touched[path] = byPath[path]
}

// demotedAt 返回主题页里这条规则最近一次从 core.md 降回的营业日期（降级留痕行「已替代（日期）规则（自 core.md 降回）」），没有留痕返回空串。
func demotedAt(topicContent, rule string) string {
	latest := ""
	for _, line := range strings.Split(topicContent, "\n") {
		rest, ok := strings.CutPrefix(line, replacedTopicPrefix)
		if !ok {
			continue
		}
		date, tail, found := strings.Cut(rest, "）")
		if _, err := time.Parse(time.DateOnly, date); err == nil && found && tail == rule+coreDemotedSuffix && date > latest {
			latest = date
		}
	}
	return latest
}

// topicEntryDays 校验 entries 每行都逐字是主题页里仍有效的条目，返回它们覆盖的不同日期；任何一行不合规返回 false。
func topicEntryDays(topicContent string, entries []string) (map[string]bool, bool) {
	lines := strings.Split(topicContent, "\n")
	if len(lines) > 0 {
		lines = lines[1:]
	}
	days := map[string]bool{}
	for _, entry := range entries {
		body, active := topicEntryText(entry)
		if !active || !slices.Contains(lines, entry) {
			return nil, false
		}
		date, _, _ := strings.Cut(strings.TrimPrefix(entry, "- "), " ")
		if _, err := time.Parse(time.DateOnly, date); err != nil || body == "" {
			return nil, false
		}
		days[date] = true
	}
	return days, len(days) > 0
}

// planCore 校验模型的提升和降级，把可执行的部分记进 plan：降级先做（从 core.md 删掉这行，在它记下的主题页末尾追加一行已替代条目），
// 再做提升（至少引用 minPromoteDays 个不同营业日的有效条目，规则不重复），不合规的单项记进 dropped。
// 写完的 core.md 超过 MaxCoreMemoryBytes 时这一晚的提升全部不写（字节数记在 coreOver），降级照常。core.md 被人恢复成手写来源时整个不动。
// candidates 是窗口内笔记路径和本次输入里的记录编号到营业日期的对应；调用方要在主题页的计划做完之后调用，提升引用的条目按写完之后的主题页核对。
func planCore(parsed nightlyReply, load nightlyLoad, byPath map[string]memoryEntry, candidates map[string]string, plan *nightlyPlan, drop func(string, ...any)) {
	if len(parsed.Promote)+len(parsed.Demote) == 0 {
		return
	}
	if load.core.Source == SourceManual {
		drop("core.md was restored by a person: %d promotions and %d demotions ignored", len(parsed.Promote), len(parsed.Demote))
		return
	}
	lines := nonEmptyLines(load.core.Content)
	rules := map[string]bool{}
	demotedRules := map[string]bool{}
	demoted := 0
	for _, d := range parsed.Demote {
		date, noted := candidates[d.Note]
		i := slices.Index(lines, d.Line)
		if i < 0 || !noted {
			drop("demote %q: the line is not in core.md or the note %q is not in this window", d.Line, d.Note)
			continue
		}
		lines = slices.Delete(lines, i, i+1)
		demoted++
		rule, topic := parseCoreLine(d.Line)
		demotedRules[rule] = true
		old, exists := byPath[topic]
		if !exists || old.Source == SourceManual {
			plan.notes = append(plan.notes, fmt.Sprintf("core.md line %q removed without a topic entry: topic %q is missing or hand-written", d.Line, topic))
			continue
		}
		content := plan.topicNow(topic, byPath)
		line := replacedTopicPrefix + date + "）" + rule + coreDemotedSuffix
		next := strings.TrimRight(content, "\n") + "\n" + line + "\n"
		if slices.Contains(strings.Split(content, "\n"), line) {
			continue
		}
		if !validTopicText(line) || byteLen(next) > MaxMemoryFileBytes || checkMemoryContent(next) != nil {
			plan.notes = append(plan.notes, fmt.Sprintf("core.md line %q removed without a topic entry: topic %q cannot take it", d.Line, topic))
			continue
		}
		plan.setTopic(topic, next, byPath)
	}
	for _, line := range lines {
		rule, _ := parseCoreLine(line)
		rules[rule] = true
	}
	var promoted, promotedTopics []string
	for _, p := range parsed.Promote {
		rule := strings.TrimSpace(p.Rule)
		topic, exists := byPath[p.Topic]
		if !isMemoryTopic(p.Topic) || !exists || topic.Source == SourceManual {
			drop("promote %q: %q is not an existing topic written by consolidation", rule, p.Topic)
			continue
		}
		if !validTopicText(rule) || checkMemoryContent(rule) != nil {
			drop("promote %q: the rule must be a single line without phone numbers", rule)
			continue
		}
		days, ok := topicEntryDays(plan.topicNow(p.Topic, byPath), p.Entries)
		if !ok {
			drop("promote %q: entries must be active lines quoted verbatim from %s", rule, p.Topic)
			continue
		}
		// 降级之后不能靠旧证据再提升：降级留痕的日期及之前的条目不计天数，要在那之后另有 minPromoteDays 个营业日。
		if demoted := demotedAt(plan.topicNow(p.Topic, byPath), rule); demoted != "" {
			for day := range days {
				if day <= demoted {
					delete(days, day)
				}
			}
			if len(days) < minPromoteDays {
				drop("promote %q: demoted from core.md on %s, entries after that day cover %d business days, need %d", rule, demoted, len(days), minPromoteDays)
				continue
			}
		}
		if len(days) < minPromoteDays {
			drop("promote %q: entries cover %d business days, need %d", rule, len(days), minPromoteDays)
			continue
		}
		if rules[rule] || demotedRules[rule] {
			continue
		}
		rules[rule] = true
		promoted = append(promoted, rule)
		promotedTopics = append(promotedTopics, p.Topic)
		plan.touched[p.Topic] = topic
		lines = append(lines, coreLine(rule, p.Topic))
	}
	content := func() string {
		if len(lines) == 0 {
			return ""
		}
		return strings.Join(lines, "\n") + "\n"
	}
	if len(promoted) > 0 && byteLen(content()) > MaxCoreMemoryBytes {
		plan.coreOver = byteLen(content())
		for _, rule := range promoted {
			drop("promote %q: core.md would be %d bytes, over the %d limit", rule, plan.coreOver, MaxCoreMemoryBytes)
		}
		lines = lines[:len(lines)-len(promoted)]
		promoted = nil
		// 被丢弃的提升不再依赖它引用的主题页：只因提升才登记的主题页不要求整理期间保持不变（本晚也写了它的保留）。
		for _, topic := range promotedTopics {
			if !slices.ContainsFunc(plan.topics, func(t nightlyTopicWrite) bool { return t.path == topic }) {
				delete(plan.touched, topic)
			}
		}
	}
	if demoted+len(promoted) == 0 {
		return
	}
	plan.core = &nightlyCore{Content: content(), Promoted: len(promoted), Demoted: demoted}
	if load.core.Path == "" {
		plan.absent = append(plan.absent, coreMemoryPath)
	} else {
		plan.touched[coreMemoryPath] = load.core
	}
}
