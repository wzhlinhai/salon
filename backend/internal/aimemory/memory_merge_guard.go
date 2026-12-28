package aimemory

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

const (
	// HygieneSimilarCandidate 表示两份笔记文本相似度达到候选门槛，仅提示人工或语义审阅，绝不直接合并。
	HygieneSimilarCandidate = "similar_candidate"
	// similarNoteCandidateThreshold 是相似度召回候选的 Jaccard 下限（仅用于找候选，绝不直接决定合并）。
	similarNoteCandidateThreshold = 0.45
	// mergeProvenanceHeading 是合并后笔记末尾保留原文与来源的固定标题。
	mergeProvenanceHeading = "## 合并来源（原文留痕）"
)

var (
	// ErrMergePolarityConflict 表示两份待合并笔记在否定词或语义极性上冲突（例如「可以打折」与「不可以打折」），禁止合并。
	ErrMergePolarityConflict = errors.New("否定词或语义极性冲突，禁止合并")
	// ErrMergeAmountConflict 表示两份待合并笔记包含不同的金额、折扣或数值门槛，禁止合并。
	ErrMergeAmountConflict = errors.New("金额或数值不同，禁止合并")
	// ErrMergeDateConflict 表示两份待合并笔记包含不同的日期、星期或时间点，禁止合并。
	ErrMergeDateConflict = errors.New("日期或时间不同，禁止合并")
	// ErrMergePersonConflict 表示两份待合并笔记涉及不同的人员或角色，禁止合并。
	ErrMergePersonConflict = errors.New("涉及人员不同，禁止合并")
)

// SimilarNoteCandidate 是一组由字符相似度召回的相似笔记候选对；SafeToAutoMerge 恒为 false，相似度绝不直接决定合并。
type SimilarNoteCandidate struct {
	Paths           [2]string `json:"paths"`
	Similarity      float64   `json:"similarity"`
	SafeToAutoMerge bool      `json:"safe_to_auto_merge"`
	BlockReason     string    `json:"block_reason,omitempty"`
}

// FormatTemporalAnchor 把营业日期与本地时刻拼成统一的显式时间锚点（如 2026-12-28 14:30）。
func FormatTemporalAnchor(businessDate string, at time.Time) string {
	d := strings.TrimSpace(businessDate)
	if at.IsZero() {
		return d
	}
	local := at.In(settings.Location)
	if d == "" {
		return local.Format("2006-01-02 15:04")
	}
	return d + " " + local.Format("15:04")
}

var (
	unconfirmedPromiseCues = []string{
		"待会儿", "待会", "稍后", "一会儿", "等会儿", "等会", "等下",
		"回头再", "回头去", "回头帮", "回头处理", "先承诺", "答应稍后",
	}
	promiseConfirmedCues = []string{
		"已完成", "已改好", "已修改", "已执行", "已生效", "已落地", "已结账", "已处理完",
	}
)

// IsUnconfirmedPromiseText 识别尚未在工具结果中确认落地的短期口头承诺或意向，防止「承诺」被误记成「已完成」或长期生效规则。
func IsUnconfirmedPromiseText(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	for _, done := range promiseConfirmedCues {
		if strings.Contains(s, done) {
			return false
		}
	}
	for _, cue := range unconfirmedPromiseCues {
		if strings.Contains(s, cue) {
			return true
		}
	}
	return false
}

