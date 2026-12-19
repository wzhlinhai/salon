-- +goose Up
-- #725：同一门店、同一对象（预约）、同一操作的待确认草稿只能有一张（部分唯一索引兜底；对象编号在 params.id，操作区分爽约/确认）；同一收件人同一对象的同一种提醒由查询判重。
CREATE UNIQUE INDEX ai_drafts_pending_subject_operation_unique
  ON ai_drafts (store_id, operation, (params->>'id'))
  WHERE status = 'pending' AND operation IN ('mark_no_show','confirm_appointment') AND params ? 'id';
-- +goose Down
DROP INDEX ai_drafts_pending_subject_operation_unique;
