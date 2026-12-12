-- +goose Up
-- 页面上下文（工单 #616）：员工在哪一页、看着哪位顾客、哪张单、哪个预约、哪一天说的这句话。
-- 发话时后端按调用者权限查过、渲染成一行存在员工这条消息上；交给模型时紧跟在这句话后面另起一条，按顾客代号去标识。
ALTER TABLE ai_conversation_messages ADD COLUMN page_context text CHECK (page_context IS NULL OR length(page_context) <= 500);

-- +goose Down
ALTER TABLE ai_conversation_messages DROP COLUMN page_context;
