-- +goose Up
-- 超长工具结果的存档（工单 #445）：单条工具结果超过上限时，完整原文存在这里，会话里只放前一段预览加这一行的编号，
-- 模型用 read_tool_result 按段往下读。属于后台运行的会话（session_id）或员工对话（conversation_id），二者恰好一个；
-- 随会话或对话一起删。和会话消息一样只在本店可读，不另做脱敏。
CREATE TABLE ai_tool_results (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 session_id uuid,
 conversation_id uuid,
 tool_call_id text NOT NULL,
 content text NOT NULL,
 created_at timestamptz NOT NULL,
 CONSTRAINT ai_tool_results_owner_check CHECK ((session_id IS NULL) <> (conversation_id IS NULL)),
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, session_id) REFERENCES ai_sessions (tenant_id, store_id, id) ON DELETE CASCADE,
 FOREIGN KEY (tenant_id, store_id, conversation_id) REFERENCES ai_conversations (tenant_id, store_id, id) ON DELETE CASCADE
);
CREATE INDEX ai_tool_results_session ON ai_tool_results (store_id, session_id) WHERE session_id IS NOT NULL;
CREATE INDEX ai_tool_results_conversation ON ai_tool_results (store_id, conversation_id) WHERE conversation_id IS NOT NULL;
ALTER TABLE ai_tool_results ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_tool_results
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_tool_results TO salon_app;

-- +goose Down
DROP TABLE ai_tool_results;
