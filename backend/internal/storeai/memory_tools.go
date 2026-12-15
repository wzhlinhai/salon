package storeai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/aitrace"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

const (
	// maxIndexLineRunes 是 index.md 每行里文件首行最多保留的字数。
	maxIndexLineRunes = 60
	// indexTailReserveBytes 给 index.md 末尾的「另有 N 个未列出」留的字节数。
	indexTailReserveBytes = 120
)

// memoryGuidePrompt 是后台运行和员工对话的系统提示里逐字不变的记忆说明。
const memoryGuidePrompt = "记忆（memory_write 等工具）：免得重复犯错。" +
	"回答或办事前先看记忆：常驻记忆有相关要求就照着办；挑出的记忆只作参考，与员工这次说的冲突以这次为准。" +
	"instructions.md（人写的门店要求）和 core.md（夜间整理提升的常驻规则）只读、照着办；index.md 系统维护的目录；reported.md 记已告诉过谁什么，不重复说；" +
	"progress/ 记进行中的事（做了什么、还剩什么、在等谁或请求编号），好接着办，做完删掉；" +
	"notes/ 记员工让记的偏好、纠正和门店做法，标 kind（preference、correction、practice），没明说要记的由夜间整理提炼，白天不必写；topics/ 是夜间整理的主题页，白天只读。" +
	"什么值得记由你判断，拿不准就不记。不写顾客姓名和手机号，顾客只记编号；业务库里查得到的（顾客喜好、发质、价格、余额等）不抄进记忆，只存编号。\n"

// memoryTools 是后台运行和员工对话给模型的四个记忆工具，作用于本次运行所属的收件箱；顺序固定（405b）。
var memoryTools = []ops.Tool{
	{
		Name: "memory_list", Description: "列出本收件箱的记忆文件：路径、字节数、更新时间。",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name: "memory_read", Description: "读一个记忆文件；文件不存在时 exists 为 false。",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"path": map[string]any{"type": "string"}},
			"required":   []string{"path"},
		},
	},
	{
		Name: "memory_write", Description: "写入或覆盖一个记忆文件，只能写 notes/<名>.md、progress/<名>.md 和 reported.md；instructions.md 只读，index.md 由系统维护。" +
			"写 notes/ 下的文件必须给 kind：preference 是员工的偏好，correction 是员工纠正过的做法，practice 是门店的做法；progress/ 下的文件是进行中的事，不用给 kind。" +
			"durable 默认 true（永久）；false 表示只是暂时的记忆，以后整理时可以清掉。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":    map[string]any{"type": "string"},
				"content": map[string]any{"type": "string"},
				"kind":    map[string]any{"type": "string", "enum": []string{KindPreference, KindCorrection, KindPractice}},
				"durable": map[string]any{"type": "boolean"},
			},
			"required": []string{"path", "content"},
		},
	},
	{
		Name: "memory_delete", Description: "删除 notes/ 或 progress/ 下的一个记忆文件，例如事做完了删掉对应的 progress 文件。",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"path": map[string]any{"type": "string"}},
			"required":   []string{"path"},
		},
	},
}

// SearchKnowledgeName 是按需检索知识库与记忆的只读工具名。
const SearchKnowledgeName = "search_knowledge"

// searchKnowledgeTool 是按关键词和类别按需检索本收件箱知识的只读工具，返回结构化 XML 元数据段落。
var searchKnowledgeTool = ops.Tool{
	Name: SearchKnowledgeName,
	Description: "按关键词和业务类别按需检索本收件箱的知识与记忆（instructions.md、core.md、topics/、notes/、progress/），" +
		"返回带来源、更新日期、相关度和截断标记的结构化 XML 段落；需要门店政策、历史经验或专项笔记时调用。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "检索关键词或问题"},
			"category": map[string]any{
				"type":        "string",
				"enum":        []string{KnowledgeCategoryAll, KnowledgeCategoryTopic, KnowledgeCategoryNote, KnowledgeCategoryProgress, KnowledgeCategoryCore, KnowledgeCategoryPolicy},
				"default":     KnowledgeCategoryAll,
				"description": "按知识类别过滤：all 全部、policy 门店规矩、core 常驻规则、topic 主题页、note 笔记、progress 进行中",
			},
			"since_days": map[string]any{"type": "integer", "minimum": 1, "description": "可选：只检索最近 N 天内更新的文档"},
			"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": maxKnowledgeLimit, "default": defaultKnowledgeLimit, "description": "最多返回段落数（默认 5，最大 10）"},
		},
		"required": []string{"query"},
	},
}

