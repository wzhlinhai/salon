-- 线上抽样评测用例（工单 #637）。抽样只读业务记录；存取只落 ai_eval_samples、ai_eval_sample_days。

-- name: ListSampleChatTraces :many
-- 一个营业日窗口内本店全部员工对话的调用过程（任何员工），带对话所属员工。
SELECT t.id, t.conversation_id, t.created_at, t.messages, c.staff_id
FROM ai_chat_traces t
JOIN ai_conversations c ON c.tenant_id = t.tenant_id AND c.store_id = t.store_id AND c.id = t.conversation_id
WHERE t.store_id = sqlc.arg(store_id)
  AND t.created_at >= sqlc.arg(from_at) AND t.created_at < sqlc.arg(to_at)
ORDER BY t.created_at, t.id;

-- name: ListSampleRunSessions :many
-- 窗口内本店任何收件箱更新过的运行会话（runs_ended 是窗口内结束的运行次数，调用方据此只取窗口内的尾部）；夜间整理和 AI 告警检查自己的运行不算（同 ListNightlyRunSessions）。
SELECT s.id, s.updated_at, s.messages,
  (SELECT count(*) FROM ai_run_ends r
   WHERE r.tenant_id = s.tenant_id AND r.store_id = s.store_id AND r.session_id = s.id
     AND r.ended_at >= sqlc.arg(from_at) AND r.ended_at < sqlc.arg(to_at))::int AS runs_ended
FROM ai_sessions s
WHERE s.store_id = sqlc.arg(store_id)
  AND s.updated_at >= sqlc.arg(from_at) AND s.updated_at < sqlc.arg(to_at)
  AND NOT EXISTS (
    SELECT 1 FROM ai_inbox_events e
    WHERE e.tenant_id = s.tenant_id AND e.store_id = s.store_id AND e.session_id = s.id
      AND e.kind = 'periodic_due' AND e.payload ->> 'periodic_key' IN ('memory_nightly', 'ai_alert_check')
  )
ORDER BY s.updated_at, s.id;

-- name: ListSampledSources :many
-- 候选来源里已经抽过的。
SELECT source_kind, source_id FROM ai_eval_samples
WHERE store_id = sqlc.arg(store_id) AND source_id = ANY(sqlc.arg(source_ids)::uuid[]);

-- name: CountEvalSamplesOn :one
SELECT count(*) FROM ai_eval_samples WHERE store_id = sqlc.arg(store_id) AND sampled_on = sqlc.arg(sampled_on);

-- name: InsertEvalSample :execrows
INSERT INTO ai_eval_samples (tenant_id, store_id, source_kind, source_id, signal, sampled_on, question, role, actual_calls, actual_answer, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(source_kind), sqlc.arg(source_id), sqlc.arg(signal), sqlc.arg(sampled_on),
        sqlc.arg(question), sqlc.narg(role), sqlc.arg(actual_calls), sqlc.arg(actual_answer), sqlc.arg(created_at))
ON CONFLICT (store_id, source_kind, source_id) DO NOTHING;

-- name: ListEvalSampleDays :many
SELECT day FROM ai_eval_sample_days WHERE store_id = sqlc.arg(store_id) AND day >= sqlc.arg(since);

-- name: InsertEvalSampleDay :exec
INSERT INTO ai_eval_sample_days (tenant_id, store_id, day) VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(day))
ON CONFLICT (store_id, day) DO NOTHING;

-- name: ListEvalSamples :many
-- 命令行导出：一个门店某状态的待审用例（status 为空是全部），按抽样日期和编号。
SELECT * FROM ai_eval_samples
WHERE store_id = sqlc.arg(store_id) AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status))
ORDER BY sampled_on, id;

-- name: GetEvalSamples :many
SELECT * FROM ai_eval_samples WHERE store_id = sqlc.arg(store_id) AND id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY sampled_on, id;

-- name: ReviewEvalSample :execrows
-- 回写审核结果：已入库的不能再改。
UPDATE ai_eval_samples
SET role = sqlc.narg(role), review_question = sqlc.narg(review_question), expected_calls = sqlc.arg(expected_calls),
    expected_answer = sqlc.arg(expected_answer), answer_contains = sqlc.arg(answer_contains), reason = sqlc.narg(reason),
    status = sqlc.arg(status), review_note = sqlc.arg(review_note), owner_check = sqlc.narg(owner_check), reviewed_at = sqlc.arg(reviewed_at)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id) AND status <> 'ingested';

-- name: MarkEvalSampleIngested :execrows
UPDATE ai_eval_samples SET status = 'ingested', ingested_case_id = sqlc.arg(case_id), reviewed_at = sqlc.arg(at)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id) AND status = 'pending';

-- name: CountEvalSamplesBy :many
SELECT COALESCE(reason, '') AS reason, status, COALESCE(owner_check, '') AS owner_check, count(*) AS n
FROM ai_eval_samples WHERE store_id = sqlc.arg(store_id)
GROUP BY 1, 2, 3 ORDER BY 1, 2, 3;

-- name: LockEvalSampleDay :exec
-- 同一门店同一营业日的抽样串行：数每日条数和插入在同一个事务里，两路同时抽也不会超上限。
SELECT pg_advisory_xact_lock(hashtextextended('ai_eval_samples:' || sqlc.arg(store_id)::uuid::text || ':' || sqlc.arg(day)::date::text, 0));
