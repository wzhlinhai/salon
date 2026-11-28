-- +goose Up
-- 员工对话进收件箱（ADR-0015 第 3 步）：对话表多一种 event（草稿确认/拒绝的说明）和一个失败标记，
-- 并加两个索引：按草稿找起草它的对话、按对话找还没处理完的收件箱事件。
ALTER TABLE ai_conversation_messages DROP CONSTRAINT ai_conversation_messages_role_check;
ALTER TABLE ai_conversation_messages ADD CONSTRAINT ai_conversation_messages_role_check CHECK (role IN ('user','assistant','event'));
ALTER TABLE ai_conversation_messages ADD COLUMN failed boolean NOT NULL DEFAULT false;
ALTER TABLE ai_conversation_messages ADD CONSTRAINT ai_conversation_messages_failed_check CHECK (NOT failed OR role = 'assistant');
CREATE INDEX ai_conversation_messages_drafts ON ai_conversation_messages USING gin (draft_ids);
CREATE INDEX ai_inbox_events_open_subject ON ai_inbox_events (store_id, subject_kind, subject_id) WHERE status IN ('pending','running');

-- +goose Down
DROP INDEX ai_inbox_events_open_subject;
DROP INDEX ai_conversation_messages_drafts;
ALTER TABLE ai_conversation_messages DROP CONSTRAINT ai_conversation_messages_failed_check;
ALTER TABLE ai_conversation_messages DROP COLUMN failed;
DELETE FROM ai_conversation_messages WHERE role = 'event';
ALTER TABLE ai_conversation_messages DROP CONSTRAINT ai_conversation_messages_role_check;
ALTER TABLE ai_conversation_messages ADD CONSTRAINT ai_conversation_messages_role_check CHECK (role IN ('user','assistant'));
