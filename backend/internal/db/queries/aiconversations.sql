-- name: CreateAIConversation :one
INSERT INTO ai_conversations (tenant_id, store_id, staff_id, title, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $5) RETURNING *;

-- name: GetAIConversation :one
SELECT * FROM ai_conversations WHERE store_id = $1 AND staff_id = $2 AND id = $3;

-- name: UpdateAIConversation :one
UPDATE ai_conversations
SET updated_at = CASE WHEN sqlc.narg(updated_at)::timestamptz IS NULL THEN updated_at ELSE GREATEST(updated_at, sqlc.narg(updated_at)::timestamptz) END,
    archived_at = sqlc.narg(archived_at)
WHERE store_id = sqlc.arg(store_id) AND staff_id = sqlc.arg(staff_id) AND id = sqlc.arg(id) RETURNING *;

-- name: ListAIConversations :many
SELECT c.* FROM ai_conversations c
WHERE c.store_id = @store_id AND c.staff_id = @staff_id
  AND ((@archived::bool AND c.archived_at IS NOT NULL) OR (NOT @archived::bool AND c.archived_at IS NULL))
  AND (@query::text = '' OR c.title ILIKE @pattern OR EXISTS (
    SELECT 1 FROM ai_conversation_messages m
    WHERE m.tenant_id = c.tenant_id AND m.conversation_id = c.id AND m.role <> 'compaction' AND m.content ILIKE @pattern
  ))
ORDER BY c.updated_at DESC, c.id
LIMIT 100;

-- name: ListAIConversationMessages :many
SELECT * FROM ai_conversation_messages
WHERE store_id = $1 AND conversation_id = $2 AND role <> 'compaction'
ORDER BY ordinal;

-- name: AddAIConversationMessage :one
INSERT INTO ai_conversation_messages (tenant_id, store_id, conversation_id, role, content, sent, editing, draft_ids, created_at, page_context, cards)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, COALESCE(sqlc.narg(cards)::jsonb, '[]')) RETURNING *;

-- name: LockAIConversation :one
SELECT * FROM ai_conversations WHERE store_id = $1 AND staff_id = $2 AND id = $3 FOR UPDATE;

-- name: GetAIConversationMessage :one
SELECT * FROM ai_conversation_messages WHERE store_id = $1 AND conversation_id = $2 AND id = $3;

-- name: DeleteAIConversationMessagesFrom :exec
DELETE FROM ai_conversation_messages
WHERE store_id = $1 AND conversation_id = $2 AND ordinal >= $3;

-- name: CountAIConversationMessages :one
SELECT count(*) FROM ai_conversation_messages WHERE store_id = $1 AND conversation_id = $2;

-- name: DeleteAIConversation :execrows
DELETE FROM ai_conversations WHERE store_id = $1 AND staff_id = $2 AND id = $3;

-- 压缩记录不是对话内容：历史会话页面和模型历史里都不带，只用它的摘要和 first_kept_ordinal。
-- 模型历史排除序号晚于截止的 user 消息（它们有自己的事件，下一次运行回答）；回答和草稿说明不按序号截止，
-- 运行中追发的话先于上一轮回答入库，按写入时刻排序才能让回答排在它回应的话后面。
-- first_kept 为 0 表示没有压缩记录，读全部；否则从第一条保留消息起（同样按写入时刻、序号的顺序）。
-- 前提：第一条保留消息不会单独被删。撤回按序号 >= n 删，压缩记录一定晚于它摘要的原文和第一条保留消息写入，
-- 所以撤回删掉第一条保留消息时，压缩记录一起被删；子查询取不到行（比较为 NULL、历史变空）因此不会发生。
-- name: ListAIConversationHistory :many
SELECT m.* FROM ai_conversation_messages m
WHERE m.store_id = @store_id AND m.conversation_id = @conversation_id
  AND m.role <> 'compaction' AND NOT (m.role = 'user' AND m.ordinal > @up_to::bigint)
  AND (@first_kept::bigint = 0 OR (m.created_at, m.ordinal) >= (
    SELECT k.created_at, k.ordinal FROM ai_conversation_messages k
    WHERE k.store_id = @store_id AND k.conversation_id = @conversation_id AND k.ordinal = @first_kept::bigint
  ))
ORDER BY m.created_at, m.ordinal;

-- 最新一条压缩记录：只认第一条保留消息不晚于截止的，更晚的是之后的运行写的，摘要里可能含截止之后的话。
-- name: LatestAIConversationCompaction :one
SELECT * FROM ai_conversation_messages
WHERE store_id = @store_id AND conversation_id = @conversation_id AND role = 'compaction'
  AND first_kept_ordinal <= @up_to::bigint
ORDER BY ordinal DESC
LIMIT 1;

