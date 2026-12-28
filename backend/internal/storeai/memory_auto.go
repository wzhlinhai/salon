package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

const (
	// maxRecallFiles 是一次评测预置召回最多挑出的记忆份数（给 RecalledMemory 用）。
	maxRecallFiles = 5
	// maxRecallBytes 是评测预置召回正文的总字节上限（给 RecalledMemory 用）。
	maxRecallBytes = 6000
	// maxPassiveRecallChunks 是线上每轮被动召回最多带入的高置信段落数；更多内容由模型按需调用 search_knowledge 检索。
	maxPassiveRecallChunks = 3
	// maxPassiveRecallBytes 是线上每轮被动召回的严格字节预算（≤2KB），避免无差别灌入大块多文件噪音。
	maxPassiveRecallBytes = 2048
	// minPassiveRelevance 是被动召回进入上下文的最低相关度门槛，低于该阈值的不主动注入。
	minPassiveRelevance  = 0.30
	maxCatalogTitleRunes = 60
	recallSearchHint     = "\n（以上为高置信摘要，如需完整门店规则、历史主题或更多笔记，请调用 search_knowledge 工具按主题检索。）\n"
	maskedPhone          = "[手机号]"
)

const memoryRecallPrompt = "你是门店 AI 的记忆检索员。下面给你本收件箱的记忆目录和这一次员工说的话或收到的事件，" +
	"挑出来的记忆是给这一次办事用的背景，挑对处理这一次最可能有用的，最多 5 份，没有相关的就返回空列表。" +
	"输出一个 JSON 对象：{\"paths\":[\"文件路径\"]}。"

// memoryRun 是一次运行里记忆召回和夜间整理的环境；都只在本收件箱的租约内同步做。
type memoryRun struct {
	model   ai.Model
	tx      ClassifyTx
	tenant  uuid.UUID
	store   uuid.UUID
	inbox   uuid.UUID
	now     time.Time
	eventID *uuid.UUID // 本次运行处理的收件箱事件，记进记忆版本的来源
	logger  *slog.Logger
	recordC ai.CallRecorder
}

// memoryRunFor 用分类器同款配置（没有时用主模型）建一次运行的记忆环境；没有可用模型时返回 false。
func (r *Runner) memoryRunFor(in RunInput) (memoryRun, bool) {
	model := r.classifierModel(in)
	if model == nil {
		return memoryRun{}, false
	}
	return memoryRun{
		model: model, tx: in.Tx, tenant: in.TenantID, store: in.StoreID, inbox: in.Inbox.ID, now: in.Now, eventID: runEventID(in.Events), logger: r.logger(),
		recordC: aiusage.TxRecorder(aiusage.Tx(in.Tx), r.logger()),
	}, true
}

func (r *Runner) classifierModel(in RunInput) ai.Model {
	if r.Classifier != nil {
		return r.deidentify(r.gate(r.Classifier(), in), in)
	}
	if r.Model == nil {
		return nil
	}
	return r.deidentify(r.gate(r.Model(), in), in)
}

// ask 调一次记忆模型（run_kind memory，记用量），开 JSON 模式：调用者的提示都要求回一个 JSON 对象，回复交给 parseJSONReply。
func (m memoryRun) ask(ctx context.Context, system, user string) (ai.Message, error) {
	return ai.ChatRecorded(ai.WithJSONMode(ctx), m.model, []ai.Message{
		{Role: ai.RoleSystem, Content: system}, {Role: ai.RoleUser, Content: user},
	}, nil, ai.ModelCall{
		TenantID: m.tenant, StoreID: m.store, RunKind: ai.RunKindMemory, InboxID: &m.inbox, CalledAt: m.now,
	}, m.recordC)
}

// memoryEntry 是 notes/、progress/ 或 topics/ 下的一份记忆。
type memoryEntry struct {
	Path    string
	Kind    string
	Source  string
	Durable bool
	Content string
	// Updated 供检索时效衰减和夜间整理（清理过期文件）使用；整理比较两份记忆正文是否一致时不看它。
	Updated time.Time
}

// sameContent 报告两份记忆的路径、种类、来源、耐久度和正文都一样（不比较更新时间）。
func (e memoryEntry) sameContent(o memoryEntry) bool {
	return e.Path == o.Path && e.Kind == o.Kind && e.Source == o.Source && e.Durable == o.Durable && e.Content == o.Content
}

func (m memoryRun) entries(ctx context.Context, includeTopics bool) ([]memoryEntry, error) {
	var out []memoryEntry
	err := m.tx(ctx, func(q *dbgen.Queries) error {
		if includeTopics {
			rows, err := q.ListRecallMemoryFiles(ctx, m.inbox)
			for _, row := range rows {
				out = append(out, recallEntry(memoryEntry{
					Path: row.Path, Kind: stringValue(row.Kind), Source: row.Source, Durable: row.Durable, Content: row.Content, Updated: row.UpdatedAt.Time,
				}))
			}
			return err
		}
		rows, err := q.ListMemoryNotes(ctx, m.inbox)
		if err != nil {
			return err
		}
		for _, row := range rows {
			out = append(out, memoryEntry{Path: row.Path, Kind: stringValue(row.Kind), Source: row.Source, Durable: row.Durable, Content: row.Content, Updated: row.UpdatedAt.Time})
		}
		return nil
	})
	return out, err
}