// memoryTool 是一次运行里记忆工具的执行环境：每个工具各自一个短事务，作用于 inboxID 这一个收件箱。
type memoryTool struct {
	tx      func(context.Context, func(*dbgen.Queries) error) error
	inboxID uuid.UUID
	now     time.Time
	eventID *uuid.UUID // 本次运行处理的收件箱事件，记进记忆版本的来源；没有事件时为空
}

func (m memoryTool) call(ctx context.Context, name, args string) (json.RawMessage, error) {
	if name == SearchKnowledgeName {
		return m.searchKnowledge(ctx, args)
	}
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Kind    string `json:"kind"`
		Durable *bool  `json:"durable"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	switch name {
	case "memory_list":
		var files []MemoryFile
		if err := m.tx(ctx, func(q *dbgen.Queries) error {
			var err error
			files, err = ListMemory(ctx, q, m.inboxID)
			return err
		}); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"files": files})
	case "memory_read":
		file, err := m.read(ctx, in.Path)
		if err != nil {
			return nil, err
		}
		return json.Marshal(file)
	case "memory_write":
		if err := checkAIWritable(in.Path); err != nil {
			return nil, err
		}
		meta, err := memoryMetaFor(in.Path, in.Kind, in.Durable, SourceChat)
		if err != nil {
			return nil, err
		}
		content := in.Content
		if err := m.tx(ctx, func(q *dbgen.Queries) error {
			if err := checkMemoryContent(in.Content); err != nil {
				return err
			}
			inbox, err := q.LockInbox(ctx, m.inboxID)
			if err != nil {
				return err
			}
			if content, err = scrubCustomers(ctx, q, inbox.StoreID, in.Content); err != nil {
				return err
			}
			return writeIndexed(ctx, q, m.now, m.inboxID, in.Path, content, meta, MemoryChange{Origin: OriginTool, EventID: m.eventID})
		}); err != nil {
			return nil, memoryRuleError(err)
		}
		out := map[string]any{"path": in.Path, "bytes": byteLen(content)}
		if content != in.Content {
			out["note"] = "顾客姓名已换成顾客编号，手机号没有记"
		}
		return json.Marshal(out)
	case "memory_delete":
		if err := checkDeletablePath(in.Path); err != nil {
			return nil, err
		}
		if err := m.tx(ctx, func(q *dbgen.Queries) error {
			return deleteIndexed(ctx, q, m.now, m.inboxID, in.Path, MemoryChange{Origin: OriginTool, EventID: m.eventID})
		}); err != nil {
			return nil, memoryRuleError(err)
		}
		return json.Marshal(map[string]any{"path": in.Path})
	}
	return nil, ops.Rule("工具不存在或不可用：" + name)
}

// MemoryFileContent 是一个记忆文件的内容；文件不存在时 Exists 为 false、Content 为空。
type MemoryFileContent struct {
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Content string `json:"content"`
	Kind    string `json:"kind" doc:"文件不存在或没有种类时为空"`
	Source  string `json:"source" doc:"chat、manual 或 auto；文件不存在时为空"`
	Durable bool   `json:"durable"`
}

func (m memoryTool) read(ctx context.Context, path string) (MemoryFileContent, error) {
	var out MemoryFileContent
	err := m.tx(ctx, func(q *dbgen.Queries) error {
		var err error
		out, err = readMemoryFile(ctx, q, m.inboxID, path)
		return err
	})
	return out, memoryRuleError(err)
}

func (m memoryTool) searchKnowledge(ctx context.Context, args string) (json.RawMessage, error) {
	var in struct {
		Query     string `json:"query"`
		Category  string `json:"category"`
		SinceDays int    `json:"since_days"`
		Limit     int    `json:"limit"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return nil, ops.Rule("搜索词不能为空")
	}
	if !ValidKnowledgeCategory(in.Category) {
		return nil, ops.Rule("category 只能是 all、topic、note、progress、core 或 policy")
	}
	if in.SinceDays < 0 {
		return nil, ops.Rule("since_days 不能为负数")
	}
	cat := normalizeKnowledgeCategory(in.Category)
	ctx, span := aitrace.StartRetrieval(ctx, cat, utf8.RuneCountInString(query))
	spanDone := false
	defer aitrace.EndOnPanic(span, &spanDone)

	var docs []KnowledgeDoc
	err := m.tx(ctx, func(q *dbgen.Queries) error {
		var err error
		docs, err = loadSearchableKnowledgeDocs(ctx, q, m.inboxID, true)
		return err
	})
	if err != nil {
		aitrace.RetrievalDone(span, aitrace.RetrievalResult{}, "db_error")
		spanDone = true
		return nil, err
	}
	res := SearchKnowledge(docs, query, KnowledgeSearchOptions{
		Category:  cat,
		SinceDays: in.SinceDays,
		Limit:     in.Limit,
		MaxBytes:  defaultKnowledgeMaxBytes,
		Now:       m.now,
	})
	sources := uniqueHitSources(res.Chunks)
	aitrace.RetrievalDone(span, aitrace.RetrievalResult{
		TotalHits:     res.TotalHits,
		Returned:      res.Returned,
		Truncated:     res.Truncated,
		Sources:       sources,
		QueryRedacted: redactRetrievalQuery(query),
	}, "")
	spanDone = true
	payload := struct {
		Results   string   `json:"results"`
		TotalHits int      `json:"total_hits"`
		Returned  int      `json:"returned"`
		Truncated bool     `json:"truncated"`
		Sources   []string `json:"sources"`
	}{
		Results:   FormatKnowledgeXML(res),
		TotalHits: res.TotalHits,
		Returned:  res.Returned,
		Truncated: res.Truncated,
		Sources:   sources,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func loadSearchableKnowledgeDocs(ctx context.Context, q *dbgen.Queries, inboxID uuid.UUID, includeAlways bool) ([]KnowledgeDoc, error) {
	rows, err := q.ListRecallMemoryFiles(ctx, inboxID)
	if err != nil {
		return nil, err
	}
	docs := make([]KnowledgeDoc, 0, len(rows)+2)
	for _, row := range rows {
		docs = append(docs, KnowledgeDoc{
			Path:      row.Path,
			Kind:      stringValue(row.Kind),
			Source:    row.Source,
			Durable:   row.Durable,
			Content:   row.Content,
			UpdatedAt: row.UpdatedAt.Time,
		})
	}
	if includeAlways {
		for _, p := range []string{"instructions.md", coreMemoryPath} {
			file, err := q.GetMemoryFile(ctx, dbgen.GetMemoryFileParams{InboxID: inboxID, Path: p})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			docs = append(docs, KnowledgeDoc{
				Path:      file.Path,
				Kind:      stringValue(file.Kind),
				Source:    file.Source,
				Durable:   file.Durable,
				Content:   file.Content,
				UpdatedAt: file.UpdatedAt.Time,
			})
		}
	}
	return docs, nil
}

func uniqueHitSources(chunks []KnowledgeChunkHit) []string {
	seen := make(map[string]bool, len(chunks))
	out := make([]string, 0, len(chunks))
	for _, c := range chunks {
		if !seen[c.Source] {
			seen[c.Source] = true
			out = append(out, c.Source)
		}
	}
	return out
}

func redactRetrievalQuery(query string) string {
	clean := mobilePhone.ReplaceAllString(query, maskedPhone)
	clean = maskedPhoneText.ReplaceAllString(clean, maskedPhone)
	return truncateRunes(strings.TrimSpace(clean), 120)
}

func readMemoryFile(ctx context.Context, q *dbgen.Queries, inboxID uuid.UUID, path string) (MemoryFileContent, error) {
	if !validMemoryPath(path) {
		return MemoryFileContent{}, ErrInvalidMemoryPath
	}
	file, err := q.GetMemoryFile(ctx, dbgen.GetMemoryFileParams{InboxID: inboxID, Path: path})
	if errors.Is(err, pgx.ErrNoRows) {
		return MemoryFileContent{Path: path}, nil
	}
	if err != nil {
		return MemoryFileContent{}, err
	}
	return MemoryFileContent{Path: path, Exists: true, Content: file.Content, Kind: stringValue(file.Kind), Source: file.Source, Durable: file.Durable}, nil
}

// checkAIWritable 拒绝 AI 写 instructions.md、core.md、index.md 和主题页：instructions.md 是人写的，core.md 和主题页只由夜间整理维护，index.md 由代码维护。
func checkAIWritable(path string) error {
	if isMemoryTopic(path) {
		return topicReadOnly()
	}
	switch path {
	case coreMemoryPath:
		return coreReadOnly()
	case "instructions.md":
		return ops.Rule("instructions.md 是人写的，你只能读；要记的做法或纠正写进 notes/ 下的文件")
	case "index.md":
		return ops.Rule("index.md 由系统自动维护，不能直接写；写 notes/ 或 progress/ 下的文件，索引会自动更新")
	}
	if !validMemoryPath(path) {
		return memoryRuleError(ErrInvalidMemoryPath)
	}
	return nil
}

// checkDeletablePath 只放行 notes/ 和 progress/ 下的路径：AI 的删除和人的删除都只许删这两处。
func checkDeletablePath(path string) error {
	if isMemoryTopic(path) {
		return topicReadOnly()
	}
	if path == coreMemoryPath {
		return coreReadOnly()
	}
	if !validMemoryPath(path) {
		return memoryRuleError(ErrInvalidMemoryPath)
	}
	if !strings.HasPrefix(path, "notes/") && !strings.HasPrefix(path, "progress/") {
		return ops.Rule("只能删除 notes/ 或 progress/ 下的文件；" + path + " 不能删除")
	}
	return nil
}

// memoryMetaFor 按路径定一份记忆的种类和耐久度：notes/ 要有合规的 kind，durable 不给按 true；
// progress/ 固定是 progress、非永久；reported.md 没有种类。
func memoryMetaFor(path, kind string, durable *bool, source string) (MemoryMeta, error) {
	switch {
	case strings.HasPrefix(path, "progress/"):
		return MemoryMeta{Kind: KindProgress, Source: source}, nil
	case strings.HasPrefix(path, "notes/"):
		if kind != KindPreference && kind != KindCorrection && kind != KindPractice {
			return MemoryMeta{}, ops.Rule("notes/ 下的文件要给 kind：preference（员工偏好）、correction（员工纠正）或 practice（门店做法）")
		}
		return MemoryMeta{Kind: kind, Source: source, Durable: durable == nil || *durable}, nil
	}
	return MemoryMeta{Source: source, Durable: true}, nil
}

// ErrMemoryPhone：记忆内容里有手机号。
var ErrMemoryPhone = errors.New("memory content has a phone number")

// uuidText 匹配标准 UUID 文本（8-4-4-4-12 十六进制，大小写都算）。顾客编号末段 12 位可能含 11 位连续数字，
// 查手机号前先去掉，否则按提示存顾客编号反而被拒。
var uuidText = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// checkMemoryContent 拒绝含手机号的记忆内容（先去掉标准 UUID 文本）；字节数上限由 WriteMemory 检查。
func checkMemoryContent(content string) error {
	if containsMobilePhone(uuidText.ReplaceAllString(content, "")) {
		return ErrMemoryPhone
	}
	return nil
}

// memoryRuleError 把记忆存储的哨兵错误换成面向模型和人的中文规则错误；其他错误原样返回。
func memoryRuleError(err error) error {
	switch {
	case errors.Is(err, ErrMemoryPhone):
		return ops.Rule("记忆里不写手机号，存顾客编号")
	case errors.Is(err, ErrInvalidMemoryPath):
		return ops.Rule("路径只能是 instructions.md、core.md、index.md、reported.md、notes/<名>.md、progress/<名>.md 或 topics/<名>.md；名字用小写字母、数字、下划线和横线，不超过 64 个字符")
	case errors.Is(err, ErrMemoryTooLarge):
		return ops.Rule(fmt.Sprintf("内容超过 %d 字节，请精简", MaxMemoryFileBytes))
	case errors.Is(err, ErrMemoryLimit):
		return ops.Rule(fmt.Sprintf("记忆文件已有 %d 个，先删掉不再需要的", MaxMemoryFiles))
	}
	return err
}

// writeIndexed 写一个文件并重写 index.md（改前内容按 by 记版本）：必须在一个租户事务里调用。reported.md 和 core.md 不进索引，只写文件。
func writeIndexed(ctx context.Context, q *dbgen.Queries, now time.Time, inboxID uuid.UUID, path, content string, meta MemoryMeta, by MemoryChange) error {
	if err := checkMemoryContent(content); err != nil {
		return err
	}
	if err := WriteMemory(ctx, q, now, inboxID, path, content, meta, by); err != nil {
		return err
	}
	if path == "reported.md" || path == coreMemoryPath {
		return nil
	}
	return reindexMemory(ctx, q, now, inboxID)
}

// deleteIndexed 删掉 notes/ 或 progress/ 下的一个文件（删前按 by 记版本）并重写 index.md：先锁住收件箱行，再删，再重写。
func deleteIndexed(ctx context.Context, q *dbgen.Queries, now time.Time, inboxID uuid.UUID, path string, by MemoryChange) error {
	if _, err := q.LockInbox(ctx, inboxID); err != nil {
		return err
	}
	if err := DeleteMemory(ctx, q, now, inboxID, path, by); err != nil {
		return err
	}
	return reindexMemory(ctx, q, now, inboxID)
}

// reindexMemory 按 notes/、progress/、topics/ 下现有的文件重写 index.md：每个文件一行「路径 [种类] — 首行」，按路径排序；
// 一个文件都没有时删掉 index.md。调用方已锁住收件箱行。
func reindexMemory(ctx context.Context, q *dbgen.Queries, now time.Time, inboxID uuid.UUID) error {
	rows, err := q.ListMemoryIndexSources(ctx, inboxID)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return DeleteMemory(ctx, q, now, inboxID, "index.md", MemoryChange{})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Path < rows[j].Path })
	var index strings.Builder
	for i, row := range rows {
		kind := stringValue(row.Kind)
		if isMemoryTopic(row.Path) {
			kind = "topic"
		}
		line := row.Path + " [" + kind + "] — " + indexTitle(row.FirstLine) + "\n"
		if index.Len()+byteLen(line) > MaxMemoryFileBytes-indexTailReserveBytes {
			fmt.Fprintf(&index, "（另有 %d 个文件未列出，用 memory_list 查看）\n", len(rows)-i)
			break
		}
		index.WriteString(line)
	}
	return WriteMemory(ctx, q, now, inboxID, "index.md", index.String(), MemoryMeta{Source: SourceChat, Durable: true}, MemoryChange{})
}

// indexTitle 是文件首行在索引里的样子：去掉 Markdown 标题符号和首尾空白，截到 60 字。
func indexTitle(firstLine string) string {
	title := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(firstLine), "# "))
	if title == "" {
		return "（空）"
	}
	return truncateRunes(title, maxIndexLineRunes)
}

// formatMemory 是放进系统提示的四个常驻文件；后台运行和员工对话共用这一种格式。
func formatMemory(m AlwaysMemory) string {
	return fmt.Sprintf("instructions.md:\n%s\n\ncore.md:\n%s\n\nindex.md:\n%s\n\nreported.md:\n%s", m.Instructions, m.Core, m.Index, m.Reported)
}

// runEventID 是一次运行处理的第一个收件箱事件的编号，记进记忆版本的来源；没有事件时为空。
func runEventID(events []dbgen.AiInboxEvent) *uuid.UUID {
	if len(events) == 0 {
		return nil
	}
	return &events[0].ID
}
