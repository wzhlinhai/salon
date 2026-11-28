-- +goose Up
-- 模型调用记录（工单 #405）：每次调模型一行，成功失败都记；用量服务商没给时为空，不是 0。
-- error 只存错误类型或状态码这类截短文字（不超过 200 字），不存模型或顾客的正文。
CREATE TABLE ai_model_calls (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 called_at timestamptz NOT NULL,
 model text NOT NULL CHECK (btrim(model) <> ''),
 run_kind text NOT NULL CHECK (run_kind IN ('chat','store','staff','digest','classifier')),
 inbox_id uuid,
 session_id uuid,
 input_tokens bigint CHECK (input_tokens >= 0),
 cached_input_tokens bigint CHECK (cached_input_tokens >= 0),
 output_tokens bigint CHECK (output_tokens >= 0),
 latency_ms integer NOT NULL CHECK (latency_ms >= 0),
 ok boolean NOT NULL,
 error text CHECK (char_length(error) <= 200),
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, inbox_id) REFERENCES ai_inboxes (tenant_id, store_id, id),
 FOREIGN KEY (tenant_id, store_id, session_id) REFERENCES ai_sessions (tenant_id, store_id, id)
);
CREATE INDEX ai_model_calls_store_called ON ai_model_calls (store_id, called_at);
ALTER TABLE ai_model_calls ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_model_calls
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_model_calls TO salon_app;

-- +goose Down
DROP TABLE ai_model_calls;
