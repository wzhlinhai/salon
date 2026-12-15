-- AI 关键指标告警（工单 #638）：下面都是只读的聚合查询，按门店算；告警状态是唯一会写的表。

-- name: ListAlertStates :many
SELECT * FROM ai_alert_states WHERE store_id = sqlc.arg(store_id) ORDER BY metric;

-- name: InsertAlertState :exec
INSERT INTO ai_alert_states (tenant_id, store_id, metric, active, episode, changed_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(metric), true, 1, sqlc.arg(changed_at));

-- name: SetAlertState :exec
UPDATE ai_alert_states SET active = sqlc.arg(active), episode = sqlc.arg(episode), changed_at = sqlc.arg(changed_at)
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id);

-- name: AlertToolCalls :many
-- 时间段内每个工具被调用的次数和其中失败的次数，直接走 ai_tool_calls 复合索引聚合，不再扫描 JSONB 历史。
SELECT tool_name::text AS tool,
       count(*)::bigint AS calls,
       (count(*) FILTER (WHERE NOT ok))::bigint AS failures
FROM ai_tool_calls
WHERE store_id = sqlc.arg(store_id)
  AND called_at >= sqlc.arg(since)::timestamptz
  AND called_at < sqlc.arg(until)::timestamptz
GROUP BY tool_name
ORDER BY tool_name;

-- name: AlertFailedEvents :one
-- 创建在 since 之后、现在是 failed 的收件箱事件个数；告警检查自己的事件（periodic_key = 'ai_alert_check'）不算，免得检查失败又被它自己报。
SELECT count(*)::bigint FROM ai_inbox_events
WHERE store_id = sqlc.arg(store_id) AND status = 'failed' AND created_at >= sqlc.arg(since)::timestamptz
  AND NOT (kind = 'periodic_due' AND payload ->> 'periodic_key' = 'ai_alert_check');

-- name: AlertRetryingEvents :one
-- 已经尝试过至少 min_attempts 次、还在排队等重试的事件个数。
SELECT count(*)::bigint FROM ai_inbox_events
WHERE store_id = sqlc.arg(store_id) AND status = 'pending' AND attempts >= sqlc.arg(min_attempts)::int;

-- name: AlertDraftCounts :one
-- 时间段内起草的草稿数和被人拒绝的草稿数；AI 自己撤回的（reject_by_ai）两个都不算。
SELECT count(*) FILTER (WHERE NOT reject_by_ai)::bigint AS drafted,
       count(*) FILTER (WHERE status = 'rejected' AND NOT reject_by_ai)::bigint AS rejected
FROM ai_drafts
WHERE store_id = sqlc.arg(store_id) AND created_at >= sqlc.arg(since)::timestamptz AND created_at < sqlc.arg(until)::timestamptz;

-- name: AlertChatLatency :one
-- 员工对话成功回答的总耗时中位数：[recent_from, until) 是近期，[base_from, recent_from) 是对照；各自的回答数一起返回。
SELECT count(*) FILTER (WHERE started_at >= sqlc.arg(recent_from)::timestamptz)::bigint AS recent_turns,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY total_ms) FILTER (WHERE started_at >= sqlc.arg(recent_from)::timestamptz), 0)::float8 AS recent_median_ms,
       count(*) FILTER (WHERE started_at < sqlc.arg(recent_from)::timestamptz)::bigint AS base_turns,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY total_ms) FILTER (WHERE started_at < sqlc.arg(recent_from)::timestamptz), 0)::float8 AS base_median_ms
FROM ai_chat_turns
WHERE store_id = sqlc.arg(store_id) AND ok AND started_at >= sqlc.arg(base_from)::timestamptz AND started_at < sqlc.arg(until)::timestamptz;

-- name: AlertMemoryNightlyBehind :one
-- 夜间整理连续 min_skips 晚以上没整理完的收件箱数（工单 #646、#635）：只数门店收件箱和仍在职、仍属本店的员工收件箱，
-- 离职或调走的员工收件箱夜间定时器已撤掉、晚数不会再清零，不能一直算告警。
SELECT count(*)::bigint FROM ai_inboxes i
LEFT JOIN staff s ON s.tenant_id = i.tenant_id AND s.id = i.staff_id
WHERE i.store_id = sqlc.arg(store_id) AND i.memory_nightly_skips >= sqlc.arg(min_skips)::int
  AND (i.staff_id IS NULL OR (s.active AND s.store_id = i.store_id));

-- name: AlertOnlineQuality :one
-- 滚动 7 个营业日内的在线抽样质量汇总，用于检测忠实度下降、相关性下降与循环飙升。
SELECT count(*)::bigint AS sampled_turns,
       (count(*) FILTER (WHERE judge_status = 'ok'))::bigint AS judged_turns,
       (count(*) FILTER (WHERE loop_detected))::bigint AS loop_turns,
       COALESCE(AVG(faithfulness) FILTER (WHERE judge_status = 'ok' AND faithfulness IS NOT NULL), 0)::float8 AS avg_faithfulness,
       COALESCE(AVG(answer_relevancy) FILTER (WHERE judge_status = 'ok' AND answer_relevancy IS NOT NULL), 0)::float8 AS avg_relevancy
FROM ai_online_evals
WHERE store_id = sqlc.arg(store_id)
  AND business_date >= sqlc.arg(date_from)
  AND business_date <= sqlc.arg(date_to);
