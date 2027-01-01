-- name: InsertAIMessageAttachment :one
INSERT INTO ai_message_attachments (tenant_id, store_id, staff_id, kind, name, media_type, image, body, truncated, added_at)
VALUES (@tenant_id, @store_id, @staff_id, @kind, @name, @media_type, @image, sqlc.narg(body), @truncated, @added_at)
RETURNING id;

-- name: SendAIMessageAttachments :execrows
-- 把本人还没发出去的附件挂到一句话上，顺序照 ids；别人的、已经发出去的不动。
UPDATE ai_message_attachments
SET message_id = @message_id::uuid, position = array_position(@ids::uuid[], id)
WHERE store_id = @store_id AND staff_id = @staff_id AND message_id IS NULL AND id = ANY(@ids::uuid[]);

-- name: ReleaseAIMessageAttachments :many
-- 一句话要被撤回或修改前，把它的附件退回「还没发出去」，不跟着那句话一起删。
UPDATE ai_message_attachments
SET message_id = NULL, added_at = @added_at
WHERE store_id = @store_id AND staff_id = @staff_id AND message_id = @message_id::uuid
RETURNING id, position;

-- name: ListAIMessageAttachments :many
-- 这些话带的附件，不含图片和文字本身。
SELECT id, message_id, kind, name, truncated FROM ai_message_attachments
WHERE store_id = @store_id AND message_id = ANY(@message_ids::uuid[])
ORDER BY message_id, position;

-- name: ListAIMessageAttachmentBodies :many
SELECT id, body FROM ai_message_attachments
WHERE store_id = @store_id AND kind = 'file' AND id = ANY(@ids::uuid[]);

-- name: ListAIMessageAttachmentImages :many
SELECT id, media_type, image FROM ai_message_attachments
WHERE store_id = @store_id AND kind = 'image' AND id = ANY(@ids::uuid[]);

-- name: GetOwnAIMessageAttachmentImage :one
-- 读一张图：只有上传的人能读，别人的和不存在的一样没有行。
SELECT media_type, image FROM ai_message_attachments
WHERE store_id = @store_id AND staff_id = @staff_id AND kind = 'image' AND id = @id;

-- name: DeleteUnsentAIMessageAttachmentsBatch :execrows
DELETE FROM ai_message_attachments
WHERE id IN (
  SELECT a.id FROM ai_message_attachments a
  WHERE a.store_id = @store_id AND a.message_id IS NULL AND a.added_at < @before
  LIMIT @row_limit
);
