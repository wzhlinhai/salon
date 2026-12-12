-- +goose Up
-- 夜间整理分批（工单 #646，#635 并入）：
-- ai_inboxes.memory_consolidated_done：水位线之后已经处理过的条目（某一批失败时，水位线只推到最早没处理的那条，
--   之后已处理的条目记在这里，下一晚不再读；整晚处理完时清空）。键是 trace:<调用过程编号>、run:<会话编号>@<更新时间>、note:<路径>@<更新时间>。
-- ai_inboxes.memory_nightly_skips：连续多少晚因为超过上限没整理完（每晚字节上限停在半路、或整理角色的输入放不下），整理完的一晚归零；
--   AI 告警检查（#638）在它到 2 时提醒老板。
ALTER TABLE ai_inboxes ADD COLUMN memory_consolidated_done text[] NOT NULL DEFAULT '{}';
ALTER TABLE ai_inboxes ADD COLUMN memory_nightly_skips integer NOT NULL DEFAULT 0 CHECK (memory_nightly_skips >= 0);
GRANT UPDATE (memory_consolidated_done, memory_nightly_skips) ON ai_inboxes TO salon_app;

-- +goose Down
ALTER TABLE ai_inboxes DROP COLUMN memory_nightly_skips;
ALTER TABLE ai_inboxes DROP COLUMN memory_consolidated_done;
