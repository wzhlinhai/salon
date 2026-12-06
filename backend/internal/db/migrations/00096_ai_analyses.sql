-- +goose Up
-- 数据分析记录（工单 #557，ADR-0016）：员工对话里 analyze_data 每次真跑了执行器就存一条——选的数据集、AI 写的代码、文字输出和执行结果，
-- 图挂在它下面。message_id 先空着（运行中还没有回答），本轮回答或失败说明存进对话时在同一事务里补上；
-- run_id 是产生它的那一轮（收件箱事件编号，同一轮重试的几次尝试共用）：挂接只挂同一轮的，撤回、早退没存下回答的轮留下的分析不会被下一轮认领。
-- 消息被撤回（或会话被删）时，分析和图随消息一起删。应用角色只能查、插，以及补 message_id，不能改别的列、不能删。
CREATE TABLE ai_analyses (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 conversation_id uuid NOT NULL,
 run_id uuid NOT NULL,
 message_id uuid,
 datasets text[] NOT NULL CHECK (cardinality(datasets) > 0),
 code text NOT NULL,
 output text NOT NULL,
 exit_code integer NOT NULL,
 timed_out boolean NOT NULL,
 truncated boolean NOT NULL,
 created_at timestamptz NOT NULL,
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, conversation_id) REFERENCES ai_conversations (tenant_id, store_id, id) ON DELETE CASCADE,
 FOREIGN KEY (tenant_id, message_id) REFERENCES ai_conversation_messages (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX ai_analyses_conversation ON ai_analyses (store_id, conversation_id, created_at, id);
ALTER TABLE ai_analyses ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_analyses
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_analyses TO salon_app;
GRANT UPDATE (message_id) ON ai_analyses TO salon_app;

-- 图归属哪次分析；#556 存的旧图没有，仍按会话读。
ALTER TABLE ai_analysis_images ADD COLUMN analysis_id uuid;
ALTER TABLE ai_analysis_images ADD FOREIGN KEY (tenant_id, analysis_id) REFERENCES ai_analyses (tenant_id, id) ON DELETE CASCADE;
CREATE INDEX ai_analysis_images_analysis ON ai_analysis_images (analysis_id, created_at, id);

-- +goose Down
ALTER TABLE ai_analysis_images DROP COLUMN analysis_id;
DROP TABLE ai_analyses;
