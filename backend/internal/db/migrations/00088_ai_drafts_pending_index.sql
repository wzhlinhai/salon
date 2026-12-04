-- +goose Up
-- 待确认草稿列表（工单 #251）只取 status='pending' 的少数几行；已处理的分页走 ai_drafts_store 倒着扫。
CREATE INDEX ai_drafts_pending ON ai_drafts (store_id, created_at, id) WHERE status = 'pending';

-- +goose Down
DROP INDEX ai_drafts_pending;
