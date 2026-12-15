-- AI 在线抽样评测查询（只追加、零隐私；按营业日与门店聚合）。

-- name: InsertAIOnlineEval :exec
INSERT INTO ai_online_evals (
  tenant_id, store_id, business_date, trace_id, source, sample_rate,
  step_count, tool_error_count, loop_detected, context_utilization_pct,
  faithfulness, answer_relevancy, judge_model, judge_status, created_at
) VALUES (
  sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(business_date),
  sqlc.arg(trace_id), sqlc.arg(source),
  sqlc.arg(sample_rate)::float8::numeric,
  sqlc.arg(step_count), sqlc.arg(tool_error_count), sqlc.arg(loop_detected),
  sqlc.arg(context_utilization_pct)::float8::numeric,
  sqlc.narg(faithfulness)::float8::numeric,
  sqlc.narg(answer_relevancy)::float8::numeric,
  sqlc.arg(judge_model), sqlc.arg(judge_status), sqlc.arg(created_at)
);

-- name: CountAIOnlineEvalsJudgedForDay :one
-- 统计门店在指定营业日已触发裁判模型调用的次数（含 ok 与 error，避免失败请求突破每日预算上限）。
SELECT count(*)::bigint
FROM ai_online_evals
WHERE store_id = sqlc.arg(store_id)
  AND business_date = sqlc.arg(business_date)
  AND judge_status <> 'skipped';

-- name: AIOnlineEvalSummary :one
-- 按营业日闭区间汇总门店的在线抽样轮数、已裁判轮数、平均忠实度/相关性、循环率与上下文占用率。
SELECT count(*)::bigint AS sampled_turns,
       (count(*) FILTER (WHERE judge_status = 'ok'))::bigint AS judged_turns,
       (count(*) FILTER (WHERE loop_detected))::bigint AS loop_turns,
       COALESCE(AVG(faithfulness) FILTER (WHERE judge_status = 'ok' AND faithfulness IS NOT NULL), 0)::float8 AS avg_faithfulness,
       COALESCE(AVG(answer_relevancy) FILTER (WHERE judge_status = 'ok' AND answer_relevancy IS NOT NULL), 0)::float8 AS avg_relevancy,
       COALESCE(AVG(context_utilization_pct), 0)::float8 AS avg_context_utilization_pct,
       COALESCE(AVG(step_count), 0)::float8 AS avg_step_count,
       COALESCE(SUM(tool_error_count), 0)::bigint AS total_tool_errors
FROM ai_online_evals
WHERE store_id = sqlc.arg(store_id)
  AND business_date >= sqlc.arg(date_from)
  AND business_date <= sqlc.arg(date_to);

-- name: AIOnlineEvalDailyTrend :many
-- 按营业日升序汇总在线抽样质量与上下文占用的每日趋势。
SELECT business_date,
       count(*)::bigint AS sampled_turns,
       (count(*) FILTER (WHERE judge_status = 'ok'))::bigint AS judged_turns,
       (count(*) FILTER (WHERE loop_detected))::bigint AS loop_turns,
       COALESCE(AVG(faithfulness) FILTER (WHERE judge_status = 'ok' AND faithfulness IS NOT NULL), 0)::float8 AS avg_faithfulness,
       COALESCE(AVG(answer_relevancy) FILTER (WHERE judge_status = 'ok' AND answer_relevancy IS NOT NULL), 0)::float8 AS avg_relevancy,
       COALESCE(AVG(context_utilization_pct), 0)::float8 AS avg_context_utilization_pct
FROM ai_online_evals
WHERE store_id = sqlc.arg(store_id)
  AND business_date >= sqlc.arg(date_from)
  AND business_date <= sqlc.arg(date_to)
GROUP BY business_date
ORDER BY business_date ASC;
