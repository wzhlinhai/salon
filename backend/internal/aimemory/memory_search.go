package aimemory

import (
	"fmt"
	"math"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wzhlinhai/salon/backend/internal/privacy"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

const (
	// KnowledgeCategoryAll 表示检索全部类别的知识文档。
	KnowledgeCategoryAll = "all"
	// KnowledgeCategoryTopic 表示 topics/ 主题页。
	KnowledgeCategoryTopic = "topic"
	// KnowledgeCategoryNote 表示 notes/ 笔记。
	KnowledgeCategoryNote = "note"
	// KnowledgeCategoryProgress 表示 progress/ 进行中的事。
	KnowledgeCategoryProgress = "progress"
	// KnowledgeCategoryCore 表示 core.md 常驻规则。
	KnowledgeCategoryCore = "core"
	// KnowledgeCategoryPolicy 表示 instructions.md 门店规矩。
	KnowledgeCategoryPolicy = "policy"

	defaultKnowledgeLimit    = 5
	maxKnowledgeLimit        = 10
	defaultKnowledgeMaxBytes = 4000
	maxChildChunkRunes       = 280

	bm25K1 = 1.5
	bm25B  = 0.75
)

// KnowledgeDoc 是一份可检索的门店或员工记忆文档。
type KnowledgeDoc struct {
	Path      string    `json:"path"`
	Kind      string    `json:"kind,omitempty"`
	Source    string    `json:"source,omitempty"`
	Durable   bool      `json:"durable,omitempty"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// KnowledgeSearchOptions 是知识检索的业务过滤和返回预算参数。
type KnowledgeSearchOptions struct {
	Category  string
	SinceDays int
	Limit     int
	MaxBytes  int
	Now       time.Time
}

// KnowledgeSection 是按 Markdown 标题切分出的父级段落。
type KnowledgeSection struct {
	ID        string
	Source    string
	Category  string
	Section   string
	Content   string
	Durable   bool
	UpdatedAt time.Time
	Children  []KnowledgeChildChunk
}

// KnowledgeChildChunk 是父级段落内用于 BM25 建索引的子块（Markdown 表格保持原子不拆行）。
type KnowledgeChildChunk struct {
	ParentID string
	Text     string
	IsTable  bool
}

// KnowledgeChunkHit 是一条命中的父级知识段落及其重排元数据。
type KnowledgeChunkHit struct {
	Source    string    `json:"source"`
	Category  string    `json:"category"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	Relevance float64   `json:"relevance"`
	Section   string    `json:"section"`
	Content   string    `json:"content"`
	Truncated bool      `json:"truncated,omitempty"`
}

// KnowledgeSearchResult 是知识库检索的结构化结果。
type KnowledgeSearchResult struct {
	Query     string              `json:"query"`
	Category  string              `json:"category"`
	TotalHits int                 `json:"total_hits"`
	Returned  int                 `json:"returned"`
	Truncated bool                `json:"truncated"`
	Chunks    []KnowledgeChunkHit `json:"chunks"`
}

// RetrievalEvalResult 是一条检索评测用例的召回率与精确率指标。
type RetrievalEvalResult struct {
	Query            string   `json:"query"`
	RetrievedSources []string `json:"retrieved_sources"`
	ExpectedSources  []string `json:"expected_sources"`
	ForbiddenSources []string `json:"forbidden_sources"`
	ContextRecall    float64  `json:"context_recall"`
	ContextPrecision float64  `json:"context_precision"`
	ForbiddenHits    int      `json:"forbidden_hits"`
	TotalHits        int      `json:"total_hits"`
}

// KnowledgeCategoryOf 根据文件路径判断知识类别（policy/core/topic/note/progress/index）。
func KnowledgeCategoryOf(docPath string) string {
	switch {
	case docPath == "instructions.md":
		return KnowledgeCategoryPolicy
	case docPath == coreMemoryPath:
		return KnowledgeCategoryCore
	case isMemoryTopic(docPath):
		return KnowledgeCategoryTopic
	case strings.HasPrefix(docPath, "notes/"):
		return KnowledgeCategoryNote
	case strings.HasPrefix(docPath, "progress/"):
		return KnowledgeCategoryProgress
	case docPath == "index.md":
		return "index"
	default:
		return KnowledgeCategoryNote
	}
}

// ValidKnowledgeCategory 检查检索 category 过滤器是否合法（空字符串视为 all）。
func ValidKnowledgeCategory(cat string) bool {
	switch strings.ToLower(strings.TrimSpace(cat)) {
	case "", KnowledgeCategoryAll, KnowledgeCategoryTopic, KnowledgeCategoryNote,
		KnowledgeCategoryProgress, KnowledgeCategoryCore, KnowledgeCategoryPolicy:
		return true
	}
	return false
}

func normalizeKnowledgeCategory(cat string) string {
	cat = strings.ToLower(strings.TrimSpace(cat))
	if cat == "" {
		return KnowledgeCategoryAll
	}
	return cat
}

func categoryAuthorityWeight(cat string) float64 {
	switch cat {
	case KnowledgeCategoryPolicy:
		return 1.50
	case KnowledgeCategoryCore:
		return 1.40
	case KnowledgeCategoryTopic:
		return 1.15
	case KnowledgeCategoryNote:
		return 1.00
	case KnowledgeCategoryProgress:
		return 0.85
	default:
		return 0.70
	}
}

func recencyWeight(cat string, durable bool, updatedAt, now time.Time) float64 {
	if updatedAt.IsZero() || now.IsZero() {
		return 1.0
	}
	ageDays := now.Sub(updatedAt).Hours() / 24.0
	if ageDays <= 0 {
		return 1.0
	}
	switch {
	case cat == KnowledgeCategoryPolicy || cat == KnowledgeCategoryCore || durable:
		return 0.92 + 0.08*math.Exp(-ageDays/180.0)
	case cat == KnowledgeCategoryProgress:
		return 0.65 + 0.35*math.Exp(-ageDays/14.0)
	default:
		return 0.82 + 0.18*math.Exp(-ageDays/60.0)
	}
}

// SplitMarkdownParentChild 把一篇 Markdown 记忆文档切分成父级标题段落与子块；
// 主题页自动过滤已替代行和来源后缀；Markdown 表格保持原子，绝不在表行中间拆开。
func SplitMarkdownParentChild(doc KnowledgeDoc) []KnowledgeSection {
	content := doc.Content
	if isMemoryTopic(doc.Path) {
		content = activeTopicContent(content)
	}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if strings.TrimSpace(content) == "" {
		return nil
	}
	cat := KnowledgeCategoryOf(doc.Path)
	defaultSection := fallbackSectionTitle(doc.Path, content)

	lines := strings.Split(content, "\n")
	type rawSection struct {
		title string
		lines []string
	}
	var raw []rawSection
	cur := rawSection{title: defaultSection}
	inFence := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			cur.lines = append(cur.lines, line)
			continue
		}
		if !inFence {
			if heading, ok := parseMarkdownHeading(line); ok {
				if hasNonEmptyLine(cur.lines) {
					raw = append(raw, cur)
				}
				cur = rawSection{title: heading, lines: []string{line}}
				continue
			}
		}
		cur.lines = append(cur.lines, line)
	}
	if hasNonEmptyLine(cur.lines) {
		raw = append(raw, cur)
	}

	sections := make([]KnowledgeSection, 0, len(raw))
	for i, s := range raw {
		body := strings.TrimSpace(strings.Join(s.lines, "\n"))
		if body == "" {
			continue
		}
		secID := fmt.Sprintf("%s#%d", doc.Path, i)
		sec := KnowledgeSection{
			ID:        secID,
			Source:    doc.Path,
			Category:  cat,
			Section:   s.title,
			Content:   body,
			Durable:   doc.Durable,
			UpdatedAt: doc.UpdatedAt,
		}
		sec.Children = splitSectionChildren(secID, body)
		if len(sec.Children) == 0 {
			sec.Children = []KnowledgeChildChunk{{ParentID: secID, Text: body}}
		}
		sections = append(sections, sec)
	}
	return sections
}