// FindSimilarNoteCandidates 仅使用文本相似度召回相似的非人手写 notes/ 候选对；
// 完全相同的正文由精确去重处理，这里只返回非完全相同的高相似候选，且 SafeToAutoMerge 始终为 false。
func FindSimilarNoteCandidates(docs []KnowledgeDoc, staffNames []string) []SimilarNoteCandidate {
	var notes []KnowledgeDoc
	for _, d := range docs {
		if strings.HasPrefix(d.Path, "notes/") && d.Source != SourceManual && strings.TrimSpace(d.Content) != "" {
			notes = append(notes, d)
		}
	}
	sort.Slice(notes, func(i, j int) bool { return notes[i].Path < notes[j].Path })

	var out []SimilarNoteCandidate
	for i := 0; i < len(notes); i++ {
		normA := normalizeExactNote(notes[i].Content)
		for j := i + 1; j < len(notes); j++ {
			normB := normalizeExactNote(notes[j].Content)
			if normA == normB {
				// 完全相同走精确去重，不重复列为相似候选。
				continue
			}
			sim := noteBigramSimilarity(normA, normB)
			if sim < similarNoteCandidateThreshold {
				continue
			}
			blockReason := ""
			if err := CheckSafeNoteMerge([]memoryEntry{
				{Path: notes[i].Path, Content: notes[i].Content},
				{Path: notes[j].Path, Content: notes[j].Content},
			}, staffNames); err != nil {
				blockReason = err.Error()
			}
			out = append(out, SimilarNoteCandidate{
				Paths:           [2]string{notes[i].Path, notes[j].Path},
				Similarity:      float64(int(sim*1000+0.5)) / 1000,
				SafeToAutoMerge: false,
				BlockReason:     blockReason,
			})
		}
	}
	return out
}

// CheckSafeNoteMerge 是笔记合并的硬代码闸门：
// 1) 所有来源正文完全相同（忽略首尾和多余空白）时直接放行；
// 2) 非完全相同的合并必须逐对校验语义一致性：否定词/极性冲突、金额/数值不同、日期/时间不同、人员不同的一律拒绝合并。
func CheckSafeNoteMerge(sources []memoryEntry, staffNames []string) error {
	if len(sources) < 2 {
		return nil
	}
	if allSourcesExactMatch(sources) {
		return nil
	}
	for i := 0; i < len(sources); i++ {
		bodyA := stripMergeProvenance(sources[i].Content)
		for j := i + 1; j < len(sources); j++ {
			bodyB := stripMergeProvenance(sources[j].Content)
			if normalizeExactNote(bodyA) == normalizeExactNote(bodyB) {
				continue
			}
			if hasPolarityConflict(bodyA, bodyB) {
				return fmt.Errorf("%w（%s 与 %s）", ErrMergePolarityConflict, sources[i].Path, sources[j].Path)
			}
			if !sameStringSet(extractAmountSet(bodyA), extractAmountSet(bodyB)) {
				return fmt.Errorf("%w（%s 与 %s）", ErrMergeAmountConflict, sources[i].Path, sources[j].Path)
			}
			if !sameStringSet(extractDateSet(bodyA), extractDateSet(bodyB)) {
				return fmt.Errorf("%w（%s 与 %s）", ErrMergeDateConflict, sources[i].Path, sources[j].Path)
			}
			if !sameStringSet(extractPersonSet(bodyA, staffNames), extractPersonSet(bodyB, staffNames)) {
				return fmt.Errorf("%w（%s 与 %s）", ErrMergePersonConflict, sources[i].Path, sources[j].Path)
			}
		}
	}
	return nil
}

// AppendMergeProvenance 在合并后的笔记末尾附加来源路径、时间锚点与被合并原文留痕（超长时退化为仅路径与时间锚点，确保不超 MaxMemoryFileBytes）。
func AppendMergeProvenance(intoContent string, sources []memoryEntry) string {
	base := strings.TrimRight(stripMergeProvenance(intoContent), "\n")
	if len(sources) == 0 {
		return base
	}
	ordered := slices.Clone(sources)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })

	full := renderMergeProvenance(base, ordered, true)
	if byteLen(full) <= MaxMemoryFileBytes {
		return full
	}
	compact := renderMergeProvenance(base, ordered, false)
	if byteLen(compact) <= MaxMemoryFileBytes {
		return compact
	}
	return base
}

