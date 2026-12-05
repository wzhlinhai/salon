-- +goose Up
-- 运行记录显示每次运行的花费（工单 #552）：AIUsageBySessions 按 store_id + session_id 取一批会话的模型调用，
-- 这张表每次调用一行、会一直变大，只有 (store_id, called_at) 索引时会扫全店历史调用。session_id 可为空（压缩、分类等不挂会话的调用），用部分索引。
CREATE INDEX ai_model_calls_store_session ON ai_model_calls (store_id, session_id) WHERE session_id IS NOT NULL;

-- +goose Down
DROP INDEX ai_model_calls_store_session;