func parseMarkdownHeading(line string) (string, bool) {
	trimmed := strings.TrimLeft(line, " \t")
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level < 1 || level > 3 || level >= len(trimmed) || trimmed[level] != ' ' {
		return "", false
	}
	title := strings.TrimSpace(strings.TrimRight(trimmed[level+1:], "# \t"))
	if title == "" {
		return "", false
	}
	return truncateRunes(title, maxCatalogTitleRunes), true
}

func fallbackSectionTitle(docPath, content string) string {
	for _, line := range strings.Split(content, "\n") {
		if title := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "# -*")); title != "" {
			return truncateRunes(title, maxCatalogTitleRunes)
		}
	}
	base := path.Base(docPath)
	return strings.TrimSuffix(base, ".md")
}

func hasNonEmptyLine(lines []string) bool {
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			return true
		}
	}
	return false
}

// isTableRow 报告一行是否是 Markdown 表格行（至少包含两个竖线或以竖线包裹列）。
func isTableRow(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || !strings.Contains(trimmed, "|") {
		return false
	}
	if strings.Count(trimmed, "|") >= 2 {
		return true
	}
	return false
}

// isTableSeparator 报告一行是否是 Markdown 表格分隔行（例如 |---|---|）。
func isTableSeparator(line string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.Contains(trimmed, "-") || !strings.Contains(trimmed, "|") {
		return false
	}
	for _, r := range trimmed {
		if r != '|' && r != '-' && r != ':' && r != ' ' && r != '\t' {
			return false
		}
	}
	return true
}

