package trends

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// 权限：看趋势、简报和名单用现有的 report.view（经营报表权限，店长和老板默认有）；增删名单用 settings.manage（门店设置，默认只有老板）。
// 名单决定对外发什么词，属于门店设置；没有新增权限，各角色要不要看按角色权限配置，不按角色名判断。

// KeywordItem 是名单里的一个关键词。
type KeywordItem struct {
	ID      uuid.UUID `json:"id"`
	Keyword string    `json:"keyword"`
}

// KeywordList 是本店的关键词名单。
type KeywordList struct {
	Items []KeywordItem `json:"items"`
	Limit int           `json:"limit" doc:"名单上限"`
}

// AccountItem 是名单里的一个公众号。
type AccountItem struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// AccountList 是本店的公众号名单。
type AccountList struct {
	Items []AccountItem `json:"items"`
	Limit int           `json:"limit" doc:"名单上限"`
}

// TrendListInput 是列名单的参数（无）。
type TrendListInput struct{}

// AddKeywordsInput 是新增关键词的参数。已在名单里的词跳过。
type AddKeywordsInput struct {
	Keywords []string `json:"keywords" minItems:"1" maxItems:"20" doc:"要加的关键词，每个 1 到 20 字；已在名单里的跳过。名单最多 20 个"`
}

// DeleteKeywordInput 是删除关键词的参数。
type DeleteKeywordInput struct {
	ID uuid.UUID `json:"id"`
}

// AddAccountsInput 是新增公众号的参数。
type AddAccountsInput struct {
	Names []string `json:"names" minItems:"1" maxItems:"20" doc:"要加的公众号名字，每个 1 到 40 字；已在名单里的跳过。名单最多 20 个"`
}

// DeleteAccountInput 是删除公众号的参数。
type DeleteAccountInput struct {
	ID uuid.UUID `json:"id"`
}

// TrendSnapshotInput 是读最近一周快照的参数（无）。
type TrendSnapshotInput struct{}

// 涨跌信号（只按互动中位数判断，一条爆款带起的合计不算在涨）。
const (
	SignalNew          = "new"          // 没有上一周的快照：不写涨跌
	SignalInsufficient = "insufficient" // 本周或上周样本太少：不判断
	SignalRising       = "rising"
	SignalFalling      = "falling"
	SignalFlat         = "flat"
)

const (
	// RiseFallPercent：互动中位数比上周变化达到这个百分比才算涨或跌。
	RiseFallPercent = 20
	// MinSample：样本条数少于它不判断涨跌（几条内容的中位数没有意义）。
	MinSample = 3
)

// TrendWeek 是一个词在一个平台上一周的互动概况。
type TrendWeek struct {
	WeekStart         string    `json:"week_start" doc:"这一周的周一，YYYY-MM-DD"`
	SampleCount       int       `json:"sample_count" doc:"采到的内容条数"`
	InteractionTotal  int64     `json:"interaction_total" doc:"点赞、收藏、评论合计"`
	InteractionMedian int64     `json:"interaction_median" doc:"每条互动数的中位数"`
	HotCount          int       `json:"hot_count" doc:"高互动（互动数不低于 1000）的条数"`
	Index             *int64    `json:"index,omitempty" nullable:"true" doc:"来源给的热度指数，没有就为空"`
	Top               []TopPost `json:"top" doc:"互动最高的几条"`
}

// KeywordTrend 是一个词在一个平台上最近一周和上一周的对照。
type KeywordTrend struct {
	Keyword             string     `json:"keyword"`
	Platform            Platform   `json:"platform" enum:"xiaohongshu,douyin"`
	This                TrendWeek  `json:"this_week"`
	Previous            *TrendWeek `json:"previous_week,omitempty" doc:"上一周的快照；没有就为空"`
	Signal              string     `json:"signal" enum:"new,insufficient,rising,falling,flat" doc:"涨跌信号，按互动中位数比上周变化 20% 判断；new 是没有上周快照，insufficient 是样本太少，这两种不写涨跌"`
	MedianChangePercent *int       `json:"median_change_percent,omitempty" nullable:"true" doc:"互动中位数比上周变化的百分比，上周中位数为 0 或没有上周时为空"`
	TopSharePercent     int        `json:"top_share_percent" doc:"互动最高的一条占互动合计的百分比；很高说明是一条爆款带起的"`
}

