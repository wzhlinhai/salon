package trends

import (
	"fmt"
	"strconv"
	"strings"
)

// DefaultMonthlyCalls 是每家门店每个自然月最多向来源发多少次请求。
// 自部署的来源不花钱，限它是防刷号：一个词在一个平台一周一次，20 个词 × 2 个平台 × 约 5 周 = 200，
// 20 个公众号 × 约 5 周 = 100，合计 300，再留一点余量就是 400。超过就停，下个月重新算。
const DefaultMonthlyCalls = 400

// 名单上限：关键词和公众号各 20 个。20 个词覆盖本店主营项目、几个常见手法和几个热点已够写一页简报；
// 再多一是简报读不过来，二是撞上每月调用上限、拖慢采集，三是来源账号被刷的风险。
const (
	MaxKeywords = 20
	MaxAccounts = 20
)

// Service 是已配置好的来源和调用上限。没配置来源就不建它（nil）：采集循环不启动，页面看到的状态是「没开」。
type Service struct {
	// Keyword 是关键词搜索类来源（每个平台一个）。
	Keyword []KeywordSource
	// Articles 是公众号来源，没有就为 nil。
	Articles ArticleSource
	// MonthlyCalls 是每店每月调用次数上限；0 按 DefaultMonthlyCalls。
	MonthlyCalls int
}

// Enabled 报告功能有没有开：至少配了一个来源。nil 的 Service 是没开。
func (s *Service) Enabled() bool {
	return s != nil && (len(s.Keyword) > 0 || s.Articles != nil)
}

// Limit 是每店每月调用次数上限。
func (s *Service) Limit() int {
	if s == nil || s.MonthlyCalls <= 0 {
		return DefaultMonthlyCalls
	}
	return s.MonthlyCalls
}

// Platforms 是已配置的平台，顺序固定：关键词类按配置顺序，公众号最后。
func (s *Service) Platforms() []Platform {
	if s == nil {
		return nil
	}
	var out []Platform
	for _, source := range s.Keyword {
		out = append(out, source.Platform())
	}
	if s.Articles != nil {
		out = append(out, Wechat)
	}
	return out
}

// 环境变量（只从本机环境读，不进仓库、不进数据库）。
const (
	// EnvFake 为 on 时用假来源：开发时看页面和简报用，数据是算出来的示例，不是真实的。
	EnvFake = "TRENDS_FAKE"
	// EnvMonthlyCalls 覆盖每店每月调用次数上限。
	EnvMonthlyCalls = "TRENDS_MONTHLY_CALLS"
	// 下面三个是真实来源的本机服务地址，留给真实适配器（下一轮）；本轮设了会启动失败，免得以为已经在采。
	EnvXiaohongshuURL = "TRENDS_XHS_URL"
	EnvDouyinURL      = "TRENDS_DOUYIN_URL"
	EnvWechatURL      = "TRENDS_WECHAT_URL"
)

// FromEnv 按环境变量建来源配置。什么都没配返回 nil（功能没开）；配错了返回错误，让服务启动时就报出来。
func FromEnv(getenv func(string) string) (*Service, error) {
	limit := 0
	if raw := strings.TrimSpace(getenv(EnvMonthlyCalls)); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("trends: %s 必须是正整数，现在是 %q", EnvMonthlyCalls, raw)
		}
		limit = n
	}
	for _, name := range []string{EnvXiaohongshuURL, EnvDouyinURL, EnvWechatURL} {
		if strings.TrimSpace(getenv(name)) != "" {
			return nil, fmt.Errorf("trends: %s 已设置，但真实来源的适配器还没有接入；只能用 %s=on 的假来源", name, EnvFake)
		}
	}
	if strings.TrimSpace(getenv(EnvFake)) != "on" {
		return nil, nil
	}
	return &Service{
		Keyword:      []KeywordSource{NewFakeKeywordSource(Xiaohongshu), NewFakeKeywordSource(Douyin)},
		Articles:     NewFakeArticleSource(),
		MonthlyCalls: limit,
	}, nil
}
