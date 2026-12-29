package aimemory

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

const replacedTopicPrefix = "- 已替代（"

// MaxTopicPages 是一个收件箱 topics/ 主题页的份数上限（#646「少而精」）：照 Anthropic 记忆文章里 Pokémon 实验的后期模型，
// 只留 9 个核心策略文件加 1 个 global.md 推进效率成倍提高，早期模型事无巨细写了 413 个文件、陷进整理死循环；
// 这里 core.md 就是 global.md，主题页取 10 份。超了整理要先合并再写；整理完仍超限，这一晚新开的主题页整页不写。
const MaxTopicPages = 10

// topicSourcePattern 认出主题页条目行尾的来源笔记「 [notes/<名>.md]」（#646）：整理删已吸收的笔记前，凭它确认主题页里有引用这份笔记的条目；
// 召回时去掉，白天的 AI 只看事实。来源是当天记录（R1…）的条目不带：记录编号只在一晚的输入里有意义。
var topicSourcePattern = regexp.MustCompile(` \[(notes/[a-z0-9][a-z0-9_-]{0,63}\.md)\]$`)

// topicSourceSuffix 是来源为笔记的条目行尾；来源不是笔记路径时为空。
func topicSourceSuffix(note string) string {
	if !strings.HasPrefix(note, "notes/") {
		return ""
	}
	return " [" + note + "]"
}

// topicCitesNote 报告主题页正文里有没有引用这份笔记的条目（有效的或已替代的都算：内容都已经进了主题页）。
func topicCitesNote(content, note string) bool {
	for _, line := range strings.Split(content, "\n") {
		if m := topicSourcePattern.FindStringSubmatch(line); m != nil && m[1] == note && strings.HasPrefix(line, "- ") {
			return true
		}
	}
	return false
}

func isMemoryTopic(path string) bool {
	return strings.HasPrefix(path, "topics/")
}

func topicReadOnly() error {
	return ops.Rule("主题页只由夜间整理维护")
}

func coreReadOnly() error {
	return ops.Rule("core.md 只由夜间整理维护")
}

// activeTopicContent 给召回层的正文只保留仍有效的条目，并去掉条目行尾的来源笔记；后台读取保留完整历史。
func activeTopicContent(content string) string {
	lines := slices.DeleteFunc(strings.Split(content, "\n"), func(line string) bool {
		return strings.HasPrefix(line, replacedTopicPrefix)
	})
	for i, line := range lines {
		lines[i] = topicSourcePattern.ReplaceAllString(line, "")
	}
	return strings.Join(lines, "\n")
}

type nightlyTopicUpdate struct {
	Path    string              `json:"path"`
	Title   string              `json:"title"`
	Entries []nightlyTopicEntry `json:"entries"`
}

type nightlyTopicEntry struct {
	Note     string `json:"note"`
	Text     string `json:"text"`
	Replaces string `json:"replaces"`
}

type nightlyTopicWrite struct {
	path    string
	content string
}

// withValidTopicPath 把模型起的不合规主题页名（多半是中文，如 topics/报价规则.md）换成合规的，整页内容不因名字丢掉。
// 新名由原名算出：同一个名字在别的批、下一晚都落到同一页。没给标题就用原名当标题；不在 topics/ 下的、没有名字的原样返回，由校验丢掉。
func withValidTopicPath(update nightlyTopicUpdate) nightlyTopicUpdate {
	rest, ok := strings.CutPrefix(update.Path, "topics/")
	name := strings.TrimSpace(strings.TrimSuffix(rest, ".md"))
	if !ok || name == "" || validMemoryPath(update.Path) {
		return update
	}
	sum := sha256.Sum256([]byte(name))
	update.Path = fmt.Sprintf("topics/topic-%x.md", sum[:6])
	if strings.TrimSpace(update.Title) == "" {
		update.Title = name
	}
	return update
}

// planTopicUpdate 根据 candidates（本批的笔记路径和记录编号到营业日期）追加条目，来源是笔记的条目行尾带上来源。旧条目只能显式标成已替代，原日期和原文始终保留。
func planTopicUpdate(update nightlyTopicUpdate, old memoryEntry, candidates map[string]string) (string, error) {
	if !isMemoryTopic(update.Path) || !validMemoryPath(update.Path) || old.Source == SourceManual {
		return "", errors.New("bad or manually restored topic path")
	}
	if len(update.Entries) == 0 {
		return "", errors.New("no topic entries")
	}
	lines := strings.Split(strings.TrimRight(old.Content, "\n"), "\n")
	if old.Path == "" {
		title := strings.TrimSpace(update.Title)
		if !validTopicText(title) {
			return "", errors.New("new topic needs a single-line title")
		}
		lines = []string{"# " + title}
	}
	before := slices.Clone(lines)
	for _, entry := range update.Entries {
		date, ok := candidates[entry.Note]
		text := strings.TrimSpace(entry.Text)
		if !ok || !validTopicText(text) {
			return "", errors.New("entry needs an in-window note and single-line text")
		}
		if IsUnconfirmedPromiseText(text) {
			return "", errors.New("unconfirmed promise cannot be recorded as an established fact")
		}
		if entry.Replaces != "" {
			// 模型照抄整行时可能漏掉行尾的来源，去掉来源之后一样也认。
			quoted := func(line string) bool {
				return line == entry.Replaces || topicSourcePattern.ReplaceAllString(line, "") == entry.Replaces
			}
			i, from := slices.IndexFunc(lines, quoted), lines
			if i < 0 {
				// 同一句话记了几天时，前一个条目已经把几行一起标了已替代；模型再逐行引用的，按更新前的样子认。
				i, from = slices.IndexFunc(before, quoted), before
			}
			if i < 1 {
				return "", errors.New("replacement must quote an active entry verbatim")
			}
			previous, active := topicEntryText(from[i])
			if !active {
				return "", errors.New("replacement must quote an active entry verbatim")
			}
			if previous != text {
				for j, line := range lines[1:] {
					body, active := topicEntryText(line)
					if active && body == previous {
						lines[j+1] = replacedTopicPrefix + date + "）" + strings.TrimPrefix(line, "- ")
					}
				}
			}
		}
		line := fmt.Sprintf("- %s %s%s", date, text, topicSourceSuffix(entry.Note))
		if !slices.Contains(lines[1:], line) {
			lines = append(lines, line)
		}
	}
	content := strings.Join(lines, "\n") + "\n"
	if byteLen(content) > MaxMemoryFileBytes || checkMemoryContent(content) != nil {
		return "", errors.New("unusable topic content")
	}
	return content, nil
}

// topicEntryText 返回有效条目去掉日期和行尾来源之后的正文；已替代的、不是条目的行返回 false。
func topicEntryText(line string) (string, bool) {
	text, ok := strings.CutPrefix(line, "- ")
	if !ok || strings.HasPrefix(line, replacedTopicPrefix) {
		return "", false
	}
	_, body, found := strings.Cut(topicSourcePattern.ReplaceAllString(text, ""), " ")
	return body, found
}

func validTopicText(text string) bool {
	return text != "" && !strings.ContainsAny(text, "\u2028\u2029") && strings.IndexFunc(text, unicode.IsControl) < 0
}