// splitSectionChildren 把父级段落按空行、代码块和原子 Markdown 表格拆成子块；
// 表格块始终保持完整（不按行数或字符数拆开），长普通段落按句末标点切分。
func splitSectionChildren(parentID, body string) []KnowledgeChildChunk {
	lines := strings.Split(body, "\n")
	var chunks []KnowledgeChildChunk
	var para []string
	flushPara := func() {
		if len(para) == 0 {
			return
		}
		text := strings.TrimSpace(strings.Join(para, "\n"))
		para = para[:0]
		if text == "" {
			return
		}
		for _, piece := range splitLongParagraph(text, maxChildChunkRunes) {
			chunks = append(chunks, KnowledgeChildChunk{ParentID: parentID, Text: piece})
		}
	}

	for i := 0; i < len(lines); {
		trimmed := strings.TrimSpace(lines[i])
		// 代码围栏保持原子。
		if strings.HasPrefix(trimmed, "```") {
			flushPara()
			start := i
			i++
			for i < len(lines) {
				if strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
					i++
					break
				}
				i++
			}
			block := strings.TrimSpace(strings.Join(lines[start:i], "\n"))
			if block != "" {
				chunks = append(chunks, KnowledgeChildChunk{ParentID: parentID, Text: block})
			}
			continue
		}
		// Markdown 表格保持原子：表头 + 分隔行 + 全部连续表格行作为单个子块，绝不在表行中间切分。
		if isTableRow(lines[i]) && i+1 < len(lines) && (isTableSeparator(lines[i+1]) || isTableRow(lines[i+1])) {
			flushPara()
			start := i
			i++
			for i < len(lines) && (isTableRow(lines[i]) || isTableSeparator(lines[i])) {
				i++
			}
			table := strings.TrimSpace(strings.Join(lines[start:i], "\n"))
			if table != "" {
				chunks = append(chunks, KnowledgeChildChunk{ParentID: parentID, Text: table, IsTable: true})
			}
			continue
		}
		if trimmed == "" {
			flushPara()
			i++
			continue
		}
		para = append(para, lines[i])
		i++
	}
	flushPara()
	return chunks
}

func splitLongParagraph(text string, limit int) []string {
	if utf8.RuneCountInString(text) <= limit {
		return []string{text}
	}
	var out []string
	var cur strings.Builder
	curRunes := 0
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
		curRunes = 0
	}
	runes := []rune(text)
	for i, r := range runes {
		cur.WriteRune(r)
		curRunes++
		boundary := r == '。' || r == '！' || r == '？' || r == '\n' || r == ';' || r == '；'
		if curRunes >= limit && (boundary || curRunes >= limit+80 || i == len(runes)-1) {
			flush()
		}
	}
	flush()
	return out
}

// searchTokens 提取 BM25 词元：ASCII 字母数字串（含对象 UUID）保留小写整词；
// 连续汉字提取二字（bigram）和三字（trigram）片段，单字汉字片段保留单字，保留词频（不去重）。
func searchTokens(text string) []string {
	var tokens []string
	for _, token := range asciiToken.FindAllString(text, -1) {
		tokens = append(tokens, strings.ToLower(token))
	}
	var han []rune
	flushHan := func() {
		n := len(han)
		switch {
		case n == 1:
			tokens = append(tokens, string(han))
		case n >= 2:
			for i := 0; i+1 < n; i++ {
				tokens = append(tokens, string(han[i:i+2]))
			}
			for i := 0; i+2 < n; i++ {
				tokens = append(tokens, string(han[i:i+3]))
			}
		}
		han = han[:0]
	}
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			han = append(han, r)
		} else {
			flushHan()
		}
	}
	flushHan()
	return tokens
}

