-- +goose Up
-- #727：员工对话/运行重放幂等：同一运行编号、同一操作、同一参数摘要只能起草一张草稿；重放命中已有草稿直接返回。
ALTER TABLE ai_drafts ADD COLUMN run_id uuid, ADD COLUMN input_digest text;
CREATE UNIQUE INDEX ai_drafts_run_operation_input_unique
  ON ai_drafts (store_id, run_id, operation, input_digest)
  WHERE run_id IS NOT NULL AND input_digest IS NOT NULL;
-- +goose Down
DROP INDEX ai_drafts_run_operation_input_unique;
ALTER TABLE ai_drafts DROP COLUMN input_digest, DROP COLUMN run_id;
