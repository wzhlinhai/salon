-- +goose Up
-- 结果卡片（工单 #616 第三部分）：员工对话里只读工具调成功后出的卡片（报表、顾客、顾客名单），存在这一轮助手消息上，重开对话照样显示。
-- 卡片只有操作名和参数（[{tool_call_id, kind, op, params}]），不存结果：前端按本人权限再取数。存回答时一并写入，之后不改。
ALTER TABLE ai_conversation_messages ADD COLUMN cards jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(cards) = 'array');

-- +goose Down
ALTER TABLE ai_conversation_messages DROP COLUMN cards;
