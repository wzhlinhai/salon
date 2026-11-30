-- +goose Up
-- 草稿组（工单 #422，ADR-0013 第二档）：一张草稿装 2–5 步写操作，一次确认、整组原子执行。
-- 组合草稿在 ai_drafts 里 operation 写 'compose_draft'、params 写 '{}'；每一步的操作、参数（含对前面步骤结果的引用）、
-- 起草时试跑出的预览和确认后的执行结果都放在 ai_draft_steps。步骤只追加：确认时只回填 result，不改其余列。
CREATE TABLE ai_draft_steps (
 tenant_id uuid NOT NULL, store_id uuid NOT NULL, draft_id uuid NOT NULL,
 seq int NOT NULL CHECK (seq BETWEEN 1 AND 5),
 operation text NOT NULL CHECK (operation <> ''),
 params jsonb NOT NULL, preview jsonb NOT NULL, result jsonb,
 PRIMARY KEY (draft_id, seq),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, draft_id) REFERENCES ai_drafts (tenant_id, store_id, id)
);
ALTER TABLE ai_draft_steps ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_draft_steps
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_draft_steps TO salon_app;
GRANT UPDATE (result) ON ai_draft_steps TO salon_app;
-- 单张草稿确认后的执行结果，只用来给对话回传「操作名 + 结果编号」，不进草稿视图。
ALTER TABLE ai_drafts ADD COLUMN result jsonb;
GRANT UPDATE (result) ON ai_drafts TO salon_app;

-- +goose Down
REVOKE UPDATE (result) ON ai_drafts FROM salon_app;
ALTER TABLE ai_drafts DROP COLUMN result;
DROP TABLE ai_draft_steps;