func renderMergeProvenance(base string, sources []memoryEntry, includeExcerpts bool) string {
	var b strings.Builder
	b.WriteString(base)
	b.WriteString("\n\n")
	b.WriteString(mergeProvenanceHeading)
	for _, src := range sources {
		anchor := FormatTemporalAnchor("", src.Updated)
		if anchor != "" {
			fmt.Fprintf(&b, "\n- %s（%s）", src.Path, anchor)
		} else {
			fmt.Fprintf(&b, "\n- %s", src.Path)
		}
		if includeExcerpts {
			orig := strings.TrimSpace(stripMergeProvenance(src.Content))
			if orig != "" && !strings.Contains(base, orig) {
				oneLine := strings.Join(strings.Fields(orig), " ")
				fmt.Fprintf(&b, "：%s", truncateRunes(oneLine, 200))
			}
		}
	}
	return b.String()
}

func stripMergeProvenance(content string) string {
	if idx := strings.Index(content, "\n\n"+mergeProvenanceHeading); idx >= 0 {
		return strings.TrimSpace(content[:idx])
	}
	if idx := strings.Index(content, "\n"+mergeProvenanceHeading); idx >= 0 {
		return strings.TrimSpace(content[:idx])
	}
	return strings.TrimSpace(content)
}

// RestoreMergedNotes 根据 ai_memory_versions 版本历史把一次误合并的笔记原子恢复：
// 被并掉的每个来源文件恢复回合并前的原文、种类与耐久度；合并目标文件若原先存在则恢复为合并前版本，否则删除并留一条 restore 版本。
func RestoreMergedNotes(ctx context.Context, q *dbgen.Queries, now time.Time, storeID, inboxID uuid.UUID, actorID *uuid.UUID, mergedPath string, sourcePaths []string) error {
	by := MemoryChange{Origin: OriginManual, Action: ActionRestore, ActorID: actorID}
	targetWasSource := slices.Contains(sourcePaths, mergedPath)

	for _, srcPath := range sourcePaths {
		versions, err := q.ListMemoryVersions(ctx, dbgen.ListMemoryVersionsParams{
			InboxID: inboxID, Path: srcPath, RowLimit: 20,
		})
		if err != nil {
			return err
		}
		var targetID *uuid.UUID
		for _, v := range versions {
			if v.Origin == OriginConsolidate && v.Existed {
				id := v.ID
				targetID = &id
				break
			}
		}
		if targetID == nil {
			return fmt.Errorf("no consolidatable pre-merge version found for %s", srcPath)
		}
		row, err := q.GetMemoryVersion(ctx, dbgen.GetMemoryVersionParams{InboxID: inboxID, ID: *targetID})
		if err != nil {
			return err
		}
		if _, err := restoreMemoryVersionRow(ctx, q, now, storeID, inboxID, row, row.FileSource, actorID, false); err != nil {
			return err
		}
	}

	if !targetWasSource && mergedPath != "" {
		if err := StoreDeleteMemory(ctx, q, now, inboxID, WriterRestore, mergedPath, by); err != nil {
			return err
		}
	}
	return reindexMemory(ctx, q, now, inboxID)
}

func allSourcesExactMatch(sources []memoryEntry) bool {
	first := normalizeExactNote(stripMergeProvenance(sources[0].Content))
	for _, s := range sources[1:] {
		if normalizeExactNote(stripMergeProvenance(s.Content)) != first {
			return false
		}
	}
	return true
}

func normalizeExactNote(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func noteBigramSimilarity(a, b string) float64 {
	ga := runeBigrams(a)
	gb := runeBigrams(b)
	if len(ga) == 0 || len(gb) == 0 {
		return 0
	}
	inter := 0
	for k := range ga {
		if gb[k] {
			inter++
		}
	}
	union := len(ga) + len(gb) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func runeBigrams(s string) map[string]bool {
	var runes []rune
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Han, r) {
			runes = append(runes, r)
		}
	}
	out := make(map[string]bool, len(runes))
	if len(runes) == 1 {
		out[string(runes)] = true
		return out
	}
	for i := 0; i+1 < len(runes); i++ {
		out[string(runes[i:i+2])] = true
	}
	return out
}

