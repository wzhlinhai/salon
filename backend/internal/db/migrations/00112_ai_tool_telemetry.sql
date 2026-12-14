-- +goose Up
-- AI 工具调用零隐私指标表（Wave 1 观测升级）：只append、只记标识与枚举统计，不存姓名、手机号、提示词或参数原文。
-- 告警（AlertToolCalls）与 AI 健康看板直接走复合索引聚合，不再扫描 ai_sessions / ai_chat_traces 的 JSONB 历史。
CREATE TABLE ai_tool_calls (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 -- called_at 由调用方按业务时钟（env.Now）显式写入，不设默认值。
 called_at timestamptz NOT NULL,
 run_kind text NOT NULL CHECK (btrim(run_kind) <> ''),
 -- 对话和运行会话不加外键：删除对话或清理历史时保留聚合指标。
 conversation_id uuid,
 session_id uuid,
 tool_name text NOT NULL CHECK (btrim(tool_name) <> ''),
 channel text NOT NULL CHECK (channel IN ('ai_chat', 'storeai')),
 ok boolean NOT NULL,
 error_kind text NOT NULL CHECK (error_kind IN ('none', 'rule', 'validation', 'permission', 'timeout', 'internal')),
 latency_ms integer NOT NULL CHECK (latency_ms >= 0),
 outcome text NOT NULL CHECK (outcome IN ('read', 'direct', 'draft', 'choice', 'missing', 'conflict', 'error')),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
CREATE INDEX ai_tool_calls_tenant_store_called ON ai_tool_calls (tenant_id, store_id, called_at DESC);
CREATE INDEX ai_tool_calls_tenant_store_tool_called ON ai_tool_calls (tenant_id, store_id, tool_name, called_at DESC);
ALTER TABLE ai_tool_calls ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_tool_calls
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_tool_calls TO salon_app;

-- +goose Down
DROP TABLE ai_tool_calls;
