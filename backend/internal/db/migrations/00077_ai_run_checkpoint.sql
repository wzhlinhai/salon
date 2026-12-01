-- +goose Up
-- 后台运行的检查点（工单 #449）：运行中途把会话存下来，崩溃、重启或租约丢失后接着跑，不从头重来。
-- run_event_ids 非空表示这个会话里有一次运行在半路：记的是已经接进会话消息的事件编号，接着跑时这些事件不再重复接入。
-- 事件终结（做完或最终失败）时清回 NULL。
ALTER TABLE ai_sessions ADD COLUMN run_event_ids uuid[];
GRANT UPDATE (run_event_ids) ON ai_sessions TO salon_app;

-- +goose Down
REVOKE UPDATE (run_event_ids) ON ai_sessions FROM salon_app;
ALTER TABLE ai_sessions DROP COLUMN run_event_ids;
