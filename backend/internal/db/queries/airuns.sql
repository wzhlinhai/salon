-- name: ListAIRunSessions :many
-- 一个收件箱里的运行（会话），员工对话的会话不算；按更新时间倒序，游标是上一页最后一条的 (updated_at, id)。
SELECT id, subject_kind, subject_id, status, waiting_for, end_reason, messages, created_at, updated_at
FROM ai_sessions
WHERE store_id = sqlc.arg(store_id) AND inbox_id = sqlc.arg(inbox_id)
  AND subject_kind IS DISTINCT FROM 'ai_conversation'
  AND (sqlc.narg(before_updated_at)::timestamptz IS NULL
       OR (updated_at, id) < (sqlc.narg(before_updated_at)::timestamptz, sqlc.narg(before_id)::uuid))
ORDER BY updated_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- name: GetAIRunSession :one
-- 取一个收件箱里的一次运行；不在这个收件箱里的编号取不到。
SELECT id, subject_kind, subject_id, status, waiting_for, end_reason, messages, created_at, updated_at
FROM ai_sessions
WHERE store_id = sqlc.arg(store_id) AND inbox_id = sqlc.arg(inbox_id) AND id = sqlc.arg(id)
  AND subject_kind IS DISTINCT FROM 'ai_conversation';

-- name: ListAIRunEventSummaries :many
-- 一批运行的事件摘要（不含 payload），按时间顺序。
SELECT session_id, kind, status, last_error, created_at
FROM ai_inbox_events
WHERE store_id = sqlc.arg(store_id) AND inbox_id = sqlc.arg(inbox_id) AND session_id = ANY(sqlc.arg(session_ids)::uuid[])
ORDER BY created_at, id;

-- name: ListAIRunEvents :many
-- 一次运行的全部事件。
SELECT * FROM ai_inbox_events
WHERE store_id = sqlc.arg(store_id) AND inbox_id = sqlc.arg(inbox_id) AND session_id = sqlc.arg(session_id)
ORDER BY created_at, id;

-- name: ListAIRunSubRuns :many
-- 一次运行里 delegate 开的子运行，不含子运行的消息。
SELECT parent_tool_call_id, task, status, conclusion, created_at, updated_at
FROM ai_subruns
WHERE store_id = sqlc.arg(store_id) AND session_id = sqlc.arg(session_id)
ORDER BY created_at, id;

-- name: GetAIRunToolResult :one
-- 一次运行里某次工具调用存档的完整结果。
SELECT content FROM ai_tool_results
WHERE store_id = sqlc.arg(store_id) AND session_id = sqlc.arg(session_id) AND tool_call_id = sqlc.arg(tool_call_id)
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: CountAIRunEndReasonsByDay :many
-- 每个营业日（起止时刻由调用方按营业日结束时间算好）里，一个收件箱的每次运行（不是每个会话，同一会话一天跑几次就数几次）按结束原因分组的个数；
-- 按运行结束的时刻归日；员工对话不是运行，没有记录。
SELECT (sqlc.arg(days)::date[])[d.i]::date AS day, e.end_reason::text AS end_reason, count(*)::bigint AS runs
FROM generate_series(1, cardinality(sqlc.arg(days)::date[])) AS d(i)
JOIN ai_run_ends e ON e.store_id = sqlc.arg(store_id) AND e.inbox_id = sqlc.arg(inbox_id)
 AND e.ended_at >= (sqlc.arg(starts)::timestamptz[])[d.i] AND e.ended_at < (sqlc.arg(ends)::timestamptz[])[d.i]
GROUP BY d.i, e.end_reason
ORDER BY d.i, e.end_reason;
