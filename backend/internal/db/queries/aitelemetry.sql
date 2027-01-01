-- AI 工具调用遥测查询（只追加写入 + 索引聚合，不含任何个人隐私字段）。

-- name: InsertAIToolCall :exec
INSERT INTO ai_tool_calls (
  tenant_id, store_id, called_at, run_kind, conversation_id, session_id,
  tool_name, channel, ok, error_kind, latency_ms, outcome
) VALUES (
  sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(called_at), sqlc.arg(run_kind),
  sqlc.narg(conversation_id), sqlc.narg(session_id),
  sqlc.arg(tool_name), sqlc.arg(channel), sqlc.arg(ok), sqlc.arg(error_kind),
  sqlc.arg(latency_ms), sqlc.arg(outcome)
);

-- name: AIToolCallSummaryByTool :many
-- 时间段内（左闭右开）按工具分组的调用次数、成功/各类错误计数和 p50/p95 耗时（毫秒）。
SELECT tool_name::text AS tool_name,
       count(*)::bigint AS calls,
       (count(*) FILTER (WHERE ok))::bigint AS ok_calls,
       (count(*) FILTER (WHERE NOT ok))::bigint AS error_calls,
       (count(*) FILTER (WHERE error_kind = 'rule'))::bigint AS rule_errors,
       (count(*) FILTER (WHERE error_kind = 'validation'))::bigint AS validation_errors,
       (count(*) FILTER (WHERE error_kind = 'permission'))::bigint AS permission_errors,
       (count(*) FILTER (WHERE error_kind = 'timeout'))::bigint AS timeout_errors,
       (count(*) FILTER (WHERE error_kind = 'internal'))::bigint AS internal_errors,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY latency_ms), 0)::float8 AS p50_latency_ms,
       COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms), 0)::float8 AS p95_latency_ms
FROM ai_tool_calls
WHERE store_id = sqlc.arg(store_id)
  AND called_at >= sqlc.arg(since)::timestamptz
  AND called_at < sqlc.arg(until)::timestamptz
GROUP BY tool_name
ORDER BY calls DESC, tool_name ASC;

-- name: AISlotfillOutcomeSummary :many
-- 时间段内（左闭右开）填槽位工具按结果分类的次数，用于计算一次命中率与点选分流率。AI 健康指标和填槽命中率告警共用这一口径：
-- 只数 AI 自己调的 fill_*，不数员工在点选卡片上点完之后的 submit_fill（算进去命中率会偏高）。
SELECT tool_name::text AS tool_name,
       count(*)::bigint AS calls,
       (count(*) FILTER (WHERE outcome = 'direct'))::bigint AS direct_count,
       (count(*) FILTER (WHERE outcome = 'draft'))::bigint AS draft_count,
       (count(*) FILTER (WHERE outcome = 'choice'))::bigint AS choice_count,
       (count(*) FILTER (WHERE outcome = 'missing'))::bigint AS missing_count,
       (count(*) FILTER (WHERE outcome = 'conflict'))::bigint AS conflict_count,
       (count(*) FILTER (WHERE outcome = 'error'))::bigint AS error_count
FROM ai_tool_calls
WHERE store_id = sqlc.arg(store_id)
  AND called_at >= sqlc.arg(since)::timestamptz
  AND called_at < sqlc.arg(until)::timestamptz
  AND tool_name LIKE 'fill_%'
GROUP BY tool_name
ORDER BY tool_name ASC;

-- name: AIToolCallOverview :one
-- 时间段内（左闭右开）本店全部工具调用的总体成功、结果分布与 p50/p95 耗时（毫秒）。
SELECT count(*)::bigint AS total_calls,
       (count(*) FILTER (WHERE ok))::bigint AS ok_calls,
       (count(*) FILTER (WHERE NOT ok))::bigint AS error_calls,
       (count(*) FILTER (WHERE outcome = 'read'))::bigint AS read_calls,
       (count(*) FILTER (WHERE outcome = 'direct'))::bigint AS direct_calls,
       (count(*) FILTER (WHERE outcome = 'draft'))::bigint AS draft_calls,
       (count(*) FILTER (WHERE outcome = 'choice'))::bigint AS choice_calls,
       (count(*) FILTER (WHERE outcome = 'missing'))::bigint AS missing_calls,
       (count(*) FILTER (WHERE outcome = 'conflict'))::bigint AS conflict_calls,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY latency_ms), 0)::float8 AS p50_latency_ms,
       COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms), 0)::float8 AS p95_latency_ms
FROM ai_tool_calls
WHERE store_id = sqlc.arg(store_id)
  AND called_at >= sqlc.arg(since)::timestamptz
  AND called_at < sqlc.arg(until)::timestamptz;
