package trends

import (
	"context"
	"hash/fnv"
	"sync"
	"time"
)

// FakeCall 是假来源收到的一次调用：只有目标名字和时间窗，正好是对外会发出去的全部内容。
type FakeCall struct {
	Platform Platform
	Target   string
	Since    time.Time
	Until    time.Time
}

// FakeKeywordSource 是测试和开发用的关键词来源：按词预设结果或错误；没预设的词按词和时间算出一组固定的内容。
type FakeKeywordSource struct {
	platform Platform
	mu       sync.Mutex
	results  map[string]SearchResult
	errs     map[string]error
	calls    []FakeCall
}

// NewFakeKeywordSource 建一个平台为 platform 的假关键词来源。
func NewFakeKeywordSource(platform Platform) *FakeKeywordSource {
	return &FakeKeywordSource{platform: platform, results: map[string]SearchResult{}, errs: map[string]error{}}
}

// Platform 实现 KeywordSource。
func (f *FakeKeywordSource) Platform() Platform { return f.platform }

// Set 预设一个词的搜索结果。
func (f *FakeKeywordSource) Set(keyword string, result SearchResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[keyword] = result
	delete(f.errs, keyword)
}

// Fail 预设一个词的搜索失败。
func (f *FakeKeywordSource) Fail(keyword string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[keyword] = err
}

// Calls 返回收到过的全部调用。
func (f *FakeKeywordSource) Calls() []FakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeCall(nil), f.calls...)
}

// Search 实现 KeywordSource。
func (f *FakeKeywordSource) Search(_ context.Context, keyword string, since, until time.Time) (SearchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, FakeCall{Platform: f.platform, Target: keyword, Since: since, Until: until})
	if err, ok := f.errs[keyword]; ok {
		return SearchResult{}, err
	}
	if result, ok := f.results[keyword]; ok {
		return result, nil
	}
	return generatedResult(f.platform, keyword, since), nil
}

// generatedResult 按平台、词和时间算一组固定的内容，开发时没有真实来源也能看到页面和简报；不是真实数据。
func generatedResult(platform Platform, keyword string, since time.Time) SearchResult {
	h := fnv.New64a()
	_, _ = h.Write([]byte(string(platform) + "/" + keyword + "/" + since.UTC().Format("2006-01-02")))
	seed := int64(h.Sum64() >> 1)
	posts := make([]Post, 0, 6)
	for i := int64(0); i < 6; i++ {
		likes := (seed>>(i*3))%900 + 20
		posts = append(posts, Post{
			Title: "示例内容 " + keyword, Likes: likes, Favorites: likes / 3, Comments: likes / 10,
			PublishedAt: since.Add(time.Duration(i+1) * 6 * time.Hour), URL: "https://example.invalid/post/" + string(platform),
		})
	}
	return SearchResult{Posts: posts}
}

// FakeArticleSource 是测试和开发用的公众号来源。
type FakeArticleSource struct {
	mu       sync.Mutex
	articles map[string][]Article
	errs     map[string]error
	calls    []FakeCall
}

// NewFakeArticleSource 建一个假公众号来源。
func NewFakeArticleSource() *FakeArticleSource {
	return &FakeArticleSource{articles: map[string][]Article{}, errs: map[string]error{}}
}

// Platform 实现 ArticleSource。
func (f *FakeArticleSource) Platform() Platform { return Wechat }

// Set 预设一个公众号取到的文章。
func (f *FakeArticleSource) Set(account string, articles ...Article) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.articles[account] = articles
	delete(f.errs, account)
}

// Fail 预设一个公众号取文章失败。
func (f *FakeArticleSource) Fail(account string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[account] = err
}

// Calls 返回收到过的全部调用。
func (f *FakeArticleSource) Calls() []FakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeCall(nil), f.calls...)
}

// Articles 实现 ArticleSource；没预设的号返回空。
func (f *FakeArticleSource) Articles(_ context.Context, account string, since, until time.Time) ([]Article, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, FakeCall{Platform: Wechat, Target: account, Since: since, Until: until})
	if err, ok := f.errs[account]; ok {
		return nil, err
	}
	return append([]Article(nil), f.articles[account]...), nil
}
