-- +goose Up
-- 员工对话每一轮的调用过程（工单 #597）：一行是一次对话运行（一次 Ask）结束时的模型消息序列
-- （assistant 的工具调用名和参数、工具结果、最终回复；超长工具结果只有预览，原文在 ai_tool_results），成功和失败都存。
-- 只给排查用，没有接口和页面；存的内容和 ai_conversation_messages 同级（库内数据，不外发），随对话一起删，
-- 保留 7 天（storeai.ChatTraceRetention），过期的由门店轮询顺手清掉。
-- run_id 是这次运行的第一个收件箱事件编号（和流事件、模型调用记录里的 run 同源）；error 只含类型或状态码（ai.CallErrorText），成功时为空。
CREATE TABLE ai_chat_traces (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 conversation_id uuid NOT NULL,
 run_id text NOT NULL,
 ok boolean NOT NULL,
 error text,
 messages jsonb NOT NULL,
 created_at timestamptz NOT NULL,
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, conversation_id) REFERENCES ai_conversations (tenant_id, store_id, id) ON DELETE CASCADE
);
CREATE INDEX ai_chat_traces_conversation ON ai_chat_traces (store_id, conversation_id, created_at);
CREATE INDEX ai_chat_traces_created ON ai_chat_traces (store_id, created_at);
ALTER TABLE ai_chat_traces ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_chat_traces
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT, DELETE ON ai_chat_traces TO salon_app;

-- +goose Down
DROP TABLE ai_chat_traces;
