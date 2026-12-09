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

-- name: ListAISkillRuns :many
-- 技能使用统计用：时间段内（按最近更新时间）门店里的运行，员工对话的会话和 AI 告警检查的会话（ai_alert_check，不是模型运行）不算（员工对话的运行在 ai_conversation_messages 里）。
-- 只取统计要用的片段，不把整段消息读出来：load_skill 的调用、失败的工具结果的调用编号、以 {"id":" 开头的工具结果（起草工具返回草稿，开头是草稿编号）。
SELECT id, end_reason,
  jsonb_path_query_array(messages, '$[*] ? (@.role == "assistant").tool_calls[*] ? (@.name == "load_skill")')::jsonb AS skill_calls,
  jsonb_path_query_array(messages, '$[*] ? (@.role == "tool" && @.failed == true).tool_call_id')::jsonb AS failed_calls,
  jsonb_path_query_array(messages, '$[*] ? (@.role == "tool").content ? (@ starts with "{\"id\":\"")')::jsonb AS draft_results
FROM ai_sessions
WHERE store_id = sqlc.arg(store_id) AND subject_kind IS DISTINCT FROM 'ai_conversation' AND subject_kind IS DISTINCT FROM 'ai_alert_check'
  AND updated_at >= sqlc.arg(starts)::timestamptz AND updated_at < sqlc.arg(ends)::timestamptz
ORDER BY id;

-- name: ListAIChatAnswers :many
-- 技能使用统计用：时间段内员工对话里 AI 的回答（一条回答是一次运行），失败说明也在里面。
SELECT id, failed, draft_ids FROM ai_conversation_messages
WHERE store_id = sqlc.arg(store_id) AND role = 'assistant'
  AND created_at >= sqlc.arg(starts)::timestamptz AND created_at < sqlc.arg(ends)::timestamptz
ORDER BY id;

-- name: InsertAISkillLoad :exec
-- 一条回答里某份技能被成功加载了几次；只在回答存进对话的同一事务里写。
INSERT INTO ai_skill_loads (tenant_id, store_id, message_id, skill, loads)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(message_id), sqlc.arg(skill), sqlc.arg(loads));

-- name: ListAISkillLoadsByMessages :many
SELECT message_id, skill, loads FROM ai_skill_loads
WHERE store_id = sqlc.arg(store_id) AND message_id = ANY(sqlc.arg(message_ids)::uuid[]);

-- name: ListDraftStatusesByIDs :many
-- 一批草稿当前的处理状态；别的门店的编号取不到。
SELECT id, status FROM ai_drafts
WHERE store_id = sqlc.arg(store_id) AND id = ANY(sqlc.arg(ids)::uuid[]);
