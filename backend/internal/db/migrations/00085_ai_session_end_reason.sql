-- +goose Up
-- 运行的结束原因（工单 #495）：每个会话记最近一次运行是怎么结束的，后台「AI 运行记录」按它看护栏有没有起作用。
-- natural 是正常结束（finish、等待、自然停下）；wrap_up_time、wrap_up_loop、wrap_up_budget 是进了软收尾（时间快到了、同样的查询在打转、花费预算用完）后正常结束；
-- deadline 是撞上运行期限被中止；failed 是其他失败。旧会话为空；每次运行结束覆盖一次，所以是最近一次运行的结果。
ALTER TABLE ai_sessions ADD COLUMN end_reason text
 CHECK (end_reason IN ('natural', 'wrap_up_time', 'wrap_up_loop', 'wrap_up_budget', 'deadline', 'failed'));
GRANT UPDATE (end_reason) ON ai_sessions TO salon_app;

-- 每次运行的结束原因：会话上的 end_reason 只留最近一次，后台「每天各种结束原因有几次」要按每次运行数，所以每次运行结束另记一行。
-- 一行是一次运行（含失败和可重试的失败）；随会话一起删；应用角色只能查和插。
CREATE TABLE ai_run_ends (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 inbox_id uuid NOT NULL,
 session_id uuid NOT NULL,
 end_reason text NOT NULL CHECK (end_reason IN ('natural', 'wrap_up_time', 'wrap_up_loop', 'wrap_up_budget', 'deadline', 'failed')),
 ended_at timestamptz NOT NULL,
 UNIQUE (tenant_id, store_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, inbox_id) REFERENCES ai_inboxes (tenant_id, store_id, id),
 FOREIGN KEY (tenant_id, store_id, session_id) REFERENCES ai_sessions (tenant_id, store_id, id) ON DELETE CASCADE
);
CREATE INDEX ai_run_ends_inbox_ended ON ai_run_ends (store_id, inbox_id, ended_at);
ALTER TABLE ai_run_ends ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_run_ends
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_run_ends TO salon_app;

-- +goose Down
DROP TABLE ai_run_ends;
REVOKE UPDATE (end_reason) ON ai_sessions FROM salon_app;
ALTER TABLE ai_sessions DROP COLUMN end_reason;
