-- +goose Up
-- 技能使用统计（工单 #551）：员工对话的运行不留工具调用（会话消息表只存文字），load_skill 加载了哪份技能没处可查；
-- 门店运行和员工运行的 load_skill 调用本来就在 ai_sessions.messages 里，不用这张表。
-- 这里一行是「一条 AI 回答里某份技能被成功加载了几次」；只在回答存进对话的同一事务里插，
-- 回答被丢弃（员工撤回了话）、失败的运行不写。随这条回答一起删（删对话时）；应用角色只能查和插。
CREATE TABLE ai_skill_loads (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 message_id uuid NOT NULL,
 skill text NOT NULL CHECK (skill ~ '^[a-z][a-z0-9_]*$'),
 loads integer NOT NULL CHECK (loads > 0),
 UNIQUE (message_id, skill),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, message_id) REFERENCES ai_conversation_messages (tenant_id, id) ON DELETE CASCADE
);
ALTER TABLE ai_skill_loads ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_skill_loads
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_skill_loads TO salon_app;

-- +goose Down
DROP TABLE ai_skill_loads;
