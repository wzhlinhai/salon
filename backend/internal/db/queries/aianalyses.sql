-- name: InsertAIAnalysis :one
-- 一次数据分析记录（工单 #557）：执行器真跑了才存；message_id 先空，回答存进对话时再挂上。
INSERT INTO ai_analyses (tenant_id, store_id, conversation_id, run_id, datasets, code, output, exit_code, timed_out, truncated, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(conversation_id), sqlc.arg(run_id), sqlc.arg(datasets), sqlc.arg(code), sqlc.arg(output), sqlc.arg(exit_code), sqlc.arg(timed_out), sqlc.arg(truncated), sqlc.arg(created_at))
RETURNING id;

-- name: AttachAIAnalyses :execrows
-- 把这个会话里本轮（run_id）还没挂到回答上的分析挂到这条回答（或失败说明）上；别的会话、别的轮的不动。
UPDATE ai_analyses SET message_id = sqlc.arg(message_id)
WHERE store_id = sqlc.arg(store_id) AND conversation_id = sqlc.arg(conversation_id) AND run_id = sqlc.arg(run_id) AND message_id IS NULL;

-- name: ListAIAnalyses :many
-- 会话里已挂到回答上的分析，按生成顺序。
SELECT id, message_id, datasets, code, output, exit_code, timed_out, truncated, created_at
FROM ai_analyses
WHERE store_id = sqlc.arg(store_id) AND conversation_id = sqlc.arg(conversation_id) AND message_id IS NOT NULL
ORDER BY created_at, id;
