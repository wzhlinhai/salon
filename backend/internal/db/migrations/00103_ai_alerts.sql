-- +goose Up
-- AI 关键指标告警（工单 #638）：每小时检查一次的周期定时器要 repeat = 'hourly'；
-- 每家门店每项指标一行状态：是否处在告警中，和第几次告警（提醒的对象编号由它算出，恢复后再超阈值就是新的一次）。
-- 只存状态，不存指标的数值和文字。
ALTER TABLE ai_timers DROP CONSTRAINT ai_timers_repeat_check;
ALTER TABLE ai_timers ADD CONSTRAINT ai_timers_repeat_check CHECK (repeat IS NULL OR repeat IN ('hourly','daily','weekly'));

CREATE TABLE ai_alert_states (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 metric text NOT NULL CHECK (btrim(metric) <> ''),
 active boolean NOT NULL,
 episode integer NOT NULL CHECK (episode >= 1),
 changed_at timestamptz NOT NULL,
 UNIQUE (tenant_id, id),
 UNIQUE (store_id, metric),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
ALTER TABLE ai_alert_states ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_alert_states
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_alert_states TO salon_app;
GRANT UPDATE (active, episode, changed_at) ON ai_alert_states TO salon_app;

-- +goose Down
DROP TABLE ai_alert_states;
DELETE FROM ai_timers WHERE repeat = 'hourly';
ALTER TABLE ai_timers DROP CONSTRAINT ai_timers_repeat_check;
ALTER TABLE ai_timers ADD CONSTRAINT ai_timers_repeat_check CHECK (repeat IS NULL OR repeat IN ('daily','weekly'));
