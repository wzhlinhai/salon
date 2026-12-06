-- +goose Up
-- AI 记忆版本历史（工单 #549）：每次覆盖、整理、删除、恢复一份记忆文件之前，把改前的完整内容记一行；只增不改，应用角色只有 SELECT 和 INSERT。
-- action：overwrite 覆盖、consolidate 整理（整理改写或删掉的文件）、delete 删除、restore 恢复（被恢复覆盖掉的内容）。
-- origin：auto 自动提取、consolidate 整理、tool 模型用 memory_write/memory_delete、manual 人在后台。
-- event_id：来源运行（自动提取、整理、工具）所处理的收件箱事件，没有时为空；actor_id：人工改动的操作人，其余为空。
-- kind、durable、file_source 是改前文件的种类、耐久度和来源，恢复时照它们重建文件；文件被删后版本仍在，按路径在文件表里没有行来列出已删除的文件。
-- existed：改前文件是否存在。恢复一个已删除的文件时没有旧内容，记 existed=false、content 为空的 restore 版本（只说明谁在何时恢复了它），这种版本不能再被恢复。
-- index.md 由系统维护，不记版本。
CREATE TABLE ai_memory_versions (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 inbox_id uuid NOT NULL,
 path text NOT NULL,
 content text NOT NULL,
 kind text,
 durable boolean NOT NULL,
 existed boolean NOT NULL,
 file_source text NOT NULL,
 action text NOT NULL CHECK (action IN ('overwrite','consolidate','delete','restore')),
 origin text NOT NULL CHECK (origin IN ('auto','consolidate','tool','manual')),
 event_id uuid,
 actor_id uuid,
 created_at timestamptz NOT NULL,
 CHECK (path <> 'index.md'),
 CHECK (existed OR (action = 'restore' AND content = '')),
 CHECK (octet_length(content) <= 16384),
 CHECK ((origin = 'manual') = (actor_id IS NOT NULL)),
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, inbox_id) REFERENCES ai_inboxes (tenant_id, store_id, id),
 FOREIGN KEY (tenant_id, event_id) REFERENCES ai_inbox_events (tenant_id, id),
 FOREIGN KEY (tenant_id, actor_id) REFERENCES staff (tenant_id, id)
);
CREATE INDEX ai_memory_versions_file ON ai_memory_versions (inbox_id, path, created_at DESC, id DESC);
ALTER TABLE ai_memory_versions ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_memory_versions
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_memory_versions TO salon_app;

-- +goose Down
DROP TABLE ai_memory_versions;
