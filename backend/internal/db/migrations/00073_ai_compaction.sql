-- +goose Up
-- 上下文压缩（工单 #423 第 3 条）：员工对话的会话消息表多一种 compaction 记录，content 是摘要，
-- first_kept_ordinal 是第一条保留的原文消息的序号；原文一条不删，历史会话页面不显示它。
-- 模型调用记录多一种 run_kind：压缩的摘要调用。
ALTER TABLE ai_conversation_messages DROP CONSTRAINT ai_conversation_messages_role_check;
ALTER TABLE ai_conversation_messages ADD CONSTRAINT ai_conversation_messages_role_check CHECK (role IN ('user','assistant','event','compaction'));
ALTER TABLE ai_conversation_messages ADD COLUMN first_kept_ordinal bigint;
ALTER TABLE ai_conversation_messages ADD CONSTRAINT ai_conversation_messages_first_kept_check CHECK ((role = 'compaction') = (first_kept_ordinal IS NOT NULL));

ALTER TABLE ai_model_calls DROP CONSTRAINT ai_model_calls_run_kind_check;
ALTER TABLE ai_model_calls ADD CONSTRAINT ai_model_calls_run_kind_check CHECK (run_kind IN ('chat','store','staff','digest','classifier','compaction'));

-- +goose Down
DELETE FROM ai_model_calls WHERE run_kind = 'compaction';
ALTER TABLE ai_model_calls DROP CONSTRAINT ai_model_calls_run_kind_check;
ALTER TABLE ai_model_calls ADD CONSTRAINT ai_model_calls_run_kind_check CHECK (run_kind IN ('chat','store','staff','digest','classifier'));

DELETE FROM ai_conversation_messages WHERE role = 'compaction';
ALTER TABLE ai_conversation_messages DROP CONSTRAINT ai_conversation_messages_first_kept_check;
ALTER TABLE ai_conversation_messages DROP COLUMN first_kept_ordinal;
ALTER TABLE ai_conversation_messages DROP CONSTRAINT ai_conversation_messages_role_check;
ALTER TABLE ai_conversation_messages ADD CONSTRAINT ai_conversation_messages_role_check CHECK (role IN ('user','assistant','event'));
