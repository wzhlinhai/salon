-- +goose Up
-- 数据分析出的图（工单 #556，ADR-0016）：员工对话里 analyze_data 跑出的 PNG，归属对话、随对话一起删。
-- 模型只看到张数和标题，看不到图本身；图在对话页面里显示给本人看，只有本人（会话的 staff_id）能读。
CREATE TABLE ai_analysis_images (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 conversation_id uuid NOT NULL,
 title text NOT NULL CHECK (title <> ''),
 png bytea NOT NULL CHECK (octet_length(png) BETWEEN 1 AND 1048576),
 created_at timestamptz NOT NULL,
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, conversation_id) REFERENCES ai_conversations (tenant_id, store_id, id) ON DELETE CASCADE
);
CREATE INDEX ai_analysis_images_conversation ON ai_analysis_images (store_id, conversation_id, created_at, id);
ALTER TABLE ai_analysis_images ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_analysis_images
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_analysis_images TO salon_app;

-- +goose Down
DROP TABLE ai_analysis_images;
