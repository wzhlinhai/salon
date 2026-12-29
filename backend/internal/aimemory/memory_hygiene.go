package aimemory

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	// 记忆卫生检查的问题类别常量。
	HygieneStaleProgress      = "stale_progress"
	HygieneStaleNote          = "stale_note"
	HygieneStaleTopic         = "stale_topic"
	HygieneDuplicateNote      = "duplicate_note"
	HygieneConflictingHeading = "conflicting_heading"
	HygieneBrokenTable        = "broken_table"
	HygieneOversizedUnindexed = "oversized_unindexed"

	defaultNoteHygieneTTL   = 60 * 24 * time.Hour
	defaultTopicHygieneTTL  = 180 * 24 * time.Hour
	defaultOversizedBlobCap = 8192
)

// HygieneConfig 是记忆卫生检查的阈值配置；零值字段使用默认阈值。
type HygieneConfig struct {
	ProgressTTL        time.Duration
	NoteTTL            time.Duration
	TopicTTL           time.Duration
	OversizedBlobBytes int
	StaffNames         []string
}

func (c HygieneConfig) resolved() HygieneConfig {
	if c.ProgressTTL <= 0 {
		c.ProgressTTL = progressExpiry
	}
	if c.NoteTTL <= 0 {
		c.NoteTTL = defaultNoteHygieneTTL
	}
	if c.TopicTTL <= 0 {
		c.TopicTTL = defaultTopicHygieneTTL
	}
	if c.OversizedBlobBytes <= 0 {
		c.OversizedBlobBytes = defaultOversizedBlobCap
	}
	return c
}

// HygieneFinding 是一条确定性检出的记忆质量隐患。
type HygieneFinding struct {
	Kind     string   `json:"kind"`
	Paths    []string `json:"paths"`
	Heading  string   `json:"heading,omitempty"`
	Detail   string   `json:"detail"`
	Severity string   `json:"severity"`
}

// HygieneReport 是 RunMemoryHygiene 输出的结构化健康检查报告，供夜间整理消费。
type HygieneReport struct {
	ExpiredProgress   []string               `json:"expired_progress,omitempty"`
	DuplicateNotes    []string               `json:"duplicate_notes,omitempty"`
	SimilarCandidates []SimilarNoteCandidate `json:"similar_candidates,omitempty"`
	StaleFiles        []string               `json:"stale_files,omitempty"`
	ConflictingDefs   []HygieneFinding       `json:"conflicting_defs,omitempty"`
	BrokenTables      []HygieneFinding       `json:"broken_tables,omitempty"`
	OversizedBlobs    []HygieneFinding       `json:"oversized_blobs,omitempty"`
	Findings          []HygieneFinding       `json:"findings,omitempty"`
}

// FormatSummary 把卫生检查报告渲染成简洁的中文治理提示（不含顾客隐私），放进夜间整理的输入里。
func (r HygieneReport) FormatSummary() string {
	if len(r.StaleFiles) == 0 && len(r.ConflictingDefs) == 0 && len(r.BrokenTables) == 0 && len(r.OversizedBlobs) == 0 && len(r.SimilarCandidates) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n记忆卫生预检（请优先处理冲突、陈旧和格式异常文件）：\n")
	for _, f := range r.ConflictingDefs {
		fmt.Fprintf(&b, "- [冲突] 标题/定义「%s」在 %s 中存在矛盾：%s\n", f.Heading, strings.Join(f.Paths, "、"), f.Detail)
	}
	for _, c := range r.SimilarCandidates {
		if c.BlockReason != "" {
			fmt.Fprintf(&b, "- [相似候选·禁止直接合并] %s 与 %s（相似度 %.2f，原因：%s）\n", c.Paths[0], c.Paths[1], c.Similarity, c.BlockReason)
		} else {
			fmt.Fprintf(&b, "- [相似候选] %s 与 %s（相似度 %.2f，仅作候选，须核对否定词、金额、日期与人员完全一致后方可合并）\n", c.Paths[0], c.Paths[1], c.Similarity)
		}
	}
	for _, p := range r.StaleFiles {
		fmt.Fprintf(&b, "- [陈旧] %s 已超过时效阈值且近期无引用，请确认是否吸收或清理\n", p)
	}
	for _, f := range r.BrokenTables {
		fmt.Fprintf(&b, "- [格式异常] %s：%s\n", strings.Join(f.Paths, "、"), f.Detail)
	}
	for _, f := range r.OversizedBlobs {
		fmt.Fprintf(&b, "- [过大未索引] %s：%s\n", strings.Join(f.Paths, "、"), f.Detail)
	}
	return b.String()
}

