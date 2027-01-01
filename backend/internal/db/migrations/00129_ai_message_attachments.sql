-- +goose Up
-- 员工在 AI 对话里随一句话发的图片和文件（对话附件）：先上传（message_id 为空），发话时挂到那句话上，只有上传的人能看。
-- 图片存原字节，发给模型时原样带上；文件只存转出来的文字，不存原件。
-- added_at 是放进输入框的时刻（上传，或撤回那句话后退回输入框）：一直没发出去的过一天清掉。
CREATE TABLE ai_message_attachments (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 staff_id uuid NOT NULL,
 message_id uuid,
 position integer NOT NULL DEFAULT 0,
 kind text NOT NULL CHECK (kind IN ('image','file')),
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 100),
 media_type text NOT NULL DEFAULT '',
 image bytea CHECK (octet_length(image) BETWEEN 1 AND 2097152),
 body text CHECK (body <> ''),
 truncated boolean NOT NULL DEFAULT false,
 added_at timestamptz NOT NULL,
 CHECK ((kind = 'image') = (image IS NOT NULL)),
 CHECK ((kind = 'file') = (body IS NOT NULL)),
 CHECK (kind <> 'image' OR media_type IN ('image/jpeg','image/png','image/webp')),
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, staff_id) REFERENCES staff (tenant_id, id),
 FOREIGN KEY (tenant_id, message_id) REFERENCES ai_conversation_messages (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX ai_message_attachments_message ON ai_message_attachments (tenant_id, message_id, position);
CREATE INDEX ai_message_attachments_unsent ON ai_message_attachments (store_id, added_at) WHERE message_id IS NULL;
ALTER TABLE ai_message_attachments ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_message_attachments
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT, DELETE ON ai_message_attachments TO salon_app;
GRANT UPDATE (message_id, position, added_at) ON ai_message_attachments TO salon_app;

-- +goose Down
DROP TABLE ai_message_attachments;
