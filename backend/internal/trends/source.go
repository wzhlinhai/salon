// Package trends 是美发热点追踪（工单 #641）：每周从自部署的来源采集门店关键词的互动快照和公众号文章，
// 存成按门店隔离的快照，由门店 AI 对照本店数据写周简报。
//
// 采集在后台循环里做，不在任何 AI 运行里调外部来源；对外只发关键词和公众号名字，没有顾客和员工资料。
package trends

import (
	"context"
	"errors"
	"time"
)

// Platform 是来源平台。
type Platform string

const (
	// Xiaohongshu 是小红书（自部署 xiaohongshu-mcp）：关键词搜索。
	Xiaohongshu Platform = "xiaohongshu"
	// Douyin 是抖音（自部署 Douyin_TikTok_Download_API）：关键词搜索。
	Douyin Platform = "douyin"
	// Wechat 是微信公众号（自部署 wechrss，走微信读书）：按名单取文章，没有互动数。
	Wechat Platform = "wechat"
)

// Label 是平台中文名。
func (p Platform) Label() string {
	switch p {
	case Xiaohongshu:
		return "小红书"
	case Douyin:
		return "抖音"
	case Wechat:
		return "微信公众号"
	default:
		return string(p)
	}
}

// ErrLoginExpired 是来源的登录失效：要人重新登录（扫码）才能恢复。采集遇到它记一次「要重新登录」，本轮不再调这个平台，也不重试。
// 其他任何错误都算「其他错误」：记录后接着采下一个词。
var ErrLoginExpired = errors.New("trends: login expired")

// Post 是关键词搜索返回的一条内容。互动数是来源给的点赞、收藏、评论数，没有的项为 0。
type Post struct {
	Title       string
	Likes       int64
	Favorites   int64
	Comments    int64
	PublishedAt time.Time
	URL         string
}

// Interaction 是这条内容的互动数：点赞、收藏、评论之和，负数当 0。
func (p Post) Interaction() int64 {
	return max(p.Likes, 0) + max(p.Favorites, 0) + max(p.Comments, 0)
}

// SearchResult 是一个关键词在一个平台上的搜索结果。
type SearchResult struct {
	Posts []Post
	// Index 是来源自己给的热度指数；没有就为 nil。
	Index *int64
}

// KeywordSource 是关键词搜索类来源（小红书、抖音）。真实适配器通过 HTTP 调本机容器，代码不进仓库的来源服务。
//
// 对外只有关键词和时间窗 [since, until)：Search 的入参里没有、也不应该加任何门店、顾客、员工的信息。
// 时间窗是采集的那一周（周一 0 点到下周一 0 点）：补采时来源已经有下一周的内容，适配器能按窗取就按窗取。
// 登录失效返回 ErrLoginExpired（可以用 fmt.Errorf("%w") 包着）；其他错误原样返回。窗外发布的内容适配器可以不返回，返回了也会被丢弃。
type KeywordSource interface {
	Platform() Platform
	Search(ctx context.Context, keyword string, since, until time.Time) (SearchResult, error)
}

// Article 是一篇公众号文章。Key 是来源给的文章编号（没有就用链接），同一篇每店只存一次。
type Article struct {
	Key         string
	Account     string
	Title       string
	Summary     string
	URL         string
	PublishedAt time.Time
}

// ArticleSource 是公众号类来源（wechrss）：按订阅名单取某个号在 [since, until) 内发的文章，没有互动数。
// 约定同 KeywordSource：入参只有公众号名字和时间窗；登录失效返回 ErrLoginExpired。
type ArticleSource interface {
	Platform() Platform
	Articles(ctx context.Context, account string, since, until time.Time) ([]Article, error)
}
