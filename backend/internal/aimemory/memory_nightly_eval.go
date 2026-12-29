package aimemory

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

//go:embed testdata/memory_nightly_cases.json
var memoryNightlyCaseFile embed.FS

// MemoryNightlyNote 是整理评测用例里的一份记忆；待核对的笔记带写下它那一轮的调用过程（Evidence，已是核对用的文字）。
type MemoryNightlyNote struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	Durable  bool   `json:"durable"`
	Source   string `json:"source,omitempty"`
	Content  string `json:"content"`
	Evidence string `json:"evidence,omitempty"`
}

// MemoryNightlyRecord 是整理评测用例里的一条当天记录：编号、营业日期和已渲染好的内容（和线上同一个格式）。
type MemoryNightlyRecord struct {
	ID   string `json:"id"`
	Date string `json:"date"`
	Kind string `json:"kind,omitempty"`
	Text string `json:"text"`
}

// MemoryNightlyCase 是一条夜间整理评测用例：预置笔记和对应的调用过程，期望哪些被改正、删掉、留着。
// Oracle 是标准答案模型照回的 JSON（只用来录像，不调真实模型）。
type MemoryNightlyCase struct {
	ID          string                `json:"id"`
	Description string                `json:"description"`
	Verify      []MemoryNightlyNote   `json:"verify"`
	Others      []MemoryNightlyNote   `json:"others,omitempty"`
	Records     []MemoryNightlyRecord `json:"records,omitempty"`
	Core        string                `json:"core,omitempty"`
	// BatchBytes 不为 0 时把每批上限调成它（#646）：用小上限把几条记录分成几批，考编排和分批。
	BatchBytes      int               `json:"batch_bytes,omitempty"`
	Oracle          json.RawMessage   `json:"oracle"`
	ExpectCorrected map[string]string `json:"expect_corrected,omitempty"`
	ExpectDeleted   []string          `json:"expect_deleted,omitempty"`
	// ExpectWrongGone 是笔记路径到其中的错误说法：改正或整份删掉都行，只要求错的说法不再留着。
	ExpectWrongGone map[string]string `json:"expect_wrong_gone,omitempty"`
	ExpectKept      []string          `json:"expect_kept,omitempty"`
	ExpectTopics    map[string]string `json:"expect_topics,omitempty"`
	ExpectRecall    map[string]string `json:"expect_recall,omitempty"`
	ExpectCore      string            `json:"expect_core,omitempty"`
	// ExpectBatches 不为 0 时要求分成这么多批，而且每条记录和笔记都处理到（不重不漏）。
	ExpectBatches int `json:"expect_batches,omitempty"`
	// ExpectAbsorbed 是要作为已吸收进主题页删掉的笔记；ExpectTopicsGone 是要并进别的主题页后删掉的主题页。
	ExpectAbsorbed   []string `json:"expect_absorbed,omitempty"`
	ExpectTopicsGone []string `json:"expect_topics_gone,omitempty"`
}

// MemoryNightlySuite 是整理评测用例文件和它的内容哈希。
type MemoryNightlySuite struct {
	Cases []MemoryNightlyCase
	Hash  string
}

// LoadMemoryNightlySuite 读取嵌入的整理评测用例并校验。
func LoadMemoryNightlySuite() (*MemoryNightlySuite, error) {
	raw, err := memoryNightlyCaseFile.ReadFile("testdata/memory_nightly_cases.json")
	if err != nil {
		return nil, err
	}
	var cases []MemoryNightlyCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		return nil, fmt.Errorf("parse memory_nightly_cases.json: %w", err)
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if c.ID == "" || seen[c.ID] {
			return nil, fmt.Errorf("整理用例 id 为空或重复：%q", c.ID)
		}
		seen[c.ID] = true
		if len(c.Verify)+len(c.Records) == 0 || !json.Valid(c.Oracle) {
			return nil, fmt.Errorf("%s: 要有待核对的笔记或当天记录，和合法的 oracle", c.ID)
		}
		if len(c.ExpectCorrected)+len(c.ExpectDeleted)+len(c.ExpectWrongGone)+len(c.ExpectKept)+len(c.ExpectTopics)+len(c.ExpectCore)+c.ExpectBatches+len(c.ExpectAbsorbed)+len(c.ExpectTopicsGone) == 0 {
			return nil, fmt.Errorf("%s: 没有写期望", c.ID)
		}
	}
	sum := sha256.Sum256(raw)
	return &MemoryNightlySuite{Cases: cases, Hash: hex.EncodeToString(sum[:])}, nil
}

