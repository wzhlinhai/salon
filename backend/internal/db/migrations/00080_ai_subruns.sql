-- +goose Up
-- AI 子运行（工单 #447）：delegate 工具开的只读子运行存在这里，每轮写检查点，结论交回父运行。
-- 属于后台运行的会话（session_id）或员工对话（conversation_id），二者恰好一个；随会话或对话一起删。
-- parent_tool_call_id 是父运行里那次 delegate 调用的编号，同一归属内唯一，续跑时按它找回。
-- messages 是子运行的消息列表（jsonb）；status：running 在跑，done 已有结论，failed 模型出错。
CREATE TABLE ai_subruns (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 session_id uuid,
 conversation_id uuid,
 parent_tool_call_id text NOT NULL,
 task text NOT NULL,
 messages jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(messages) = 'array'),
 status text NOT NULL DEFAULT 'running',
 conclusion text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL,
 updated_at timestamptz NOT NULL,
 CONSTRAINT ai_subruns_owner_check CHECK ((session_id IS NULL) <> (conversation_id IS NULL)),
 CONSTRAINT ai_subruns_status_check CHECK (status IN ('running','done','failed')),
 UNIQUE (tenant_id, store_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, session_id) REFERENCES ai_sessions (tenant_id, store_id, id) ON DELETE CASCADE,
 FOREIGN KEY (tenant_id, store_id, conversation_id) REFERENCES ai_conversations (tenant_id, store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX ai_subruns_session_call ON ai_subruns (store_id, session_id, parent_tool_call_id) WHERE session_id IS NOT NULL;
CREATE UNIQUE INDEX ai_subruns_conversation_call ON ai_subruns (store_id, conversation_id, parent_tool_call_id) WHERE conversation_id IS NOT NULL;
ALTER TABLE ai_subruns ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_subruns
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_subruns TO salon_app;
GRANT UPDATE (messages, status, conclusion, updated_at) ON ai_subruns TO salon_app;

-- 模型调用记录：子运行的调用记 run_kind = delegate，并引用子运行那一行；子运行行随会话删除时只清空这一列。
ALTER TABLE ai_model_calls ADD COLUMN subrun_id uuid;
ALTER TABLE ai_model_calls ADD FOREIGN KEY (tenant_id, store_id, subrun_id) REFERENCES ai_subruns (tenant_id, store_id, id) ON DELETE SET NULL (subrun_id);
ALTER TABLE ai_model_calls DROP CONSTRAINT ai_model_calls_run_kind_check;
ALTER TABLE ai_model_calls ADD CONSTRAINT ai_model_calls_run_kind_check CHECK (run_kind IN ('chat','store','staff','digest','classifier','compaction','memory','delegate'));

-- +goose Down
DELETE FROM ai_model_calls WHERE run_kind = 'delegate';
ALTER TABLE ai_model_calls DROP CONSTRAINT ai_model_calls_run_kind_check;
ALTER TABLE ai_model_calls ADD CONSTRAINT ai_model_calls_run_kind_check CHECK (run_kind IN ('chat','store','staff','digest','classifier','compaction','memory'));
ALTER TABLE ai_model_calls DROP COLUMN subrun_id;
DROP TABLE ai_subruns;
