-- +goose Up
-- 后台「AI 运行记录」按收件箱列会话、按更新时间倒序翻页（工单 #462）。
CREATE INDEX ai_sessions_inbox_updated ON ai_sessions (inbox_id, updated_at DESC, id DESC);

-- +goose Down
DROP INDEX ai_sessions_inbox_updated;
