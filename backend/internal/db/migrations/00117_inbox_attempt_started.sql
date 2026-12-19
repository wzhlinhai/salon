-- +goose Up
-- #727：认领后还没真正开始运行的组不消耗重试次数。attempt_started 标记本租约下这一组是否已开始运行
-- （开始才 attempts+1）；认领只是 running、attempt_started=false；超时释放未开始的组回 pending 且不扣次数。
ALTER TABLE ai_inbox_events ADD COLUMN attempt_started boolean NOT NULL DEFAULT true;
GRANT UPDATE (attempt_started) ON ai_inbox_events TO salon_app;
-- +goose Down
ALTER TABLE ai_inbox_events DROP COLUMN attempt_started;
