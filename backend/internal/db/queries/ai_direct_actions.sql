-- name: InsertAIDirectAction :one
INSERT INTO ai_direct_actions (tenant_id, store_id, staff_id, operation, input, output, before, after, inverse_operation, inverse_params, summary, conversation_id, run_id, verdict, business_day, executed_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
RETURNING *;

-- name: LockAIDirectAction :one
SELECT * FROM ai_direct_actions WHERE store_id = $1 AND id = $2 FOR UPDATE;

-- name: MarkAIDirectActionUndone :execrows
UPDATE ai_direct_actions SET undone_at = $3, undone_by = $4
WHERE store_id = $1 AND id = $2 AND undone_at IS NULL;

-- 回答存库时把本轮（run_id）直接执行的记录挂到这条回答上。
-- name: AttachAIDirectActions :execrows
UPDATE ai_direct_actions SET message_id = $4
WHERE store_id = $1 AND conversation_id = $2 AND run_id = $3 AND message_id IS NULL;

-- name: ListAIDirectActionsByConversation :many
SELECT * FROM ai_direct_actions
WHERE store_id = $1 AND conversation_id = $2
ORDER BY executed_at, id;

-- name: GetAIDirectActionByRun :one
-- #727：同一运行、同一操作、同样参数（jsonb 相等）已有的直接执行记录；重放时直接返回，不再执行。
SELECT * FROM ai_direct_actions
WHERE store_id = $1 AND run_id = $2 AND operation = $3 AND input = $4::jsonb
LIMIT 1;
