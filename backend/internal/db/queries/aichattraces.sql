-- name: InsertAIChatTrace :exec
-- 员工对话一次运行的模型消息序列（工单 #597），只给排查用。
INSERT INTO ai_chat_traces (tenant_id, store_id, conversation_id, run_id, ok, error, messages, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(conversation_id), sqlc.arg(run_id), sqlc.arg(ok), sqlc.narg(error), sqlc.arg(messages), sqlc.arg(created_at));

-- name: DeleteAIChatTracesBefore :execrows
DELETE FROM ai_chat_traces WHERE store_id = sqlc.arg(store_id) AND created_at < sqlc.arg(before);
