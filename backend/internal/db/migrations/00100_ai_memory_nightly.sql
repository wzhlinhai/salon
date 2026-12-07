-- +goose Up
-- 门店 AI 夜间整理（工单 #600，ADR-0018 第一步）：
-- ai_memory_files.written_event_id：写出当前内容的那一轮运行处理的第一个收件箱事件（和记忆版本的 event_id、对话调用过程的 run_id 同源），
--   夜间整理凭它找到「写这条笔记那一轮的调用过程」去核对；人工写、整理写、恢复写为空（它们不再被核对）。
-- ai_inboxes.memory_consolidated_until：这个收件箱夜间整理已经处理到的时间（营业日结束点），漏跑的下次从这里补，最多补到调用过程的保留期。
ALTER TABLE ai_memory_files ADD COLUMN written_event_id uuid;
ALTER TABLE ai_inboxes ADD COLUMN memory_consolidated_until timestamptz;
GRANT UPDATE (written_event_id) ON ai_memory_files TO salon_app;
GRANT UPDATE (memory_consolidated_until) ON ai_inboxes TO salon_app;

-- +goose Down
ALTER TABLE ai_inboxes DROP COLUMN memory_consolidated_until;
ALTER TABLE ai_memory_files DROP COLUMN written_event_id;
