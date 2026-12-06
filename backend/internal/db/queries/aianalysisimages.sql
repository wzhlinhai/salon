-- name: InsertAIAnalysisImage :one
-- 数据分析出的图（工单 #556）：归属员工对话，随对话删除。
INSERT INTO ai_analysis_images (tenant_id, store_id, conversation_id, analysis_id, title, png, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(conversation_id), sqlc.narg(analysis_id), sqlc.arg(title), sqlc.arg(png), sqlc.arg(created_at))
RETURNING id;

-- name: GetAIAnalysisImage :one
-- 读一张图：只有会话本人能读（同门店、会话的 staff_id 是调用者），别人的和不存在的一样没有行。
SELECT i.title, i.png
FROM ai_analysis_images i
JOIN ai_conversations c ON c.tenant_id = i.tenant_id AND c.store_id = i.store_id AND c.id = i.conversation_id
WHERE i.store_id = sqlc.arg(store_id) AND c.staff_id = sqlc.arg(staff_id) AND i.conversation_id = sqlc.arg(conversation_id) AND i.id = sqlc.arg(id);

-- name: ListAIAnalysisImages :many
-- 会话里的图（不含图本身），按生成顺序；analysis_id 为空的是 #556 存的旧图。
SELECT id, analysis_id, title, created_at
FROM ai_analysis_images
WHERE store_id = sqlc.arg(store_id) AND conversation_id = sqlc.arg(conversation_id)
ORDER BY created_at, id;
