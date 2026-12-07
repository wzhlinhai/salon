-- name: ListNightlyMemoryCandidates :many
-- 夜间整理要核对的笔记（工单 #600）：窗口内由某一轮运行写出的、非人手写的 notes/ 笔记；written_event_id 为空的（人写、整理写、恢复）不核对。
SELECT path, content, kind, source, durable, updated_at, written_event_id
FROM ai_memory_files
WHERE inbox_id = sqlc.arg(inbox_id) AND path LIKE 'notes/%' AND source <> 'manual' AND written_event_id IS NOT NULL
  AND updated_at >= sqlc.arg(from_at) AND updated_at < sqlc.arg(to_at)
ORDER BY path;

-- name: GetStaffChatTraceByRun :one
-- 员工收件箱的对话里、由 run_id 这一轮写下的调用过程；对话必须属于这位员工，别人的对话读不到。
SELECT t.messages
FROM ai_chat_traces t
JOIN ai_conversations c ON c.tenant_id = t.tenant_id AND c.store_id = t.store_id AND c.id = t.conversation_id
WHERE t.store_id = sqlc.arg(store_id) AND c.staff_id = sqlc.arg(staff_id) AND t.run_id = sqlc.arg(run_id)
ORDER BY t.created_at DESC, t.id DESC
LIMIT 1;

-- name: GetInboxEventSessionMessages :one
-- 本收件箱里某个事件所在运行会话的消息（门店、员工运行的调用过程）；事件必须属于这个收件箱。
SELECT s.messages
FROM ai_inbox_events e
JOIN ai_sessions s ON s.tenant_id = e.tenant_id AND s.store_id = e.store_id AND s.id = e.session_id
WHERE e.store_id = sqlc.arg(store_id) AND e.inbox_id = sqlc.arg(inbox_id) AND e.id = sqlc.arg(event_id)
  AND s.inbox_id = sqlc.arg(inbox_id);

-- name: CountNightlyActivity :one
-- 窗口内本收件箱的新调用过程（员工对话）加新运行记录（不含夜间整理自己的运行）。
SELECT (
  SELECT count(*) FROM ai_chat_traces t
  JOIN ai_conversations c ON c.tenant_id = t.tenant_id AND c.store_id = t.store_id AND c.id = t.conversation_id
  WHERE t.store_id = sqlc.arg(store_id) AND c.staff_id = sqlc.narg(staff_id)
    AND t.created_at >= sqlc.arg(from_at) AND t.created_at < sqlc.arg(to_at)
) + (
  SELECT count(*) FROM ai_run_ends r
  WHERE r.store_id = sqlc.arg(store_id) AND r.inbox_id = sqlc.arg(inbox_id)
    AND r.ended_at >= sqlc.arg(from_at) AND r.ended_at < sqlc.arg(to_at)
    AND NOT EXISTS (
      SELECT 1 FROM ai_inbox_events e
      WHERE e.store_id = r.store_id AND e.session_id = r.session_id
        AND e.kind = 'periodic_due' AND e.payload->>'periodic_key' = 'memory_nightly'
    )
)::bigint AS count;

-- name: SetMemoryConsolidatedUntil :exec
-- 夜间整理处理到的时间只往后推。
UPDATE ai_inboxes SET memory_consolidated_until = sqlc.arg(until)
WHERE id = sqlc.arg(inbox_id) AND store_id = sqlc.arg(store_id)
  AND (memory_consolidated_until IS NULL OR memory_consolidated_until < sqlc.arg(until));