// negationPrefixes 按长度降序排列，避免短词先截断长否定词。
var negationPrefixes = []string{
	"不可以", "不允许", "不需要", "不能再", "不再", "不能", "不得", "不可", "不要", "不准", "不必", "不用",
	"无需", "不需", "禁止", "严禁", "拒绝", "免收", "不收", "不给", "不算", "不做", "不约", "不参加", "不打折",
	"没有", "没法", "无权", "不可用", "不", "没", "无", "非", "别", "勿", "免",
}

// nonNegatingCompounds 是虽含「非/别/不/没/无」单字但不表达否定语义的常见中文复合词，
// 在提取否定词干前跳过，避免把「非常喜欢」「特别在意」「不错」「没问题」「无论」误判成否定句。
var nonNegatingCompounds = []string{
	"没问题", "不用谢", "不客气", "非常", "特别", "不错", "没事", "无论", "不管", "不仅", "不但", "不光",
}

// polarityAntonymPairs 是常见业务反义对（不含显式「不」字时的肯定/禁止对立；避免使用「开/关」等单字造成「开单 vs 相关」误伤）。
var polarityAntonymPairs = [][2]string{
	{"允许", "禁止"},
	{"允许", "拒绝"},
	{"支持", "禁止"},
	{"支持", "拒绝"},
	{"可以", "禁止"},
	{"收取", "免收"},
	{"收费", "免费"},
	{"收手续费", "免手续费"},
	{"启用", "停用"},
	{"开启", "关闭"},
	{"打开", "关掉"},
	{"保留", "取消"},
	{"计入", "排除"},
	{"计入提成", "不计入提成"},
}

// hasPolarityConflict 检查两段记忆文本是否存在否定词或反义极性冲突（如「可以打折」与「不可以打折」、「允许挂账」与「禁止挂账」）。
func hasPolarityConflict(a, b string) bool {
	negA := extractNegatedStems(a)
	negB := extractNegatedStems(b)

	// 1) A 否定某动作/词干而 B 肯定出现同一词干（或反之）。
	if hasNegatedVsAffirmed(negA, b) || hasNegatedVsAffirmed(negB, a) {
		return true
	}
	// 2) 显式业务反义对（如「允许」vs「禁止」、「收费」vs「免费」）。
	for _, pair := range polarityAntonymPairs {
		pos, neg := pair[0], pair[1]
		aHasPos := containsAffirmed(a, pos)
		bHasPos := containsAffirmed(b, pos)
		aHasNeg := strings.Contains(a, neg)
		bHasNeg := strings.Contains(b, neg)
		if (aHasPos && !aHasNeg && bHasNeg && !bHasPos) || (bHasPos && !bHasNeg && aHasNeg && !aHasPos) {
			return true
		}
	}
	// 3) 兜底：若一段含否定前缀而另一段完全不含任何否定前缀（且文本不完全相同），视为极性不一致。
	return (len(negA) > 0) != (len(negB) > 0)
}

func extractNegatedStems(text string) map[string]bool {
	out := map[string]bool{}
	clauses := splitClauses(text)
	for _, clause := range clauses {
		runes := []rune(clause)
		for i := 0; i < len(runes); i++ {
			rest := string(runes[i:])
			if skip := matchCompoundPrefix(rest, nonNegatingCompounds); skip > 0 {
				i += skip - 1
				continue
			}
			for _, prefix := range negationPrefixes {
				if !strings.HasPrefix(rest, prefix) {
					continue
				}
				pRunes := utf8.RuneCountInString(prefix)
				tail := runes[i+pRunes:]
				// 把像「不打折」「不收」这类自带动词的否定词也拆出肯定词干（如「打折」「收」）。
				if strings.HasPrefix(prefix, "不") && pRunes >= 2 {
					stem := strings.TrimPrefix(prefix, "不")
					out[stem] = true
				}
				if strings.HasPrefix(prefix, "免") && pRunes >= 2 {
					stem := strings.TrimPrefix(prefix, "免")
					out[stem] = true
				}
				// 取否定词后 1~4 字作为被否定词干（如「不可以打折」->「打折」「可以打折」）。
				if len(tail) > 0 {
					for n := 1; n <= min(4, len(tail)); n++ {
						stem := string(tail[:n])
						if strings.TrimSpace(stem) != "" {
							out[stem] = true
						}
					}
					if strings.HasPrefix(prefix, "不") && pRunes >= 2 {
						combined := strings.TrimPrefix(prefix, "不") + string(tail[:min(2, len(tail))])
						out[combined] = true
					}
				}
				i += pRunes - 1
				break
			}
		}
	}
	return out
}