// RunMemoryHygiene 对记忆文件集合做零模型、确定性的健康检查：
// 1) 超过 TTL 且无近期引用的 progress/、非永久 notes/ 与 topics/；
// 2) 非人手写 notes/ 里的完全重复正文；
// 3) 跨 topics/ 与 notes/ 的同名标题或同术语冲突定义；
// 4) 损坏或未闭合的 Markdown 表格/代码围栏，以及超大未建结构或未进索引的正文块。
func RunMemoryHygiene(docs []KnowledgeDoc, indexContent, coreContent string, now time.Time, cfg HygieneConfig) HygieneReport {
	cfg = cfg.resolved()
	var report HygieneReport

	// 收集主题页引用过的 notes/ 与 core.md 引用过的 topics/，免误判为无引用陈旧文件。
	citedNotes := map[string]bool{}
	for _, d := range docs {
		if !isMemoryTopic(d.Path) {
			continue
		}
		for _, line := range strings.Split(d.Content, "\n") {
			if m := topicSourcePattern.FindStringSubmatch(line); m != nil {
				citedNotes[m[1]] = true
			}
		}
	}
	coreTopics := map[string]bool{}
	for _, line := range nonEmptyLines(coreContent) {
		if _, topic := parseCoreLine(line); topic != "" {
			coreTopics[topic] = true
		}
	}

	// 1) 过期与陈旧文件检测。
	for _, d := range docs {
		if d.Source == SourceManual || d.UpdatedAt.IsZero() || now.IsZero() {
			continue
		}
		age := now.Sub(d.UpdatedAt)
		switch {
		case strings.HasPrefix(d.Path, "progress/") && age > cfg.ProgressTTL:
			report.ExpiredProgress = append(report.ExpiredProgress, d.Path)
			report.Findings = append(report.Findings, HygieneFinding{
				Kind:     HygieneStaleProgress,
				Paths:    []string{d.Path},
				Detail:   fmt.Sprintf("已超过 %d 天未更新", int(age.Hours()/24)),
				Severity: "medium",
			})
		case strings.HasPrefix(d.Path, "notes/") && !d.Durable && age > cfg.NoteTTL && !citedNotes[d.Path]:
			report.StaleFiles = append(report.StaleFiles, d.Path)
			report.Findings = append(report.Findings, HygieneFinding{
				Kind:     HygieneStaleNote,
				Paths:    []string{d.Path},
				Detail:   fmt.Sprintf("非永久笔记超过 %d 天未更新且未被主题页引用", int(age.Hours()/24)),
				Severity: "low",
			})
		case isMemoryTopic(d.Path) && age > cfg.TopicTTL && !coreTopics[d.Path]:
			report.StaleFiles = append(report.StaleFiles, d.Path)
			report.Findings = append(report.Findings, HygieneFinding{
				Kind:     HygieneStaleTopic,
				Paths:    []string{d.Path},
				Detail:   fmt.Sprintf("主题页超过 %d 天未更新且未被 core.md 引用", int(age.Hours()/24)),
				Severity: "low",
			})
		}
	}
	sort.Strings(report.ExpiredProgress)
	sort.Strings(report.StaleFiles)

	// 2) 非人手写 notes/ 归一化正文去重（保留最新一份）。
	var autoNotes []KnowledgeDoc
	for _, d := range docs {
		if strings.HasPrefix(d.Path, "notes/") && d.Source != SourceManual {
			autoNotes = append(autoNotes, d)
		}
	}
	slices.SortFunc(autoNotes, func(a, b KnowledgeDoc) int {
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		if b.UpdatedAt.After(a.UpdatedAt) {
			return 1
		}
		return strings.Compare(a.Path, b.Path)
	})
	seenBody := map[string]string{}
	for _, d := range autoNotes {
		norm := strings.TrimSpace(d.Content)
		if norm == "" {
			continue
		}
		if keeper, dup := seenBody[norm]; dup {
			report.DuplicateNotes = append(report.DuplicateNotes, d.Path)
			report.Findings = append(report.Findings, HygieneFinding{
				Kind:     HygieneDuplicateNote,
				Paths:    []string{d.Path, keeper},
				Detail:   "与较新笔记正文完全相同",
				Severity: "low",
			})
			continue
		}
		seenBody[norm] = d.Path
	}
	sort.Strings(report.DuplicateNotes)

	// 2b) 非完全相同的相似笔记仅列为候选，绝不直接自动合并或加入 DuplicateNotes。
	report.SimilarCandidates = FindSimilarNoteCandidates(docs, cfg.StaffNames)
	for _, cand := range report.SimilarCandidates {
		detail := fmt.Sprintf("文本相似度 %.2f，仅作候选，不可直接自动合并", cand.Similarity)
		if cand.BlockReason != "" {
			detail += "（" + cand.BlockReason + "）"
		}
		report.Findings = append(report.Findings, HygieneFinding{
			Kind:     HygieneSimilarCandidate,
			Paths:    []string{cand.Paths[0], cand.Paths[1]},
			Detail:   detail,
			Severity: "low",
		})
	}

	// 3) 跨 topics/ 与 notes/ 的重复标题/矛盾定义检测。
	type headingDef struct {
		path string
		raw  string
		body string
	}
	defsByHeading := map[string][]headingDef{}
	for _, d := range docs {
		if !isMemoryTopic(d.Path) && !strings.HasPrefix(d.Path, "notes/") {
			continue
		}
		for _, sec := range SplitMarkdownParentChild(d) {
			normHeading := normalizeHeadingKey(sec.Section)
			if normHeading == "" {
				continue
			}
			body := normalizeDefinitionBody(sec.Content, sec.Section)
			if body == "" {
				continue
			}
			defsByHeading[normHeading] = append(defsByHeading[normHeading], headingDef{
				path: d.Path,
				raw:  sec.Section,
				body: body,
			})
		}
	}
	var headingKeys []string
	for k := range defsByHeading {
		headingKeys = append(headingKeys, k)
	}
	sort.Strings(headingKeys)
	for _, key := range headingKeys {
		defs := defsByHeading[key]
		byFile := map[string]string{}
		rawHeading := defs[0].raw
		for _, def := range defs {
			if _, exists := byFile[def.path]; !exists {
				byFile[def.path] = def.body
			}
		}
		if len(byFile) < 2 {
			continue
		}
		distinctBodies := map[string]bool{}
		var paths []string
		for p, b := range byFile {
			paths = append(paths, p)
			distinctBodies[b] = true
		}
		sort.Strings(paths)
		if len(distinctBodies) > 1 {
			finding := HygieneFinding{
				Kind:     HygieneConflictingHeading,
				Paths:    paths,
				Heading:  rawHeading,
				Detail:   fmt.Sprintf("同一标题在 %d 份文档中给出了不同表述，需合并或标明替代", len(paths)),
				Severity: "high",
			}
			report.ConflictingDefs = append(report.ConflictingDefs, finding)
			report.Findings = append(report.Findings, finding)
		}
	}

	// 4) 损坏/未闭合 Markdown 表格 & 超大未索引文本块检测。
	for _, d := range docs {
		if !isMemoryTopic(d.Path) && !strings.HasPrefix(d.Path, "notes/") && !strings.HasPrefix(d.Path, "progress/") {
			continue
		}
		if reason := detectBrokenTableOrFence(d.Content); reason != "" {
			finding := HygieneFinding{
				Kind:     HygieneBrokenTable,
				Paths:    []string{d.Path},
				Detail:   reason,
				Severity: "medium",
			}
			report.BrokenTables = append(report.BrokenTables, finding)
			report.Findings = append(report.Findings, finding)
		}
		size := byteLen(d.Content)
		if size > cfg.OversizedBlobBytes {
			hasHeading := hasMarkdownHeading(d.Content)
			unindexed := indexContent != "" && !strings.Contains(indexContent, d.Path)
			if !hasHeading || unindexed {
				reason := fmt.Sprintf("文件达 %d 字节且缺少 Markdown 标题结构", size)
				if unindexed {
					reason = fmt.Sprintf("文件达 %d 字节且未出现在 index.md 中", size)
				}
				finding := HygieneFinding{
					Kind:     HygieneOversizedUnindexed,
					Paths:    []string{d.Path},
					Detail:   reason,
					Severity: "medium",
				}
				report.OversizedBlobs = append(report.OversizedBlobs, finding)
				report.Findings = append(report.Findings, finding)
			}
		}
	}

	return report
}

