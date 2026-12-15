-- +goose Up
-- AI 在线抽样评测表（Wave 5）：只追加、零隐私，只记轨迹指标与脱敏裁判分，不存顾客姓名、手机号、提示词或回复原文。
CREATE TABLE ai_online_evals (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 business_date date NOT NULL,
 trace_id text NOT NULL DEFAULT '',
 source text NOT NULL CHECK (source IN ('chat', 'store_run', 'staff_run')),
 sample_rate numeric(5,4) NOT NULL CHECK (sample_rate >= 0 AND sample_rate <= 1),
 step_count integer NOT NULL CHECK (step_count >= 0),
 tool_error_count integer NOT NULL CHECK (tool_error_count >= 0),
 loop_detected boolean NOT NULL DEFAULT false,
 context_utilization_pct numeric(6,2) NOT NULL DEFAULT 0 CHECK (context_utilization_pct >= 0 AND context_utilization_pct <= 100),
 faithfulness numeric(5,4) CHECK (faithfulness IS NULL OR (faithfulness >= 0 AND faithfulness <= 1)),
 answer_relevancy numeric(5,4) CHECK (answer_relevancy IS NULL OR (answer_relevancy >= 0 AND answer_relevancy <= 1)),
 judge_model text NOT NULL DEFAULT '',
 judge_status text NOT NULL CHECK (judge_status IN ('skipped', 'ok', 'error')),
 -- created_at 由调用方按业务时钟（env.Now）显式写入，不设默认值。
 created_at timestamptz NOT NULL,
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
CREATE INDEX ai_online_evals_tenant_store_bdate ON ai_online_evals (tenant_id, store_id, business_date DESC);
ALTER TABLE ai_online_evals ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_online_evals
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_online_evals TO salon_app;

-- +goose Down
DROP TABLE ai_online_evals;