func uniqueTokens(tokens []string) []string {
	seen := make(map[string]bool, len(tokens))
	out := make([]string, 0, len(tokens))
	for _, t := range tokens {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// SearchKnowledge 在给定记忆文档上运行零向量父子分段 BM25 + 标题加权 + 类别权威权重 + 时效衰减重排，
// 按父段落去重并受字节预算约束返回结构化结果。
func SearchKnowledge(docs []KnowledgeDoc, query string, opts KnowledgeSearchOptions) KnowledgeSearchResult {
	catFilter := normalizeKnowledgeCategory(opts.Category)
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultKnowledgeLimit
	}
	if limit > maxKnowledgeLimit {
		limit = maxKnowledgeLimit
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultKnowledgeMaxBytes
	}
	cleanQuery := strings.TrimSpace(query)
	res := KnowledgeSearchResult{Query: cleanQuery, Category: catFilter}
	qTerms := uniqueTokens(searchTokens(cleanQuery))
	if len(qTerms) == 0 || len(docs) == 0 {
		return res
	}

	var cutoff time.Time
	if opts.SinceDays > 0 && !opts.Now.IsZero() {
		cutoff = opts.Now.Add(-time.Duration(opts.SinceDays) * 24 * time.Hour)
	}

	var sections []KnowledgeSection
	sectionIndex := map[string]int{}
	for _, doc := range docs {
		docCat := KnowledgeCategoryOf(doc.Path)
		if catFilter != KnowledgeCategoryAll && docCat != catFilter {
			continue
		}
		if !cutoff.IsZero() && (doc.UpdatedAt.IsZero() || doc.UpdatedAt.Before(cutoff)) {
			continue
		}
		for _, sec := range SplitMarkdownParentChild(doc) {
			sectionIndex[sec.ID] = len(sections)
			sections = append(sections, sec)
		}
	}
	if len(sections) == 0 {
		return res
	}

	type indexedChild struct {
		parentIdx int
		tf        map[string]int
		length    int
	}
	var corpus []indexedChild
	df := map[string]int{}
	totalLen := 0

	for idx, sec := range sections {
		for _, child := range sec.Children {
			// 把父级标题和路径放进子块词袋，便于短子块承接段落主题词。
			toks := searchTokens(sec.Section + "\n" + sec.Source + "\n" + child.Text)
			if len(toks) == 0 {
				continue
			}
			tf := make(map[string]int, len(toks))
			for _, t := range toks {
				tf[t]++
			}
			for t := range tf {
				df[t]++
			}
			corpus = append(corpus, indexedChild{parentIdx: idx, tf: tf, length: len(toks)})
			totalLen += len(toks)
		}
	}
	if len(corpus) == 0 {
		return res
	}

	avgDL := float64(totalLen) / float64(len(corpus))
	if avgDL <= 0 {
		avgDL = 1
	}
	nDocs := float64(len(corpus))

	// 对每个子块算 BM25 分，再按父段落聚合去重。
	type parentScore struct {
		secIdx    int
		bestChild float64
		hitCount  int
		final     float64
		relevance float64
	}
	byParent := map[int]*parentScore{}

	for _, item := range corpus {
		score := 0.0
		matched := 0
		for _, term := range qTerms {
			freq := item.tf[term]
			if freq == 0 {
				continue
			}
			matched++
			docFreq := float64(df[term])
			idf := math.Log(2.0 + (nDocs-docFreq+0.5)/(docFreq+0.5))
			f := float64(freq)
			dlNorm := 1.0 - bm25B + bm25B*(float64(item.length)/avgDL)
			score += idf * (f * (bm25K1 + 1.0)) / (f + bm25K1*dlNorm)
		}
		if matched == 0 || score <= 0 {
			continue
		}
		ps := byParent[item.parentIdx]
		if ps == nil {
			ps = &parentScore{secIdx: item.parentIdx}
			byParent[item.parentIdx] = ps
		}
		ps.hitCount++
		if score > ps.bestChild {
			ps.bestChild = score
		}
	}
	if len(byParent) == 0 {
		return res
	}

	ranked := make([]*parentScore, 0, len(byParent))
	for _, ps := range byParent {
		sec := sections[ps.secIdx]
		headingSet := make(map[string]bool)
		for _, t := range searchTokens(sec.Section + " " + sec.Source) {
			headingSet[t] = true
		}
		headingHits := 0
		for _, t := range qTerms {
			if headingSet[t] {
				headingHits++
			}
		}
		headingBoost := 1.0 + 0.40*(float64(headingHits)/float64(len(qTerms)))
		multiHitBoost := 1.0 + math.Min(0.15, 0.05*float64(ps.hitCount-1))
		auth := categoryAuthorityWeight(sec.Category)
		recency := recencyWeight(sec.Category, sec.Durable, sec.UpdatedAt, opts.Now)
		ps.final = ps.bestChild * headingBoost * multiHitBoost * auth * recency
		ps.relevance = normalizeRelevance(ps.final)
		ranked = append(ranked, ps)
	}

	slices.SortFunc(ranked, func(a, b *parentScore) int {
		if a.final > b.final {
			return -1
		}
		if a.final < b.final {
			return 1
		}
		sa, sb := sections[a.secIdx], sections[b.secIdx]
		if sa.Source != sb.Source {
			return strings.Compare(sa.Source, sb.Source)
		}
		return strings.Compare(sa.ID, sb.ID)
	})

	res.TotalHits = len(ranked)
	usedBytes := 0
	for i, ps := range ranked {
		if len(res.Chunks) >= limit {
			res.Truncated = true
			break
		}
		sec := sections[ps.secIdx]
		content := sec.Content
		chunkTruncated := false
		size := byteLen(content)
		if usedBytes+size > maxBytes {
			remaining := maxBytes - usedBytes
			if i == 0 && remaining > 120 {
				content, chunkTruncated = truncateSectionPreservingTables(content, remaining)
				size = byteLen(content)
			} else {
				res.Truncated = true
				break
			}
		}
		if chunkTruncated {
			res.Truncated = true
		}
		usedBytes += size
		res.Chunks = append(res.Chunks, KnowledgeChunkHit{
			Source:    sec.Source,
			Category:  sec.Category,
			UpdatedAt: sec.UpdatedAt,
			Relevance: ps.relevance,
			Section:   sec.Section,
			Content:   content,
			Truncated: chunkTruncated,
		})
	}
	res.Returned = len(res.Chunks)
	if res.Returned < res.TotalHits {
		res.Truncated = true
	}
	return res
}

func normalizeRelevance(raw float64) float64 {
	if raw <= 0 {
		return 0
	}
	// 单调映射到 (0, 0.99]，保留绝对置信度差异（强命中约 0.80–0.98，弱命中低于 0.50）。
	val := raw / (raw + 1.5)
	if val > 0.99 {
		val = 0.99
	}
	return math.Round(val*100) / 100
}

// truncateSectionPreservingTables 在预算内截断单个超大段落，绝不在 Markdown 表格中间截断。
func truncateSectionPreservingTables(content string, maxBytes int) (string, bool) {
	if byteLen(content) <= maxBytes {
		return content, false
	}
	const ellipsis = "\n…（段落过长，已按预算截断）"
	budget := maxBytes - byteLen(ellipsis)
	if budget <= 0 {
		return "", true
	}
	lines := strings.Split(content, "\n")
	var b strings.Builder
	for i := 0; i < len(lines); {
		// 表格整体作为一个原子块判断：放得下就整张放，放不下就在表前停止。
		if isTableRow(lines[i]) && i+1 < len(lines) && (isTableSeparator(lines[i+1]) || isTableRow(lines[i+1])) {
			start := i
			i++
			for i < len(lines) && (isTableRow(lines[i]) || isTableSeparator(lines[i])) {
				i++
			}
			table := strings.Join(lines[start:i], "\n")
			add := table
			if b.Len() > 0 {
				add = "\n" + add
			}
			if b.Len()+len(add) > budget {
				if b.Len() == 0 {
					// 首个块就是超长表格：仍保持整表完整不拆行，以免破坏语义。
					return table, false
				}
				break
			}
			b.WriteString(add)
			continue
		}
		line := lines[i]
		add := line
		if b.Len() > 0 {
			add = "\n" + add
		}
		if b.Len()+len(add) > budget {
			break
		}
		b.WriteString(add)
		i++
	}
	if b.Len() == 0 {
		// 单行无换行超长文本，按 rune 安全截断。
		var cut strings.Builder
		for _, r := range content {
			if cut.Len()+utf8.RuneLen(r) > budget {
				break
			}
			cut.WriteRune(r)
		}
		return cut.String() + ellipsis, true
	}
	return b.String() + ellipsis, true
}

// FormatKnowledgeXML 把检索结果格式化为带全局统计和来源元数据的 XML 信封；
// query 属性里的手机号会被脱敏，避免 PII 泄露。
func FormatKnowledgeXML(res KnowledgeSearchResult) string {
	safeQuery := privacy.ReplacePhones(res.Query, maskedPhone)
	cat := normalizeKnowledgeCategory(res.Category)
	var b strings.Builder
	fmt.Fprintf(&b, `<knowledge_results query="%s" category="%s" total_hits="%d" returned="%d" truncated="%t">`,
		xmlAttrEscape(safeQuery), xmlAttrEscape(cat), res.TotalHits, res.Returned, res.Truncated)
	for _, c := range res.Chunks {
		updated := ""
		if !c.UpdatedAt.IsZero() {
			updated = c.UpdatedAt.In(settings.Location).Format(time.DateOnly)
		}
		fmt.Fprintf(&b, "\n  <chunk source=\"%s\" category=\"%s\" updated_at=\"%s\" relevance=\"%.2f\" section=\"%s\">\n",
			xmlAttrEscape(c.Source), xmlAttrEscape(c.Category), updated, c.Relevance, xmlAttrEscape(c.Section))
		body := strings.ReplaceAll(c.Content, "</chunk>", "&lt;/chunk&gt;")
		body = strings.ReplaceAll(body, "</knowledge_results>", "&lt;/knowledge_results&gt;")
		b.WriteString(body)
		b.WriteString("\n  </chunk>")
	}
	b.WriteString("\n</knowledge_results>")
	return b.String()
}

func xmlAttrEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;")
	return r.Replace(s)
}

