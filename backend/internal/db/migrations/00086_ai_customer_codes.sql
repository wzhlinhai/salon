-- +goose Up
-- 发给外部模型的顾客代号（工单 #491）：模型只见「顾客A」「顾客B」这样的代号，不见真名；同一个后台会话或员工对话里，
-- 一位顾客始终是同一个代号，所以这里只记「顾客编号 → 代号」，不存姓名（姓名每次从顾客档案读）。
-- 属于后台运行的会话（session_id）或员工对话（conversation_id），二者恰好一个；随会话或对话一起删。
CREATE TABLE ai_customer_codes (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 session_id uuid,
 conversation_id uuid,
 customer_id uuid NOT NULL,
 code text NOT NULL,
 CONSTRAINT ai_customer_codes_owner_check CHECK ((session_id IS NULL) <> (conversation_id IS NULL)),
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, customer_id) REFERENCES customers (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, session_id) REFERENCES ai_sessions (tenant_id, store_id, id) ON DELETE CASCADE,
 FOREIGN KEY (tenant_id, store_id, conversation_id) REFERENCES ai_conversations (tenant_id, store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX ai_customer_codes_session_customer ON ai_customer_codes (session_id, customer_id) WHERE session_id IS NOT NULL;
CREATE UNIQUE INDEX ai_customer_codes_session_code ON ai_customer_codes (session_id, code) WHERE session_id IS NOT NULL;
CREATE UNIQUE INDEX ai_customer_codes_conversation_customer ON ai_customer_codes (conversation_id, customer_id) WHERE conversation_id IS NOT NULL;
CREATE UNIQUE INDEX ai_customer_codes_conversation_code ON ai_customer_codes (conversation_id, code) WHERE conversation_id IS NOT NULL;
ALTER TABLE ai_customer_codes ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_customer_codes
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_customer_codes TO salon_app;

-- +goose Down
DROP TABLE ai_customer_codes;
