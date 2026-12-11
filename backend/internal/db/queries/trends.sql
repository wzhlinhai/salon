-- 美发热点追踪（工单 #641）。所有查询按门店取；后台采集和门店 AI 的读取都在租户事务里，行级隔离兜底。

-- name: LockTrendList :exec
-- 同一门店的名单维护排队，上限检查才不会被并发的新增绕过：事务结束时释放。
SELECT pg_advisory_xact_lock(hashtextextended(CAST(sqlc.arg(store_id)::uuid AS text) || '/trend_list/' || sqlc.arg(list)::text, 0));

-- name: ListTrendKeywords :many
SELECT * FROM trend_keywords WHERE store_id = sqlc.arg(store_id) ORDER BY created_at, id;

-- name: CountTrendKeywords :one
SELECT count(*)::bigint FROM trend_keywords WHERE store_id = sqlc.arg(store_id);

-- name: InsertTrendKeyword :one
INSERT INTO trend_keywords (tenant_id, store_id, keyword, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(keyword), sqlc.arg(created_at))
ON CONFLICT (store_id, keyword) DO NOTHING
RETURNING *;

-- name: DeleteTrendKeyword :one
DELETE FROM trend_keywords WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id) RETURNING *;

-- name: ListTrendAccounts :many
SELECT * FROM trend_accounts WHERE store_id = sqlc.arg(store_id) ORDER BY created_at, id;

-- name: CountTrendAccounts :one
SELECT count(*)::bigint FROM trend_accounts WHERE store_id = sqlc.arg(store_id);

-- name: InsertTrendAccount :one
INSERT INTO trend_accounts (tenant_id, store_id, name, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(name), sqlc.arg(created_at))
ON CONFLICT (store_id, name) DO NOTHING
RETURNING *;

-- name: DeleteTrendAccount :one
DELETE FROM trend_accounts WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id) RETURNING *;

-- name: ClaimTrendCollection :execrows
-- 占本周的采集：没有占位就新占；有占位但还没采完、且占位已早于 stale_before（上一轮没能收尾）就重新接手；其余返回 0 行。
INSERT INTO trend_collections (tenant_id, store_id, week_start, started_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(week_start), sqlc.arg(started_at))
ON CONFLICT (store_id, week_start) DO UPDATE SET started_at = EXCLUDED.started_at
WHERE trend_collections.finished_at IS NULL AND trend_collections.started_at < sqlc.arg(stale_before)::timestamptz;

-- name: FinishTrendCollection :exec
UPDATE trend_collections SET finished_at = sqlc.arg(finished_at)
WHERE store_id = sqlc.arg(store_id) AND week_start = sqlc.arg(week_start) AND finished_at IS NULL;

-- name: ListTrendCallsSince :many
-- since 起已向来源发过的调用（平台、目标、结果），按时间先后：接手一轮没采完的采集时，已调过的词不再调。
SELECT platform, target, outcome FROM trend_calls
WHERE store_id = sqlc.arg(store_id) AND called_at >= sqlc.arg(since)::timestamptz
ORDER BY called_at, id;

-- name: InsertTrendCall :exec
INSERT INTO trend_calls (tenant_id, store_id, platform, kind, target, outcome, called_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(platform), sqlc.arg(kind), sqlc.arg(target), sqlc.arg(outcome), sqlc.arg(called_at));

-- name: CountTrendCalls :one
-- [from_at, to_at) 内的调用次数，不分结果：失败的调用也占额度（防刷号看的是发了多少请求）。
SELECT count(*)::bigint FROM trend_calls
WHERE store_id = sqlc.arg(store_id) AND called_at >= sqlc.arg(from_at)::timestamptz AND called_at < sqlc.arg(to_at)::timestamptz;

-- name: TrendPlatformStatus :many
-- 每个平台最近一次调用的结果和时间，以及 [since, 现在) 内的其他错误次数。
SELECT DISTINCT ON (platform) platform, outcome, called_at,
  (SELECT count(*) FROM trend_calls e WHERE e.store_id = c.store_id AND e.platform = c.platform AND e.outcome = 'error' AND e.called_at >= sqlc.arg(since)::timestamptz)::bigint AS recent_errors