func indexTitleRunes(line string, limit int) string {
	return truncateRunes(strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "# ")), limit)
}

// parseJSONReply 把 JSON 模式下模型的回复严格解成 v：被长度截断的回复、带前置解释或代码围栏的回复都解不出，返回 false。
func parseJSONReply(reply ai.Message, v any) bool {
	return !reply.Truncated && json.Unmarshal([]byte(reply.Content), v) == nil
}

// recall 用确定性父子段落 BM25 在本收件箱的 notes/、progress/、topics/ 里挑出高置信的紧凑摘要卡（≤2KB XML 元数据），
// 不再无差别灌入整批多文件正文，也不额外消耗记忆模型调用；需要更深门店规则或历史笔记时由模型主动调用 search_knowledge。
// 没有笔记、没有高置信命中或读库出错时返回空字符串，从不让运行失败。
func (m memoryRun) recall(ctx context.Context, query string) string {
	cleanQuery := strings.TrimSpace(query)
	if cleanQuery == "" {
		return ""
	}
	entries, err := m.entries(ctx, true)
	if err != nil {
		m.logger.Warn("store ai: recall load memory", "inbox_id", m.inbox, "err", err)
		return ""
	}
	if len(entries) == 0 {
		return ""
	}
	_, span := aitrace.StartRetrieval(ctx, "passive_recall", utf8.RuneCountInString(cleanQuery))
	spanDone := false
	defer aitrace.EndOnPanic(span, &spanDone)

	docs := make([]KnowledgeDoc, len(entries))
	for i, e := range entries {
		docs[i] = KnowledgeDoc{
			Path:      e.Path,
			Kind:      e.Kind,
			Source:    e.Source,
			Durable:   e.Durable,
			Content:   e.Content,
			UpdatedAt: e.Updated,
		}
	}
	envelopeOverhead := byteLen(aiconversations.RecallHeader) + byteLen(recallSearchHint) + 256
	bodyBudget := max(256, maxPassiveRecallBytes-envelopeOverhead)
	res := SearchKnowledge(docs, cleanQuery, KnowledgeSearchOptions{
		Category: KnowledgeCategoryAll,
		Limit:    maxPassiveRecallChunks,
		MaxBytes: bodyBudget,
		Now:      m.now,
	})
	var kept []KnowledgeChunkHit
	for _, chunk := range res.Chunks {
		if chunk.Relevance >= minPassiveRelevance {
			kept = append(kept, chunk)
		}
	}
	res.Chunks = kept
	res.Returned = len(kept)
	if res.Returned < res.TotalHits {
		res.Truncated = true
	}
	sources := uniqueHitSources(res.Chunks)
	aitrace.RetrievalDone(span, aitrace.RetrievalResult{
		TotalHits: res.TotalHits,
		Returned:  res.Returned,
		Truncated: res.Truncated,
		Sources:   sources,
		// 不向 OTel span 写入查询文本（即使 AI_OTEL_CAPTURE_CONTENT=on），防止员工消息里的顾客姓名泄露。
	}, "")
	spanDone = true

	if len(res.Chunks) == 0 {
		return ""
	}
	return aiconversations.RecallHeader + FormatKnowledgeXML(res) + recallSearchHint
}

func recallSection(e memoryEntry) string {
	return fmt.Sprintf("--- %s [%s]\n%s\n", e.Path, e.Kind, e.Content)
}

var asciiToken = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9_-]+`)

// renderRecall 按挑选顺序拼召回正文，最多 5 份、总共不超过 6000 字节，放不下的那份起整份舍掉；没有就返回空。
// 仅供 RecalledMemory（离线评测预置记忆）使用。
func renderRecall(picked []memoryEntry) string {
	var b strings.Builder
	used := 0
	for i, e := range picked {
		if i == maxRecallFiles {
			break
		}
		section := recallSection(e)
		if used+byteLen(section) > maxRecallBytes {
			break
		}
		used += byteLen(section)
		b.WriteString(section)
	}
	if b.Len() == 0 {
		return ""
	}
	return aiconversations.RecallHeader + b.String()
}

func recallEntry(e memoryEntry) memoryEntry {
	if isMemoryTopic(e.Path) {
		e.Kind = "topic"
		e.Content = activeTopicContent(e.Content)
	}
	return e
}

// RecalledMemory 把评测用例预置的几份记忆拼成和线上召回一样的记忆区块文字；只给评测用。
func RecalledMemory(files []MemoryFileContent) string {
	picked := make([]memoryEntry, len(files))
	for i, f := range files {
		picked[i] = recallEntry(memoryEntry{Path: f.Path, Kind: f.Kind, Source: f.Source, Durable: f.Durable, Content: f.Content})
	}
	return renderRecall(picked)
}

type consolidatedFile struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Durable bool   `json:"durable"`
	Content string `json:"content"`
}

// consolidatable 是整理可以动的记忆：人手写的（source 为 manual）不交给模型，也不会被整理删掉或改写。
func consolidatable(entries []memoryEntry) []memoryEntry {
	return slices.DeleteFunc(slices.Clone(entries), func(e memoryEntry) bool { return e.Source == SourceManual })
}

var errMemoryChanged = errors.New("memory changed during the nightly run")
