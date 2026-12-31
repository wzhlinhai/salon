-- +goose Up
-- 员工点停止的时刻：创建时间不晚于它、还没开始处理的话不再调模型。标题在修改第一句话时跟着改。
ALTER TABLE ai_conversations ADD COLUMN stopped_at timestamptz;
GRANT UPDATE (stopped_at, title) ON ai_conversations TO salon_app;

-- 员工自己定的定时任务：到点把 prompt 当成一句话发进这个任务自己的 AI 对话，用本人权限处理。
CREATE TABLE ai_staff_tasks (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 staff_id uuid NOT NULL,
 title text NOT NULL CHECK (char_length(btrim(title)) BETWEEN 1 AND 30),
 prompt text NOT NULL CHECK (char_length(btrim(prompt)) BETWEEN 1 AND 500),
 repeat text NOT NULL CHECK (repeat IN ('once','daily','weekly','monthly')),
 at_time text NOT NULL CHECK (at_time ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'),
 weekdays integer[] NOT NULL DEFAULT '{}' CHECK (weekdays <@ ARRAY[1,2,3,4,5,6,7]),
 month_day integer CHECK (month_day BETWEEN 1 AND 31),
 status text NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused','done')),
 due_at timestamptz NOT NULL,
 last_run_at timestamptz,
 conversation_id uuid,
 created_at timestamptz NOT NULL,
 CHECK (repeat <> 'weekly' OR cardinality(weekdays) > 0),
 CHECK ((repeat = 'monthly') = (month_day IS NOT NULL)),
 CHECK (status <> 'done' OR repeat = 'once'),
 UNIQUE (tenant_id, store_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, staff_id) REFERENCES staff (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, conversation_id) REFERENCES ai_conversations (tenant_id, store_id, id) ON DELETE SET NULL (conversation_id)
);
CREATE INDEX ai_staff_tasks_due ON ai_staff_tasks (store_id, due_at) WHERE status = 'active';
CREATE INDEX ai_staff_tasks_staff ON ai_staff_tasks (store_id, staff_id);
ALTER TABLE ai_staff_tasks ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_staff_tasks
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT, DELETE ON ai_staff_tasks TO salon_app;
GRANT UPDATE (status, due_at, last_run_at, conversation_id) ON ai_staff_tasks TO salon_app;

-- +goose Down
DROP TABLE ai_staff_tasks;
REVOKE UPDATE (stopped_at, title) ON ai_conversations FROM salon_app;
ALTER TABLE ai_conversations DROP COLUMN stopped_at;