func normalizeHeadingKey(heading string) string {
	h := strings.ToLower(strings.TrimSpace(heading))
	h = strings.Trim(h, "# -*：:。，,.;；")
	return h
}

func normalizeDefinitionBody(content, heading string) string {
	lines := strings.Split(strings.TrimSpace(content), "\n")
	var kept []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if h, ok := parseMarkdownHeading(trimmed); ok && normalizeHeadingKey(h) == normalizeHeadingKey(heading) {
			continue
		}
		// 去掉主题页行首日期（如 "- 2026-06-15 "），避免同一条规则仅因日期不同被误报为冲突。
		if strings.HasPrefix(trimmed, "- ") {
			rest := strings.TrimPrefix(trimmed, "- ")
			if len(rest) >= 11 && rest[4] == '-' && rest[7] == '-' && rest[10] == ' ' {
				trimmed = "- " + strings.TrimSpace(rest[11:])
			}
		}
		kept = append(kept, trimmed)
	}
	return strings.ToLower(strings.Join(kept, "\n"))
}

func hasMarkdownHeading(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		if _, ok := parseMarkdownHeading(line); ok {
			return true
		}
	}
	return false
}

// detectBrokenTableOrFence 检测未闭合的代码围栏或列数不齐、缺少分隔行/末列未闭合的损坏 Markdown 表格。
func detectBrokenTableOrFence(content string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inFence := false
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trimmed, "|") && !strings.HasSuffix(trimmed, "|") {
			return fmt.Sprintf("第 %d 行表格未闭合（缺少行尾竖线 |）", i+1)
		}
		if isTableRow(trimmed) && i+1 < len(lines) && isTableSeparator(lines[i+1]) {
			headerCols := countTableColumns(trimmed)
			sepCols := countTableColumns(lines[i+1])
			if headerCols != sepCols {
				return fmt.Sprintf("第 %d 行表格表头列数(%d)与分隔行列数(%d)不一致", i+1, headerCols, sepCols)
			}
			j := i + 2
			for j < len(lines) && strings.Contains(lines[j], "|") {
				row := strings.TrimSpace(lines[j])
				if strings.HasPrefix(row, "|") && !strings.HasSuffix(row, "|") {
					return fmt.Sprintf("第 %d 行表格未闭合（缺少行尾竖线 |）", j+1)
				}
				if cols := countTableColumns(row); cols != headerCols {
					return fmt.Sprintf("第 %d 行表格列数(%d)与表头(%d)不一致", j+1, cols, headerCols)
				}
				j++
			}
			i = j - 1
		}
	}
	if inFence {
		return "存在未闭合的代码块（```）"
	}
	return ""
}

func countTableColumns(line string) int {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimPrefix(trimmed, "|")
	trimmed = strings.TrimSuffix(trimmed, "|")
	if strings.TrimSpace(trimmed) == "" {
		return 0
	}
	return strings.Count(trimmed, "|") + 1
}

// knowledgeDocsFromEntries 把记忆条目转成 RunMemoryHygiene 所需的 KnowledgeDoc 切片。
func knowledgeDocsFromEntries(entries []memoryEntry) []KnowledgeDoc {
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
	return docs
}
