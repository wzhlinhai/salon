-- name: CreateAIConversation :one
INSERT INTO ai_conversations (tenant_id, store_id, staff_id, title, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $5) RETURNING *;

-- name: GetAIConversation :one
SELECT * FROM ai_conversations WHERE store_id = $1 AND staff_id = $2 AND id = $3;

-- name: TouchAIConversation :one
UPDATE ai_conversations SET updated_at = GREATEST(updated_at, $4), archived_at = NULL
WHERE store_id = $1 AND staff_id = $2 AND id = $3 RETURNING *;

-- name: SetAIConversationArchived :one
UPDATE ai_conversations SET archived_at = $4
WHERE store_id = $1 AND staff_id = $2 AND id = $3 RETURNING *;

-- name: SetAIConversationUnarchived :one
UPDATE ai_conversations SET archived_at = NULL
WHERE store_id = $1 AND staff_id = $2 AND id = $3 RETURNING *;

-- name: ListAIConversations :many
SELECT c.* FROM ai_conversations c
WHERE c.store_id = @store_id AND c.staff_id = @staff_id
  AND ((@archived::bool AND c.archived_at IS NOT NULL) OR (NOT @archived::bool AND c.archived_at IS NULL))
  AND (@query::text = '' OR c.title ILIKE @pattern OR EXISTS (
    SELECT 1 FROM ai_conversation_messages m
    WHERE m.tenant_id = c.tenant_id AND m.conversation_id = c.id AND m.content ILIKE @pattern
  ))
ORDER BY c.updated_at DESC, c.id
LIMIT 100;

-- name: ListRecentAIConversationMessages :many
SELECT * FROM (
  SELECT * FROM ai_conversation_messages
  WHERE store_id = $1 AND conversation_id = $2
  ORDER BY ordinal DESC
  LIMIT $3
) recent
ORDER BY ordinal;

-- name: ListAIConversationMessages :many
SELECT * FROM ai_conversation_messages
WHERE store_id = $1 AND conversation_id = $2
ORDER BY ordinal;

-- name: AddAIConversationMessage :one
INSERT INTO ai_conversation_messages (tenant_id, store_id, conversation_id, role, content, sent, editing, draft_ids, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING *;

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

-- 历史只排除序号晚于截止的 user 消息（它们有自己的事件，下一次运行回答）；回答和草稿说明不按序号截止，
-- 运行中追发的话先于上一轮回答入库，按写入时刻排序才能让回答排在它回应的话后面。
-- name: ListRecentAIConversationMessagesUpTo :many
SELECT * FROM (
  SELECT * FROM ai_conversation_messages
  WHERE store_id = $1 AND conversation_id = $2 AND NOT (role = 'user' AND ordinal > $3)
  ORDER BY created_at DESC, ordinal DESC
  LIMIT $4
) recent
ORDER BY created_at, ordinal;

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
WHERE store_id = $1 AND conversation_id = $2 AND created_at <= $3;