func matchCompoundPrefix(rest string, compounds []string) int {
	for _, c := range compounds {
		if strings.HasPrefix(rest, c) {
			return utf8.RuneCountInString(c)
		}
	}
	return 0
}

func hasNegatedVsAffirmed(negated map[string]bool, other string) bool {
	for stem := range negated {
		if utf8.RuneCountInString(stem) < 1 {
			continue
		}
		if containsAffirmed(other, stem) {
			return true
		}
	}
	return false
}

// containsAffirmed 报告 text 里是否出现未被否定词紧邻修饰的 stem。
func containsAffirmed(text, stem string) bool {
	if stem == "" {
		return false
	}
	for _, clause := range splitClauses(text) {
		start := 0
		for {
			idx := strings.Index(clause[start:], stem)
			if idx < 0 {
				break
			}
			pos := start + idx
			before := clause[:pos]
			negated := false
			for _, prefix := range negationPrefixes {
				if strings.HasSuffix(before, prefix) {
					negated = true
					break
				}
			}
			if !negated {
				return true
			}
			start = pos + len(stem)
		}
	}
	return false
}

func splitClauses(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case '\n', '\r', '，', ',', '。', '.', '；', ';', '！', '!', '？', '?', '、', '：', ':':
			return true
		}
		return false
	})
}