// TrendArticle 是本周收到的一篇公众号文章。
type TrendArticle struct {
	Account     string    `json:"account" aitext:"trend"`
	Title       string    `json:"title" aitext:"trend"`
	Summary     string    `json:"summary" aitext:"trend"`
	URL         string    `json:"url" aitext:"trend"`
	PublishedAt time.Time `json:"published_at"`
}

// TrendSnapshot 是最近一周的快照和公众号文章，门店 AI 写简报用。
type TrendSnapshot struct {
	WeekStart string         `json:"week_start,omitempty" doc:"最近一次采集的那一周的周一；还没采过就为空"`
	Keywords  []KeywordTrend `json:"keywords" doc:"按互动中位数涨幅从高到低；没有涨幅的按词排在后面"`
	Articles  []TrendArticle `json:"articles" doc:"本周收到的公众号文章，最多 50 篇"`
}

// TrendSeriesInput 是读周趋势的参数。
type TrendSeriesInput struct {
	Weeks int `json:"weeks,omitempty" minimum:"1" maximum:"12" doc:"最近几周，不填为 8"`
}

// SeriesPlatform 是一个词在一个平台上逐周的互动概况，按周从早到晚。
type SeriesPlatform struct {
	Platform Platform    `json:"platform" enum:"xiaohongshu,douyin"`
	Weeks    []TrendWeek `json:"weeks"`
}

// KeywordSeries 是一个词的周趋势。
type KeywordSeries struct {
	Keyword   string           `json:"keyword"`
	Platforms []SeriesPlatform `json:"platforms"`
}

// TrendSeries 是各关键词近几周的趋势。
type TrendSeries struct {
	Keywords []KeywordSeries `json:"keywords"`
}

// TrendOverviewInput 是读简报和来源状态的参数（无）。
type TrendOverviewInput struct{}