// MemoryNightlyOutcome 是一条用例经模型和校验之后真正会执行的整理动作。
type MemoryNightlyOutcome struct {
	Corrected map[string]string
	Deleted   []string
	Removed   []string
	Merged    []string
	Topics    map[string]string
	Core      string // 整理之后的 core.md；没有提升和降级时就是原来的内容
	Dropped   []string
	// Absorbed 是已吸收进主题页删掉的笔记，TopicsGone 是并掉的主题页（#646）。
	Absorbed   []string
	TopicsGone []string
	// Batches 是分成的批数，Pending 是没处理到的记录和笔记（编号或路径）。
	Batches int
	Pending []string
}

// WrongGone 报告笔记 path 里的错误说法 wrong 是不是不再留着：整份删掉，或改正后的正文里没有它。
func (o MemoryNightlyOutcome) WrongGone(path, wrong string) bool {
	content, corrected := o.Corrected[path]
	return slices.Contains(o.Deleted, path) || (corrected && !strings.Contains(content, wrong))
}

// EvalMemoryNightly 按线上同样的输入文字、分批和校验跑一条用例（编排、分析、整理三个角色都调这个模型）：不碰数据库，只换模型。
func EvalMemoryNightly(ctx context.Context, c MemoryNightlyCase, model ai.Model) (MemoryNightlyOutcome, error) {
	updated := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	load := nightlyLoad{from: time.Date(2026, 11, 27, 3, 0, 0, 0, time.UTC), to: time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)}
	entry := func(n MemoryNightlyNote, source string) memoryEntry {
		if n.Source != "" {
			source = n.Source
		}
		return memoryEntry{Path: n.Path, Kind: n.Kind, Source: source, Durable: n.Durable, Content: n.Content, Updated: updated}
	}
	// 笔记和记录按用例里的先后排时间：笔记在前、记录在后，各隔一分钟。
	at := updated
	for _, n := range c.Verify {
		e := entry(n, SourceAuto)
		e.Updated = at
		at = at.Add(time.Minute)
		load.entries = append(load.entries, e)
		load.notes = append(load.notes, nightlyNote{memoryEntry: e, Evidence: n.Evidence, date: updated.Format(time.DateOnly), key: noteKey(e.Path, e.Updated)})
	}
	for _, n := range c.Others {
		load.entries = append(load.entries, entry(n, SourceChat))
	}
	if c.Core != "" {
		load.core = memoryEntry{Path: coreMemoryPath, Source: SourceAuto, Durable: true, Content: c.Core, Updated: updated}
	}
	for _, r := range c.Records {
		kind := r.Kind
		if kind == "" {
			kind = recordKindChat
		}
		load.records = append(load.records, nightlyRecord{id: r.ID, date: r.Date, kind: kind, at: at, key: "record:" + r.ID, text: r.Text})
		at = at.Add(time.Minute)
	}
	limits := NightlyLimits{}.orDefault()
	if c.BatchBytes > 0 {
		limits.Batch = c.BatchBytes
	}
	var replyErr error
	ask := func(ctx context.Context, system, user string) (ai.Message, error) {
		reply, err := model.Chat(ai.WithJSONMode(ctx), []ai.Message{{Role: ai.RoleSystem, Content: system}, {Role: ai.RoleUser, Content: user}}, nil)
		if err == nil && !json.Valid([]byte(reply.Content)) && replyErr == nil {
			replyErr = fmt.Errorf("%s: 回复不是合法 JSON：%s", c.ID, strings.TrimSpace(reply.Content))
		}
		return reply, err
	}
	night := consolidateNight(ctx, load, nil, limits, ask, slog.New(slog.DiscardHandler))
	if night.modelErr != nil && replyErr == nil {
		return MemoryNightlyOutcome{}, night.modelErr
	}
	if replyErr != nil {
		return MemoryNightlyOutcome{}, replyErr
	}
	plan := night.plan
	out := MemoryNightlyOutcome{
		Corrected: map[string]string{}, Topics: map[string]string{}, Core: c.Core, Deleted: plan.deleted, Removed: plan.removed, Dropped: plan.dropped,
		Absorbed: plan.absorbed, TopicsGone: plan.topicDeleted, Batches: night.batches,
	}
	for _, p := range night.pieces {
		if !night.processed[p.key] {
			out.Pending = append(out.Pending, p.id)
		}
	}
	for _, cr := range plan.corrected {
		out.Corrected[cr.path] = cr.content
	}
	for _, m := range plan.merges {
		out.Merged = append(out.Merged, m.into.Path)
	}
	if plan.core != nil {
		out.Core = plan.core.Content
	}
	for _, topic := range plan.topics {
		out.Topics[topic.path] = topic.content
	}
	return out, nil
}