var (
	amountYuanRe     = regexp.MustCompile(`(?:[¥￥]\s*)(\d+(?:\.\d+)?)|(\d+(?:\.\d+)?)\s*(?:元|块钱|块)`)
	amountDiscountRe = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*折`)
	amountPercentRe  = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*[%％]`)
	amountUnitRe     = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(分钟|小时|天|次|张|个|倍)`)
	amountManJianRe  = regexp.MustCompile(`满\s*(\d+(?:\.\d+)?)\s*减\s*(\d+(?:\.\d+)?)`)
)

func extractAmountSet(text string) map[string]bool {
	out := map[string]bool{}
	for _, m := range amountManJianRe.FindAllStringSubmatch(text, -1) {
		out["manjian:"+normalizeNum(m[1])+"-"+normalizeNum(m[2])] = true
	}
	for _, m := range amountYuanRe.FindAllStringSubmatch(text, -1) {
		val := m[1]
		if val == "" {
			val = m[2]
		}
		out["yuan:"+normalizeNum(val)] = true
	}
	for _, m := range amountDiscountRe.FindAllStringSubmatch(text, -1) {
		out["zhe:"+normalizeNum(m[1])] = true
	}
	for _, m := range amountPercentRe.FindAllStringSubmatch(text, -1) {
		out["pct:"+normalizeNum(m[1])] = true
	}
	for _, m := range amountUnitRe.FindAllStringSubmatch(text, -1) {
		out[m[2]+":"+normalizeNum(m[1])] = true
	}
	return out
}

func normalizeNum(raw string) string {
	f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return strings.TrimSpace(raw)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

var (
	isoDateRe    = regexp.MustCompile(`\b(\d{4})[-/](\d{1,2})[-/](\d{1,2})\b`)
	cnFullDateRe = regexp.MustCompile(`(\d{4})年(\d{1,2})月(\d{1,2})[日号]`)
	cnMonthDayRe = regexp.MustCompile(`(\d{1,2})月(\d{1,2})[日号]`)
	monthlyDayRe = regexp.MustCompile(`每月\s*(\d{1,2})\s*[日号]`)
	clockTimeRe  = regexp.MustCompile(`\b(\d{1,2}):(\d{2})\b`)
	weekdayRe    = regexp.MustCompile(`(?:周|星期)([一二三四五六日天末])`)
)

func extractDateSet(text string) map[string]bool {
	out := map[string]bool{}
	cleaned := text
	for _, m := range isoDateRe.FindAllStringSubmatch(cleaned, -1) {
		out[fmt.Sprintf("date:%04s-%02s-%02s", m[1], pad2(m[2]), pad2(m[3]))] = true
	}
	cleaned = isoDateRe.ReplaceAllString(cleaned, " ")
	for _, m := range cnFullDateRe.FindAllStringSubmatch(cleaned, -1) {
		out[fmt.Sprintf("date:%04s-%02s-%02s", m[1], pad2(m[2]), pad2(m[3]))] = true
	}
	cleaned = cnFullDateRe.ReplaceAllString(cleaned, " ")
	for _, m := range cnMonthDayRe.FindAllStringSubmatch(cleaned, -1) {
		out[fmt.Sprintf("md:%02s-%02s", pad2(m[1]), pad2(m[2]))] = true
	}
	for _, m := range monthlyDayRe.FindAllStringSubmatch(cleaned, -1) {
		out["monthly:"+pad2(m[1])] = true
	}
	for _, m := range clockTimeRe.FindAllStringSubmatch(cleaned, -1) {
		out["time:"+pad2(m[1])+":"+m[2]] = true
	}
	for _, m := range weekdayRe.FindAllStringSubmatch(cleaned, -1) {
		day := m[1]
		if day == "天" {
			day = "日"
		}
		out["week:"+day] = true
	}
	return out
}

func pad2(s string) string {
	n, err := strconv.Atoi(s)
	if err != nil {
		return s
	}
	return fmt.Sprintf("%02d", n)
}

var (
	personPrefixRe   = regexp.MustCompile(`(?:小|阿|老)[\p{Han}]`)
	personTitleRe    = regexp.MustCompile(`[\p{Han}]{1,2}(?:老师|师傅|店长|经理|总监|助理|发型师|技师|姐|哥|总)`)
	personExplicitRe = regexp.MustCompile(`(?:员工|负责人|发型师|经办人)[:：]\s*([\p{Han}A-Za-z0-9_-]{2,12})`)
	personCustomerRe = regexp.MustCompile(`顾客[A-Z0-9]+`)
	personUUIDRe     = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	roleKeywords     = []string{"老板", "店长", "前台", "收银", "助理", "发型师", "技师", "经理"}
)

func extractPersonSet(text string, staffNames []string) map[string]bool {
	out := map[string]bool{}
	for _, name := range staffNames {
		trimmed := strings.TrimSpace(name)
		if utf8.RuneCountInString(trimmed) >= 2 && strings.Contains(text, trimmed) {
			out["staff:"+trimmed] = true
		}
	}
	for _, m := range personExplicitRe.FindAllStringSubmatch(text, -1) {
		out["person:"+m[1]] = true
	}
	for _, m := range personPrefixRe.FindAllString(text, -1) {
		if m == "小时" || m == "小票" || m == "小数" || m == "老客" || m == "老顾" {
			continue
		}
		out["person:"+m] = true
	}
	for _, m := range personTitleRe.FindAllString(text, -1) {
		out["person:"+m] = true
	}
	for _, m := range personCustomerRe.FindAllString(text, -1) {
		out["cust:"+m] = true
	}
	for _, m := range personUUIDRe.FindAllString(text, -1) {
		out["id:"+strings.ToLower(m)] = true
	}
	for _, role := range roleKeywords {
		if strings.Contains(text, role) {
			out["role:"+role] = true
		}
	}
	return out
}

func sameStringSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}