// TrendBrief 是一期周简报。
type TrendBrief struct {
	WeekStart string    `json:"week_start"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

// TrendSourceStatus 是一个来源平台的状态。
type TrendSourceStatus struct {
	Platform     Platform   `json:"platform" enum:"xiaohongshu,douyin,wechat"`
	Label        string     `json:"label" doc:"平台中文名"`
	Status       string     `json:"status" enum:"disabled,ok,login_expired" doc:"没开、正常、要重新登录"`
	LastCalledAt *time.Time `json:"last_called_at,omitempty" nullable:"true" doc:"最近一次调用的时间"`
	RecentErrors int        `json:"recent_errors" doc:"近 7 天的其他错误次数"`
}

// TrendOverview 是简报页要的全部：功能开没开、各来源状态、本月调用量、最近一期简报。
type TrendOverview struct {
	Enabled      bool                `json:"enabled" doc:"有没有配置来源；false 是「没开」"`
	Sources      []TrendSourceStatus `json:"sources"`
	MonthCalls   int                 `json:"month_calls" doc:"本月已向来源发的请求数"`
	MonthlyLimit int                 `json:"monthly_limit" doc:"每月请求数上限"`
	Capped       bool                `json:"capped" doc:"本月请求数已到上限：采集已停，下个月才恢复；页面要提示，免得以为是来源出了问题"`
	Brief        *TrendBrief         `json:"brief,omitempty" doc:"最近一期简报，还没有就为空"`
}

// Register 注册行业趋势的操作。svc 为 nil（没配来源）时名单照常能维护，概览里功能显示「没开」。
func Register(r *ops.Registry, svc *Service) {
	ops.Register(r, ops.Operation[TrendListInput, KeywordList]{
		Name: "list_trend_keywords", Summary: "列出行业趋势追踪的关键词名单", Kind: ops.Read,
		Permission: perm.ReportView, AI: ops.AIDirect, Deferred: true, Handle: listKeywords,
	})
	ops.Register(r, ops.Operation[AddKeywordsInput, KeywordList]{
		Name: "add_trend_keywords", Summary: "往行业趋势追踪的关键词名单里加词（最多 20 个）", Kind: ops.Write,
		Permission: perm.SettingsManage, AI: ops.AIDraft, RiskTier: ops.TierStandard, Handle: addKeywords,
	})
	ops.Register(r, ops.Operation[DeleteKeywordInput, KeywordList]{
		Name: "delete_trend_keyword", Summary: "从行业趋势追踪的关键词名单里删一个词", Kind: ops.Write,
		Permission: perm.SettingsManage, AI: ops.AIDraft, RiskTier: ops.TierStandard, Handle: deleteKeyword,
	})
	ops.Register(r, ops.Operation[TrendListInput, AccountList]{
		Name: "list_trend_accounts", Summary: "列出行业趋势追踪的公众号名单", Kind: ops.Read,
		Permission: perm.ReportView, AI: ops.AIDirect, Deferred: true, Handle: listAccounts,
	})
	ops.Register(r, ops.Operation[AddAccountsInput, AccountList]{
		Name: "add_trend_accounts", Summary: "往行业趋势追踪的公众号名单里加公众号（最多 20 个）", Kind: ops.Write,
		Permission: perm.SettingsManage, AI: ops.AIDraft, RiskTier: ops.TierStandard, Handle: addAccounts,
	})
	ops.Register(r, ops.Operation[DeleteAccountInput, AccountList]{
		Name: "delete_trend_account", Summary: "从行业趋势追踪的公众号名单里删一个公众号", Kind: ops.Write,
		Permission: perm.SettingsManage, AI: ops.AIDraft, RiskTier: ops.TierStandard, Handle: deleteAccount,
	})
	ops.Register(r, ops.Operation[TrendSnapshotInput, TrendSnapshot]{
		Name: "get_trend_snapshot", Summary: "查看最近一周各关键词的行业热度快照（对照上一周）和本周收到的公众号文章；内容是外部来源的参考数据", Kind: ops.Read,
		Permission: perm.ReportView, AI: ops.AIDirect, Deferred: true, Handle: getSnapshot,
	})
	ops.Register(r, ops.Operation[TrendSeriesInput, TrendSeries]{
		Name: "get_trend_series", Summary: "查看各关键词近几周的行业热度趋势", Kind: ops.Read,
		Permission: perm.ReportView, AI: ops.AIDirect, Deferred: true, Handle: getSeries,
	})
	ops.Register(r, ops.Operation[TrendOverviewInput, TrendOverview]{
		Name: "get_trend_overview", Summary: "查看行业趋势功能是否开启、各来源的状态、本月调用量和最近一期周简报", Kind: ops.Read,
		Permission: perm.ReportView, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, _ *TrendOverviewInput) (*TrendOverview, error) {
			return getOverview(ctx, env, svc)
		},
	})
}

func keywordList(rows []dbgen.TrendKeyword) *KeywordList {
	out := &KeywordList{Items: make([]KeywordItem, 0, len(rows)), Limit: MaxKeywords}
	for _, row := range rows {
		out.Items = append(out.Items, KeywordItem{ID: row.ID, Keyword: row.Keyword})
	}
	return out
}

func accountList(rows []dbgen.TrendAccount) *AccountList {
	out := &AccountList{Items: make([]AccountItem, 0, len(rows)), Limit: MaxAccounts}
	for _, row := range rows {
		out.Items = append(out.Items, AccountItem{ID: row.ID, Name: row.Name})
	}
	return out
}

func listKeywords(ctx context.Context, env ops.Env, _ *TrendListInput) (*KeywordList, error) {
	rows, err := env.Q.ListTrendKeywords(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	return keywordList(rows), nil
}

func listAccounts(ctx context.Context, env ops.Env, _ *TrendListInput) (*AccountList, error) {
	rows, err := env.Q.ListTrendAccounts(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	return accountList(rows), nil
}

// cleanNames 去空白、去空、去重（保留先后），每个名字不超过 max 字。
func cleanNames(in []string, max int, what string) ([]string, error) {
	var out []string
	for _, raw := range in {
		name := strings.Join(strings.Fields(raw), " ")
		if name == "" {
			return nil, ops.Rule(what + "不能为空")
		}
		if utf8.RuneCountInString(name) > max {
			return nil, ops.Rule(fmt.Sprintf("%s不能超过 %d 字", what, max))
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

func addKeywords(ctx context.Context, env ops.Env, in *AddKeywordsInput) (*KeywordList, error) {
	names, err := cleanNames(in.Keywords, 20, "关键词")
	if err != nil {
		return nil, err
	}
	// 名单维护按门店排队，上限检查才不会被并发的新增绕过。
	if err := env.Q.LockTrendList(ctx, dbgen.LockTrendListParams{StoreID: env.Caller.StoreID, List: "keywords"}); err != nil {
		return nil, err
	}
	for _, name := range names {
		count, err := env.Q.CountTrendKeywords(ctx, env.Caller.StoreID)
		if err != nil {
			return nil, err
		}
		row, err := env.Q.InsertTrendKeyword(ctx, dbgen.InsertTrendKeywordParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, Keyword: name, CreatedAt: db.Timestamptz(env.Now)})
		if errors.Is(err, pgx.ErrNoRows) {
			continue // 已在名单里
		}
		if err != nil {
			return nil, err
		}
		if count >= MaxKeywords {
			return nil, ops.Rule("关键词名单最多 20 个，先删掉不用的再加")
		}
		if err := audit.Record(ctx, env, "add_trend_keyword", audit.TrendKeywordTarget(row.ID), nil, KeywordItem{ID: row.ID, Keyword: row.Keyword}); err != nil {
			return nil, err
		}
	}
	return listKeywords(ctx, env, nil)
}

func deleteKeyword(ctx context.Context, env ops.Env, in *DeleteKeywordInput) (*KeywordList, error) {
	row, err := env.Q.DeleteTrendKeyword(ctx, dbgen.DeleteTrendKeywordParams{StoreID: env.Caller.StoreID, ID: in.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := audit.Record(ctx, env, "delete_trend_keyword", audit.TrendKeywordTarget(row.ID), KeywordItem{ID: row.ID, Keyword: row.Keyword}, nil); err != nil {
		return nil, err
	}
	return listKeywords(ctx, env, nil)
}

func addAccounts(ctx context.Context, env ops.Env, in *AddAccountsInput) (*AccountList, error) {
	names, err := cleanNames(in.Names, 40, "公众号名字")
	if err != nil {
		return nil, err
	}
	if err := env.Q.LockTrendList(ctx, dbgen.LockTrendListParams{StoreID: env.Caller.StoreID, List: "accounts"}); err != nil {
		return nil, err
	}
	for _, name := range names {
		count, err := env.Q.CountTrendAccounts(ctx, env.Caller.StoreID)
		if err != nil {
			return nil, err
		}
		row, err := env.Q.InsertTrendAccount(ctx, dbgen.InsertTrendAccountParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, Name: name, CreatedAt: db.Timestamptz(env.Now)})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if count >= MaxAccounts {
			return nil, ops.Rule("公众号名单最多 20 个，先删掉不用的再加")
		}
		if err := audit.Record(ctx, env, "add_trend_account", audit.TrendAccountTarget(row.ID), nil, AccountItem{ID: row.ID, Name: row.Name}); err != nil {
			return nil, err
		}
	}
	return listAccounts(ctx, env, nil)
}

func deleteAccount(ctx context.Context, env ops.Env, in *DeleteAccountInput) (*AccountList, error) {
	row, err := env.Q.DeleteTrendAccount(ctx, dbgen.DeleteTrendAccountParams{StoreID: env.Caller.StoreID, ID: in.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := audit.Record(ctx, env, "delete_trend_account", audit.TrendAccountTarget(row.ID), AccountItem{ID: row.ID, Name: row.Name}, nil); err != nil {
		return nil, err
	}
	return listAccounts(ctx, env, nil)
}

// weekView 把一行快照转成视图。
func weekView(row dbgen.TrendSnapshot) (TrendWeek, error) {
	week := TrendWeek{
		WeekStart: DateString(row.WeekStart.Time), SampleCount: int(row.SampleCount), InteractionTotal: row.InteractionTotal,
		InteractionMedian: row.InteractionMedian, HotCount: int(row.HotCount), Index: row.PlatformIndex, Top: []TopPost{},
	}
	if err := json.Unmarshal(row.Top, &week.Top); err != nil {
		return TrendWeek{}, fmt.Errorf("trends: snapshot %s top: %w", row.ID, err)
	}
	if week.Top == nil {
		week.Top = []TopPost{}
	}
	return week, nil
}

// Judge 按这一周和上一周的互动中位数给涨跌信号。没有上一周的快照返回 new，样本太少返回 insufficient，都不给涨跌百分比。
// 只看中位数、不看合计：一条爆款能把合计拉高，却动不了中位数。
func Judge(this TrendWeek, previous *TrendWeek) (signal string, percent *int) {
	switch {
	case previous == nil:
		return SignalNew, nil
	case this.SampleCount < MinSample || previous.SampleCount < MinSample:
		return SignalInsufficient, nil
	case previous.InteractionMedian == 0:
		if this.InteractionMedian > 0 {
			return SignalRising, nil
		}
		return SignalFlat, nil
	}
	change := int((this.InteractionMedian - previous.InteractionMedian) * 100 / previous.InteractionMedian)
	switch {
	case change >= RiseFallPercent:
		return SignalRising, &change
	case change <= -RiseFallPercent:
		return SignalFalling, &change
	default:
		return SignalFlat, &change
	}
}

func topShare(week TrendWeek) int {
	if week.InteractionTotal <= 0 || len(week.Top) == 0 {
		return 0
	}
	return int(week.Top[0].Interaction * 100 / week.InteractionTotal)
}

func getSnapshot(ctx context.Context, env ops.Env, _ *TrendSnapshotInput) (*TrendSnapshot, error) {
	storeID := env.Caller.StoreID
	out := &TrendSnapshot{Keywords: []KeywordTrend{}, Articles: []TrendArticle{}}
	latest, err := env.Q.LatestTrendSnapshotWeek(ctx, storeID)
	if err != nil {
		return nil, err
	}
	week := latest.Time
	if !latest.Valid {
		// 没有任何关键词快照时，公众号文章可能已有（只配了公众号）：按最近一个采集周取。
		week, _ = CollectionWeek(env.Now)
	} else {
		out.WeekStart = DateString(week)
	}
	rows, err := env.Q.ListTrendSnapshotsSince(ctx, dbgen.ListTrendSnapshotsSinceParams{StoreID: storeID, FromWeek: db.Date(PreviousWeek(week))})
	if err != nil {
		return nil, err
	}
	type key struct{ keyword, platform string }
	thisWeek := map[key]dbgen.TrendSnapshot{}
	prevWeek := map[key]dbgen.TrendSnapshot{}
	for _, row := range rows {
		k := key{row.Keyword, row.Platform}
		switch {
		case row.WeekStart.Time.Equal(week):
			thisWeek[k] = row
		case row.WeekStart.Time.Equal(PreviousWeek(week)):
			prevWeek[k] = row
		}
	}
	for k, row := range thisWeek {
		this, err := weekView(row)
		if err != nil {
			return nil, err
		}
		item := KeywordTrend{Keyword: k.keyword, Platform: Platform(k.platform), This: this}
		if prev, ok := prevWeek[k]; ok {
			view, err := weekView(prev)
			if err != nil {
				return nil, err
			}
			item.Previous = &view
		}
		item.Signal, item.MedianChangePercent = Judge(item.This, item.Previous)
		item.TopSharePercent = topShare(item.This)
		out.Keywords = append(out.Keywords, item)
	}
	slices.SortFunc(out.Keywords, func(a, b KeywordTrend) int {
		switch {
		case a.MedianChangePercent != nil && b.MedianChangePercent == nil:
			return -1
		case a.MedianChangePercent == nil && b.MedianChangePercent != nil:
			return 1
		case a.MedianChangePercent != nil && *a.MedianChangePercent != *b.MedianChangePercent:
			return *b.MedianChangePercent - *a.MedianChangePercent
		}
		if c := strings.Compare(a.Keyword, b.Keyword); c != 0 {
			return c
		}
		return strings.Compare(string(a.Platform), string(b.Platform))
	})
	articles, err := env.Q.ListTrendArticles(ctx, dbgen.ListTrendArticlesParams{StoreID: storeID, WeekStart: db.Date(week)})
	if err != nil {
		return nil, err
	}
	for _, a := range articles {
		out.Articles = append(out.Articles, TrendArticle{Account: a.Account, Title: a.Title, Summary: a.Summary, URL: a.Url, PublishedAt: a.PublishedAt.Time})
	}
	return out, nil
}

func getSeries(ctx context.Context, env ops.Env, in *TrendSeriesInput) (*TrendSeries, error) {
	weeks := in.Weeks
	if weeks <= 0 {
		weeks = 8
	}
	out := &TrendSeries{Keywords: []KeywordSeries{}}
	latest, err := env.Q.LatestTrendSnapshotWeek(ctx, env.Caller.StoreID)
	if err != nil || !latest.Valid {
		return out, err
	}
	rows, err := env.Q.ListTrendSnapshotsSince(ctx, dbgen.ListTrendSnapshotsSinceParams{StoreID: env.Caller.StoreID, FromWeek: db.Date(latest.Time.AddDate(0, 0, -7*(weeks-1)))})
	if err != nil {
		return nil, err
	}
	// 行已按词、平台、周排好序。
	for _, row := range rows {
		if len(out.Keywords) == 0 || out.Keywords[len(out.Keywords)-1].Keyword != row.Keyword {
			out.Keywords = append(out.Keywords, KeywordSeries{Keyword: row.Keyword, Platforms: []SeriesPlatform{}})
		}
		kw := &out.Keywords[len(out.Keywords)-1]
		if len(kw.Platforms) == 0 || string(kw.Platforms[len(kw.Platforms)-1].Platform) != row.Platform {
			kw.Platforms = append(kw.Platforms, SeriesPlatform{Platform: Platform(row.Platform), Weeks: []TrendWeek{}})
		}
		p := &kw.Platforms[len(kw.Platforms)-1]
		view, err := weekView(row)
		if err != nil {
			return nil, err
		}
		p.Weeks = append(p.Weeks, view)
	}
	return out, nil
}

func getOverview(ctx context.Context, env ops.Env, svc *Service) (*TrendOverview, error) {
	storeID := env.Caller.StoreID
	out := &TrendOverview{Enabled: svc.Enabled(), Sources: []TrendSourceStatus{}, MonthlyLimit: svc.Limit()}
	from, to := MonthRange(env.Now)
	counts, err := env.Q.TrendCallFailures(ctx, dbgen.TrendCallFailuresParams{StoreID: storeID, Since: db.Timestamptz(from), Until: db.Timestamptz(to)})
	if err != nil {
		return nil, err
	}
	out.MonthCalls = int(counts.Calls)
	out.Capped = out.Enabled && out.MonthCalls >= out.MonthlyLimit
	statuses, err := env.Q.TrendPlatformStatus(ctx, dbgen.TrendPlatformStatusParams{StoreID: storeID, Since: db.Timestamptz(env.Now.AddDate(0, 0, -7))})
	if err != nil {
		return nil, err
	}
	byPlatform := map[string]dbgen.TrendPlatformStatusRow{}
	for _, s := range statuses {
		byPlatform[s.Platform] = s
	}
	configured := svc.Platforms()
	for _, platform := range []Platform{Xiaohongshu, Douyin, Wechat} {
		item := TrendSourceStatus{Platform: platform, Label: platform.Label(), Status: "disabled"}
		if slices.Contains(configured, platform) {
			item.Status = "ok"
			if s, ok := byPlatform[string(platform)]; ok {
				at := s.CalledAt.Time
				item.LastCalledAt = &at
				item.RecentErrors = int(s.RecentErrors)
				if s.Outcome == OutcomeLoginExpired {
					item.Status = "login_expired"
				}
			}
		}
		out.Sources = append(out.Sources, item)
	}
	brief, err := env.Q.LatestTrendBrief(ctx, storeID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, err
	default:
		out.Brief = &TrendBrief{WeekStart: DateString(brief.WeekStart.Time), Body: brief.Body, CreatedAt: brief.CreatedAt.Time}
	}
	return out, nil
}
