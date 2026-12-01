-- name: InsertAIToolResult :one
-- 超长工具结果的完整原文（工单 #445）；归属是后台会话或员工对话，二者给一个。
INSERT INTO ai_tool_results (tenant_id, store_id, session_id, conversation_id, tool_call_id, content, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.narg(session_id), sqlc.narg(conversation_id),
        sqlc.arg(tool_call_id), sqlc.arg(content), sqlc.arg(created_at))
RETURNING id;

-- name: GetAISessionToolResult :one
SELECT content FROM ai_tool_results WHERE store_id = sqlc.arg(store_id) AND session_id = sqlc.arg(session_id) AND id = sqlc.arg(id);

-- name: GetAIConversationToolResult :one
SELECT content FROM ai_tool_results WHERE store_id = sqlc.arg(store_id) AND conversation_id = sqlc.arg(conversation_id) AND id = sqlc.arg(id);
