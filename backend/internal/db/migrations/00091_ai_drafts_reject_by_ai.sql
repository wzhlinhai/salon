-- +goose Up
-- 拒绝是否由 AI 通道发出（reject_draft 对 AI 开放）：AI 写的拒绝原因不是员工的话，记忆提取靠这一列区分（工单 #546）。
ALTER TABLE ai_drafts ADD COLUMN reject_by_ai boolean NOT NULL DEFAULT false;
GRANT UPDATE (reject_by_ai) ON ai_drafts TO salon_app;

-- +goose Down
REVOKE UPDATE (reject_by_ai) ON ai_drafts FROM salon_app;
ALTER TABLE ai_drafts DROP COLUMN reject_by_ai;
