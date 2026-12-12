-- +goose Up
-- 高频起草改一次调用（工单 #615）：fill_order 解析出有歧义的顾客、项目、员工时给员工出点选卡片。
-- 卡片存在这一轮助手消息上（重开对话照样能点）；员工点选后 submit_fill 在同一条消息上记下点选后的槽位和建成的草稿。
ALTER TABLE ai_conversation_messages ADD COLUMN choices jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(choices) = 'array');
GRANT UPDATE (choices, draft_ids) ON ai_conversation_messages TO salon_app;

-- +goose Down
REVOKE UPDATE (choices, draft_ids) ON ai_conversation_messages FROM salon_app;
ALTER TABLE ai_conversation_messages DROP COLUMN choices;
