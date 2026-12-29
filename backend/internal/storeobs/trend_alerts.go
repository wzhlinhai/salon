package storeobs

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/trends"
)

// 行业趋势采集的告警指标（#641 接进 #638）：
//   - trend_login:<平台>：这个平台最近一次调用是「要重新登录」。登录失效不重试、采集会一直跳过它，必须有人重新扫码，所以一出现就提醒；
//   - trend_errors：近 7 天其他错误（不含登录失效）到 5 次。每周一轮采集一个词只调一次，几次错误说明来源服务本身有问题或词被拒；
//     单次错误只在页面状态里能看到，不提醒。
const (
	alertMetricTrendErrors = "trend_errors"
	alertTrendLoginPrefix  = "trend_login:"
	alertTrendErrorsWindow = 7 * 24 * time.Hour
	alertTrendErrorsMin    = 5
)

// trendAlertCounts 是趋势采集的指标数据。
type trendAlertCounts struct {
	loginExpired []string
	errors       int64
}

func readTrendAlertCounts(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (trendAlertCounts, error) {
	var c trendAlertCounts
	var err error
	if c.loginExpired, err = q.TrendLoginExpiredPlatforms(ctx, storeID); err != nil {
		return c, err
	}
	failures, err := q.TrendCallFailures(ctx, dbgen.TrendCallFailuresParams{StoreID: storeID, Since: db.Timestamptz(now.Add(-alertTrendErrorsWindow)), Until: db.Timestamptz(now.Add(time.Second))})
	if err != nil {
		return c, err
	}
	c.errors = failures.Errors
	return c, nil
}

func trendErrorsBreached(errors int64) bool { return errors >= alertTrendErrorsMin }

// trendBreaches 把趋势采集的指标判断成超阈值的指标；正文只有平台名和次数。
func trendBreaches(c trendAlertCounts) []alertBreach {
	var out []alertBreach
	for _, platform := range c.loginExpired {
		label := trends.Platform(platform).Label()
		out = append(out, alertBreach{alertTrendLoginPrefix + platform, fmt.Sprintf("行业趋势要重新登录：%s的登录失效了，采集已暂停这个来源；请重新扫码登录后恢复。", label)})
	}
	if trendErrorsBreached(c.errors) {
		out = append(out, alertBreach{alertMetricTrendErrors, fmt.Sprintf("行业趋势采集出错多：近 7 天有 %d 次来源调用出错（阈值 %d 次）。看「行业趋势」页里各来源的状态。", c.errors, alertTrendErrorsMin)})
	}
	return out
}
