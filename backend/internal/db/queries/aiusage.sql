-- name: InsertAIModelCall :exec
INSERT INTO ai_model_calls (tenant_id, store_id, called_at, model, run_kind, inbox_id, session_id,
                            input_tokens, cached_input_tokens, output_tokens, latency_ms, ok, error, subrun_id)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(called_at), sqlc.arg(model), sqlc.arg(run_kind),
        sqlc.narg(inbox_id), sqlc.narg(session_id), sqlc.narg(input_tokens), sqlc.narg(cached_input_tokens),
        sqlc.narg(output_tokens), sqlc.arg(latency_ms), sqlc.arg(ok), sqlc.narg(error), sqlc.narg(subrun_id));

-- name: AIUsageByDay :many
-- 每个营业日（起止时刻由调用方按营业日结束时间算好）按种类和模型分组的用量。
-- 未知 token 的行不进合计但进次数；缓存命中只统计输入已知的行，免得命中数大于输入数。
SELECT (sqlc.arg(days)::date[])[d.i]::date AS day, c.run_kind, c.model,
       count(*)::bigint AS calls,
       (count(*) FILTER (WHERE NOT c.ok))::bigint AS failures,
       count(c.input_tokens)::bigint AS input_known_calls,
       count(c.output_tokens)::bigint AS output_known_calls,
       COALESCE(sum(c.input_tokens), 0)::bigint AS input_tokens,
       COALESCE(sum(c.cached_input_tokens) FILTER (WHERE c.input_tokens IS NOT NULL), 0)::bigint AS cached_input_tokens,
       COALESCE(sum(c.output_tokens), 0)::bigint AS output_tokens
FROM generate_series(1, cardinality(sqlc.arg(days)::date[])) AS d(i)
JOIN ai_model_calls c ON c.store_id = sqlc.arg(store_id)
 AND c.called_at >= (sqlc.arg(starts)::timestamptz[])[d.i] AND c.called_at < (sqlc.arg(ends)::timestamptz[])[d.i]
GROUP BY d.i, c.run_kind, c.model
ORDER BY d.i, c.run_kind, c.model;

-- name: AIUsageBySessions :many
-- 一批运行（会话）各自按模型分组的用量，给运行记录显示每次运行的花费；口径同 AIUsageByDay。
-- 含子运行（delegate）、压缩的调用，它们记在父会话上；记忆提取不挂会话（session_id 为空），不计入，只在用量页的 memory 类别里。走 ai_model_calls_store_session 部分索引（store_id, session_id）。
SELECT session_id::uuid AS session_id, model,
       count(*)::bigint AS calls,
       (count(*) FILTER (WHERE NOT ok))::bigint AS failures,
       count(input_tokens)::bigint AS input_known_calls,
       count(output_tokens)::bigint AS output_known_calls,
       COALESCE(sum(input_tokens), 0)::bigint AS input_tokens,
       COALESCE(sum(cached_input_tokens) FILTER (WHERE input_tokens IS NOT NULL), 0)::bigint AS cached_input_tokens,
       COALESCE(sum(output_tokens), 0)::bigint AS output_tokens
FROM ai_model_calls
WHERE store_id = sqlc.arg(store_id) AND session_id = ANY(sqlc.arg(session_ids)::uuid[])
GROUP BY session_id, model
ORDER BY session_id, model;

-- name: AIUsageByModelBetween :many
-- 一个时间段内（左闭右开）本店按模型分组的 token 合计，给每日用量上限的缓存刷新用；口径同 AIUsageByDay：
-- 未知 token 的行不进合计，缓存命中只统计输入已知的行。走 (store_id, called_at) 索引。
SELECT model,
       COALESCE(sum(input_tokens), 0)::bigint AS input_tokens,
       COALESCE(sum(cached_input_tokens) FILTER (WHERE input_tokens IS NOT NULL), 0)::bigint AS cached_input_tokens,
       COALESCE(sum(output_tokens), 0)::bigint AS output_tokens
FROM ai_model_calls
WHERE store_id = sqlc.arg(store_id) AND called_at >= sqlc.arg(starts) AND called_at < sqlc.arg(ends)
GROUP BY model;

-- name: InsertAIChatTurn :exec
-- 员工对话一次运行的延迟（工单 #246）；只存标识、时间和数字。
INSERT INTO ai_chat_turns (tenant_id, store_id, conversation_id, started_at, first_reply_ms, total_ms, model_calls, ok)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(conversation_id), sqlc.arg(started_at),
        sqlc.narg(first_reply_ms), sqlc.arg(total_ms), sqlc.arg(model_calls), sqlc.arg(ok));
