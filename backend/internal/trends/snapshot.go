package trends

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// 采到的外部文字存进库之前先限长（标题、摘要、链接）；门店 AI 读取时再加外部来源标记（见 ops 的 aitext 标签）。
const (
	// MaxTitleRunes：标题最多 60 字，够认出是哪条内容，也挡住用长标题塞指令。
	MaxTitleRunes = 60
	// MaxSummaryRunes：摘要最多 150 字。
	MaxSummaryRunes = 150
	// MaxURLRunes：链接最多 300 字；超长的丢掉不存（截断的链接点不开）。
	MaxURLRunes = 300
	// TopPosts：每个词存互动最高的几条。
	TopPosts = 3
	// HotThreshold：互动数达到它的内容算「高互动」。小红书一条普通内容多是几十到几百互动，上千算明显跑出来的，够区分爆款。
	HotThreshold int64 = 1000
)

// Clip 把外部文字压成一行并限长：换行和连续空白合成一个空格，超过 max 字截断加省略号。
func Clip(text string, max int) string {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) <= max {
		return text
	}
	return string([]rune(text)[:max]) + "…"
}

// TopPost 是互动最高的一条内容。
type TopPost struct {
	Title       string    `json:"title" aitext:"trend"`
	Interaction int64     `json:"interaction"`
	PublishedAt time.Time `json:"published_at"`
	URL         string    `json:"url" aitext:"trend"`
}

// Snapshot 是一个词在一个平台上一周的互动概况。
type Snapshot struct {
	SampleCount       int
	InteractionTotal  int64
	InteractionMedian int64
	HotCount          int
	Index             *int64
	Top               []TopPost
}

// BuildSnapshot 把搜索结果算成快照：只算 [since, until) 内发布的内容（采集周之外的不算，补采时来源里已有下一周的内容）。中位数是互动数排序后居中的值（偶数条取中间两条的平均、舍去小数），
// 用中位数是为了让一条爆款不把整周带成「在涨」；互动合计和高互动条数另外给出。
func BuildSnapshot(result SearchResult, since, until time.Time) Snapshot {
	var posts []Post
	for _, p := range result.Posts {
		if p.PublishedAt.Before(since) || !p.PublishedAt.Before(until) {
			continue
		}
		posts = append(posts, p)
	}
	snap := Snapshot{SampleCount: len(posts), Index: result.Index, Top: []TopPost{}}
	if len(posts) == 0 {
		return snap
	}
	counts := make([]int64, len(posts))
	for i, p := range posts {
		counts[i] = p.Interaction()
		snap.InteractionTotal += counts[i]
		if counts[i] >= HotThreshold {
			snap.HotCount++
		}
	}
	sorted := slices.Clone(counts)
	slices.Sort(sorted)
	if n := len(sorted); n%2 == 1 {
		snap.InteractionMedian = sorted[n/2]
	} else {
		snap.InteractionMedian = (sorted[n/2-1] + sorted[n/2]) / 2
	}
	order := make([]int, len(posts))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(counts[b], counts[a]) })
	for _, i := range order[:min(TopPosts, len(order))] {
		p := posts[i]
		url := strings.TrimSpace(p.URL)
		if utf8.RuneCountInString(url) > MaxURLRunes {
			url = ""
		}
		snap.Top = append(snap.Top, TopPost{Title: Clip(p.Title, MaxTitleRunes), Interaction: counts[i], PublishedAt: p.PublishedAt.UTC(), URL: url})
	}
	return snap
}

// topJSON 是前几条的存储形式。
func (s Snapshot) topJSON() []byte {
	raw, err := json.Marshal(s.Top)
	if err != nil {
		return []byte("[]")
	}
	return raw
}