FROM trend_calls c
WHERE c.store_id = sqlc.arg(store_id)
ORDER BY platform, called_at DESC, id DESC;

-- name: TrendCallFailures :one
-- [since, until) 内的调用总数、其他错误次数。
SELECT count(*)::bigint AS calls, count(*) FILTER (WHERE outcome = 'error')::bigint AS errors
FROM trend_calls
WHERE store_id = sqlc.arg(store_id) AND called_at >= sqlc.arg(since)::timestamptz AND called_at < sqlc.arg(until)::timestamptz;

-- name: TrendLoginExpiredPlatforms :many
-- 最近一次调用是「要重新登录」的平台。
SELECT platform FROM (
  SELECT DISTINCT ON (platform) platform, outcome FROM trend_calls
  WHERE store_id = sqlc.arg(store_id) ORDER BY platform, called_at DESC, id DESC
) last WHERE outcome = 'login_expired' ORDER BY platform;

-- name: InsertTrendSnapshot :execrows
INSERT INTO trend_snapshots (tenant_id, store_id, platform, keyword, week_start, sample_count, interaction_total, interaction_median, hot_count, platform_index, top, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(platform), sqlc.arg(keyword), sqlc.arg(week_start), sqlc.arg(sample_count), sqlc.arg(interaction_total), sqlc.arg(interaction_median), sqlc.arg(hot_count), sqlc.arg(platform_index), sqlc.arg(top), sqlc.arg(created_at))
ON CONFLICT (store_id, platform, keyword, week_start) DO NOTHING;

-- name: ListTrendSnapshotsSince :many
-- 从 from_week 起（含）的快照，按词、平台、周排；一次取够近几周，不按词一条条查。
SELECT * FROM trend_snapshots
WHERE store_id = sqlc.arg(store_id) AND week_start >= sqlc.arg(from_week)::date
ORDER BY keyword, platform, week_start;

-- name: LatestTrendSnapshotWeek :one
SELECT max(week_start)::date AS week_start FROM trend_snapshots WHERE store_id = sqlc.arg(store_id);

-- name: HasTrendSnapshotsOn :one
SELECT EXISTS (SELECT 1 FROM trend_snapshots WHERE store_id = sqlc.arg(store_id) AND week_start = sqlc.arg(week_start)::date);

-- name: HasTrendArticlesOn :one
SELECT EXISTS (SELECT 1 FROM trend_articles WHERE store_id = sqlc.arg(store_id) AND week_start = sqlc.arg(week_start)::date);

-- name: InsertTrendArticle :execrows
-- 同一篇（article_key）每店只存一次。
INSERT INTO trend_articles (tenant_id, store_id, article_key, account, title, summary, url, published_at, week_start, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(article_key), sqlc.arg(account), sqlc.arg(title), sqlc.arg(summary), sqlc.arg(url), sqlc.arg(published_at), sqlc.arg(week_start), sqlc.arg(created_at))
ON CONFLICT (store_id, article_key) DO NOTHING;

-- name: ListTrendArticles :many
SELECT * FROM trend_articles WHERE store_id = sqlc.arg(store_id) AND week_start = sqlc.arg(week_start)
ORDER BY published_at DESC, id LIMIT 50;

-- name: InsertTrendBrief :execrows
INSERT INTO trend_briefs (tenant_id, store_id, week_start, body, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(week_start), sqlc.arg(body), sqlc.arg(created_at))
ON CONFLICT (store_id, week_start) DO NOTHING;

-- name: LatestTrendBrief :one
SELECT * FROM trend_briefs WHERE store_id = sqlc.arg(store_id) ORDER BY week_start DESC LIMIT 1;

-- name: HasTrendBrief :one
SELECT EXISTS (SELECT 1 FROM trend_briefs WHERE store_id = sqlc.arg(store_id) AND week_start = sqlc.arg(week_start));