-- name: AddAIConversationCompaction :one
INSERT INTO ai_conversation_messages (tenant_id, store_id, conversation_id, role, content, first_kept_ordinal, draft_ids, created_at)
VALUES ($1, $2, $3, 'compaction', $4, $5, '{}', $6) RETURNING *;

-- 这些序号的消息还剩几条：写压缩记录前确认被摘要的原文没被撤回删掉。
-- name: CountAIConversationOrdinals :one
SELECT count(*) FROM ai_conversation_messages
WHERE store_id = @store_id AND conversation_id = @conversation_id AND ordinal = ANY(@ordinals::bigint[]);

-- name: ListAIConversationMessagesByIDs :many
SELECT * FROM ai_conversation_messages
WHERE store_id = @store_id AND conversation_id = @conversation_id AND id = ANY(@ids::uuid[])
ORDER BY ordinal;

-- name: AddAIConversationEvent :one
INSERT INTO ai_conversation_messages (tenant_id, store_id, conversation_id, role, content, draft_ids, created_at)
VALUES ($1, $2, $3, 'event', $4, '{}', $5) RETURNING *;

-- name: AddAIConversationFailure :one
INSERT INTO ai_conversation_messages (tenant_id, store_id, conversation_id, role, content, failed, draft_ids, created_at)
VALUES ($1, $2, $3, 'assistant', $4, true, '{}', $5) RETURNING *;

-- 起草这张草稿的对话：assistant 消息的 draft_ids 含它；一张草稿在几个对话里出现时取最近写入的那条。
-- name: ConversationForDraft :one
SELECT c.* FROM ai_conversation_messages m
JOIN ai_conversations c ON c.tenant_id = m.tenant_id AND c.id = m.conversation_id
WHERE m.store_id = @store_id AND m.draft_ids @> ARRAY[@draft_id::uuid]
ORDER BY m.ordinal DESC
LIMIT 1;

-- 这个对话是否还有没处理完的收件箱事件（员工发话、草稿结果）。
-- name: ConversationHasOpenEvents :one
SELECT EXISTS (
  SELECT 1 FROM ai_inbox_events
  WHERE store_id = @store_id AND subject_kind = 'ai_conversation' AND subject_id = @conversation_id
    AND kind IN ('chat_message', 'draft_resolved') AND status IN ('pending', 'running')
) AS open;

-- 按编号读会话，不限本人：收件箱 worker 在会话主人的收件箱里工作，只用它确认会话还在。
-- name: GetAIConversationByID :one
SELECT * FROM ai_conversations WHERE store_id = $1 AND id = $2;

-- 不晚于某个时刻写入的最大序号：只有草稿结果的运行用它定历史的截止，之后才发的话留给它们自己的运行。
-- name: LatestAIConversationOrdinalAt :one
SELECT COALESCE(max(ordinal), 0)::bigint FROM ai_conversation_messages
WHERE store_id = $1 AND conversation_id = $2 AND role <> 'compaction' AND created_at <= $3;

-- name: SetAIConversationMessageChoices :exec
-- 点选卡片（工单 #615）：存回答时写入这一轮的卡片，员工点选后更新卡片和这条回答挂的草稿。
UPDATE ai_conversation_messages SET choices = sqlc.arg(choices)::jsonb, draft_ids = sqlc.arg(draft_ids)::uuid[]
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id);

-- name: LockOwnAIConversationMessage :one
-- 本人会话里的一条回答，锁住后改它的点选卡片；不是本人的、不是回答的一律当作不存在。
SELECT m.* FROM ai_conversation_messages m
JOIN ai_conversations c ON c.store_id = m.store_id AND c.id = m.conversation_id
WHERE m.store_id = sqlc.arg(store_id) AND m.id = sqlc.arg(id) AND c.staff_id = sqlc.arg(staff_id) AND m.role = 'assistant'
FOR NO KEY UPDATE OF m;

-- name: SetAIConversationStopped :exec
UPDATE ai_conversations SET stopped_at = GREATEST(stopped_at, sqlc.arg(stopped_at)::timestamptz)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id);

-- name: SetAIConversationTitle :exec
UPDATE ai_conversations SET title = sqlc.arg(title) WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id);

-- 这个时刻有没有写过回答：「已停止」按停止时刻写入，同一次停止只说一遍。
-- name: AIConversationAnsweredAt :one
SELECT EXISTS (
  SELECT 1 FROM ai_conversation_messages
  WHERE store_id = @store_id AND conversation_id = @conversation_id AND role = 'assistant' AND created_at = @created_at
) AS answered;

-- 一句员工的话对应的收件箱事件载荷；事件过了保留期已清掉时没有。
-- name: GetChatEventPayload :one
SELECT payload FROM ai_inbox_events
WHERE store_id = @store_id AND inbox_id = @inbox_id AND kind = 'chat_message' AND source_key = @source_key;
