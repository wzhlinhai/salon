-- name: UsageDraftOutcomes :many
-- 草稿结果按操作分组：起草营业日落在范围内的草稿。pending 且已过期限的草稿（读路径懒过期，状态还没落库）算 expired。
SELECT operation,
       (count(*) FILTER (WHERE status = 'confirmed'))::bigint AS confirmed,
       (count(*) FILTER (WHERE status = 'confirmed_modified'))::bigint AS confirmed_modified,
       (count(*) FILTER (WHERE status = 'rejected'))::bigint AS rejected,
       (count(*) FILTER (WHERE status = 'expired' OR (status = 'pending' AND expires_at <= sqlc.arg(now)::timestamptz)))::bigint AS expired,
       (count(*) FILTER (WHERE status = 'pending' AND expires_at > sqlc.arg(now)::timestamptz))::bigint AS pending
FROM ai_drafts
WHERE store_id = sqlc.arg(store_id) AND business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
GROUP BY operation
ORDER BY operation;

-- name: UsageCheckoutDurationsByDay :many
-- 开单到结账的用时（秒）：已结账（paid）的非补录单，按结账营业日汇总中位数和 p90。
-- 补录单的开单时刻是补录那一刻，不是顾客到店时刻，不计；撤单的不计。
SELECT c.business_date AS day,
       count(*)::bigint AS orders,
       percentile_cont(0.5) WITHIN GROUP (ORDER BY GREATEST(0, extract(epoch FROM c.at - o.opened_at)))::float8 AS median_seconds,
       percentile_cont(0.9) WITHIN GROUP (ORDER BY GREATEST(0, extract(epoch FROM c.at - o.opened_at)))::float8 AS p90_seconds
FROM orders o
JOIN checkouts c ON c.tenant_id = o.tenant_id AND c.id = o.checkout_id
WHERE o.store_id = sqlc.arg(store_id) AND o.status = 'paid' AND NOT o.backfill
  AND c.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
GROUP BY c.business_date
ORDER BY c.business_date;

-- name: UsageCheckoutDurationsTotal :one
-- 同上口径，整个范围合在一起。
-- 没有单时中位数和 p90 返回 0，调用方按 orders = 0 当作没有数据。
SELECT count(*)::bigint AS orders,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY GREATEST(0, extract(epoch FROM c.at - o.opened_at))), 0)::float8 AS median_seconds,
       COALESCE(percentile_cont(0.9) WITHIN GROUP (ORDER BY GREATEST(0, extract(epoch FROM c.at - o.opened_at))), 0)::float8 AS p90_seconds
FROM orders o
JOIN checkouts c ON c.tenant_id = o.tenant_id AND c.id = o.checkout_id
WHERE o.store_id = sqlc.arg(store_id) AND o.status = 'paid' AND NOT o.backfill
  AND c.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date;

-- name: UsageChatTurns :one
-- 员工对话每次提问的延迟（毫秒）：运行业务时刻落在 [starts, ends) 内。延迟的中位数和 p90 只看成功的运行；
-- 失败的运行只计次数。没有可统计的运行时对应列返回 0，调用方按 ok_turns / first_reply_turns = 0 当作没有数据。
SELECT count(*)::bigint AS turns,
       (count(*) FILTER (WHERE NOT ok))::bigint AS failures,
       (count(*) FILTER (WHERE ok))::bigint AS ok_turns,
       (count(*) FILTER (WHERE ok AND first_reply_ms IS NOT NULL))::bigint AS first_reply_turns,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY first_reply_ms) FILTER (WHERE ok AND first_reply_ms IS NOT NULL), 0)::float8 AS first_reply_median_ms,
       COALESCE(percentile_cont(0.9) WITHIN GROUP (ORDER BY first_reply_ms) FILTER (WHERE ok AND first_reply_ms IS NOT NULL), 0)::float8 AS first_reply_p90_ms,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY total_ms) FILTER (WHERE ok), 0)::float8 AS total_median_ms,
       COALESCE(percentile_cont(0.9) WITHIN GROUP (ORDER BY total_ms) FILTER (WHERE ok), 0)::float8 AS total_p90_ms,
       COALESCE(sum(model_calls), 0)::bigint AS model_calls,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY model_calls) FILTER (WHERE ok), 0)::float8 AS model_calls_median
FROM ai_chat_turns
WHERE store_id = sqlc.arg(store_id) AND started_at >= sqlc.arg(starts) AND started_at < sqlc.arg(ends);

-- name: UsageModelCallsByKind :many
-- 范围内模型调用次数和 token 合计，按运行种类；口径同 AIUsageByDay：未知 token 的行计次数、不计 token，缓存命中只统计输入已知的行。
SELECT run_kind,
       count(*)::bigint AS calls,
       (count(*) FILTER (WHERE NOT ok))::bigint AS failures,
       COALESCE(sum(input_tokens), 0)::bigint AS input_tokens,
       COALESCE(sum(cached_input_tokens) FILTER (WHERE input_tokens IS NOT NULL), 0)::bigint AS cached_input_tokens,
       COALESCE(sum(output_tokens), 0)::bigint AS output_tokens
FROM ai_model_calls
WHERE store_id = sqlc.arg(store_id) AND called_at >= sqlc.arg(starts) AND called_at < sqlc.arg(ends)
GROUP BY run_kind
ORDER BY run_kind;