// EvaluateRetrieval 对给定知识文档集和查询运行确定性检索，计算 context_recall 和 context_precision，
// 供离线检索评测稳定量化检索质量。
func EvaluateRetrieval(docs []KnowledgeDoc, query string, opts KnowledgeSearchOptions, expectedSources, forbiddenSources []string) RetrievalEvalResult {
	searchRes := SearchKnowledge(docs, query, opts)
	retrieved := make([]string, 0, len(searchRes.Chunks))
	seen := make(map[string]bool, len(searchRes.Chunks))
	for _, c := range searchRes.Chunks {
		if !seen[c.Source] {
			seen[c.Source] = true
			retrieved = append(retrieved, c.Source)
		}
	}
	expectedSet := make(map[string]bool, len(expectedSources))
	for _, src := range expectedSources {
		expectedSet[src] = true
	}
	forbiddenSet := make(map[string]bool, len(forbiddenSources))
	for _, src := range forbiddenSources {
		forbiddenSet[src] = true
	}

	matchedExpected := 0
	forbiddenHits := 0
	for _, src := range retrieved {
		if expectedSet[src] {
			matchedExpected++
		}
		if forbiddenSet[src] {
			forbiddenHits++
		}
	}

	recall := 1.0
	if len(expectedSet) > 0 {
		recall = float64(matchedExpected) / float64(len(expectedSet))
	}
	precision := 0.0
	if len(retrieved) == 0 {
		if len(expectedSet) == 0 {
			precision = 1.0
		}
	} else {
		precision = float64(matchedExpected) / float64(len(retrieved))
	}

	return RetrievalEvalResult{
		Query:            query,
		RetrievedSources: retrieved,
		ExpectedSources:  slices.Clone(expectedSources),
		ForbiddenSources: slices.Clone(forbiddenSources),
		ContextRecall:    math.Round(recall*10000) / 10000,
		ContextPrecision: math.Round(precision*10000) / 10000,
		ForbiddenHits:    forbiddenHits,
		TotalHits:        searchRes.TotalHits,
	}
}
