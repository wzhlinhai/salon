-- name: GetAISessionSubRun :one
-- 后台运行里按父调用编号找回子运行（工单 #447）。
SELECT id, task, messages, status, conclusion FROM ai_subruns
WHERE store_id = sqlc.arg(store_id) AND session_id = sqlc.arg(session_id) AND parent_tool_call_id = sqlc.arg(parent_tool_call_id);

-- name: GetAIConversationSubRun :one
-- 员工对话里按父调用编号找回子运行。
SELECT id, task, messages, status, conclusion FROM ai_subruns
WHERE store_id = sqlc.arg(store_id) AND conversation_id = sqlc.arg(conversation_id) AND parent_tool_call_id = sqlc.arg(parent_tool_call_id);

-- name: InsertAISubRun :one
-- 新开一行子运行，状态 running，消息列表空。
INSERT INTO ai_subruns (tenant_id, store_id, session_id, conversation_id, parent_tool_call_id, task, created_at, updated_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.narg(session_id), sqlc.narg(conversation_id),
        sqlc.arg(parent_tool_call_id), sqlc.arg(task), sqlc.arg(now), sqlc.arg(now))
RETURNING id;

-- name: SaveAISubRun :exec
-- 子运行每轮写检查点；结束时带状态和结论。
UPDATE ai_subruns SET messages = sqlc.arg(messages), status = sqlc.arg(status), conclusion = sqlc.arg(conclusion), updated_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id);
