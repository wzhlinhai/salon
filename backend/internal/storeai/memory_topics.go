package storeai

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

const replacedTopicPrefix = "- 已替代（"

func isMemoryTopic(path string) bool {
	return strings.HasPrefix(path, "topics/")
}

func topicReadOnly() error {
	return ops.Rule("主题页只由夜间整理维护")
}

func coreReadOnly() error {
	return ops.Rule("core.md 只由夜间整理维护")
}

// activeTopicContent 给召回层的正文只保留仍有效的条目，后台读取保留完整历史。
func activeTopicContent(content string) string {
	lines := strings.Split(content, "\n")
	return strings.Join(slices.DeleteFunc(lines, func(line string) bool {
		return strings.HasPrefix(line, replacedTopicPrefix)
	}), "\n")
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

type nightlyTopicCandidate struct {
	path string
	date string
}

type nightlyTopicWrite struct {
	path    string
	content string
}

// planTopicUpdate 根据本窗口内真实存在的笔记追加条目。旧条目只能显式标成已替代，原日期和原文始终保留。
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
	for _, entry := range update.Entries {
		date, ok := candidates[entry.Note]
		text := strings.TrimSpace(entry.Text)
		if !ok || !validTopicText(text) {
			return "", errors.New("entry needs an in-window note and single-line text")
		}
		if entry.Replaces != "" {
			i := slices.Index(lines, entry.Replaces)
			if i < 1 {
				return "", errors.New("replacement must quote an active entry verbatim")
			}
			previous, active := topicEntryText(lines[i])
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
		line := fmt.Sprintf("- %s %s", date, text)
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

func topicEntryText(line string) (string, bool) {
	text, ok := strings.CutPrefix(line, "- ")
	if !ok || strings.HasPrefix(line, replacedTopicPrefix) {
		return "", false
	}
	_, body, found := strings.Cut(text, " ")
	return body, found
}

func validTopicText(text string) bool {
	return text != "" && !strings.ContainsAny(text, "\u2028\u2029") && strings.IndexFunc(text, unicode.IsControl) < 0
}
