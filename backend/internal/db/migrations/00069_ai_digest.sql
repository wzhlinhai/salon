-- +goose Up
-- 门店 AI 第 2 步：当日/每周汇总。发件箱增加汇总归属；旧的 AI 提醒规则、运行和提醒表删除（ADR-0015）。

-- 删除已废弃的 ai_reminder_daily_cap 设置历史行。Down 只按 00065 重建表结构和 GRANT，
-- 不恢复这些历史行（没有备份表）；回滚后旧设置回到默认值。
DELETE FROM setting_changes WHERE key = 'ai_reminder_daily_cap';

ALTER TABLE ai_outbox ADD COLUMN digest_id uuid;
ALTER TABLE ai_outbox
 ADD CONSTRAINT ai_outbox_digest_fkey FOREIGN KEY (tenant_id, store_id, digest_id)
 REFERENCES ai_outbox (tenant_id, store_id, id);
ALTER TABLE ai_outbox
 ADD CONSTRAINT ai_outbox_digest_subject_check CHECK (subject_kind <> 'digest' OR digest_id IS NULL);
CREATE UNIQUE INDEX ai_outbox_digest_event_unique ON ai_outbox (tenant_id, store_id, subject_kind, subject_id)
 WHERE subject_kind = 'digest';
CREATE INDEX ai_outbox_digest ON ai_outbox (store_id, recipient_id, digest_id)
 WHERE digest_id IS NOT NULL;
GRANT UPDATE (tier, body, queued_at, status, sent_at, read_at, withdrawn_at, digest_id) ON ai_outbox TO salon_app;

DROP TABLE ai_reminders;
DROP TABLE ai_reminder_runs;
DROP TABLE ai_reminder_rules;

-- +goose Down
-- 只还原结构，不还原 Up 删除的 setting_changes 历史行。
CREATE TABLE ai_reminder_rules (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 rule_key text NOT NULL CHECK (rule_key <> ''),
 mode text NOT NULL CHECK (mode IN ('off','observe','on')),
 updated_by uuid NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE (tenant_id, id),
 UNIQUE (tenant_id, store_id, rule_key),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, updated_by) REFERENCES staff (tenant_id, id)
);
ALTER TABLE ai_reminder_rules ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_reminder_rules
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

CREATE TABLE ai_reminder_runs (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 rule_key text NOT NULL CHECK (rule_key <> ''),
 mode text NOT NULL CHECK (mode IN ('observe','on')),
 business_date date NOT NULL,
 status text NOT NULL CHECK (status IN ('no_match','done','error')),
 failures integer NOT NULL DEFAULT 0 CHECK (failures >= 0),
 last_error text,
 matched integer NOT NULL DEFAULT 0 CHECK (matched >= 0),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE (tenant_id, id),
 UNIQUE (tenant_id, store_id, rule_key, business_date, mode),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
CREATE INDEX ai_reminder_runs_range ON ai_reminder_runs (store_id, rule_key, business_date);
ALTER TABLE ai_reminder_runs ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_reminder_runs
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

CREATE TABLE ai_reminders (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 rule_key text NOT NULL CHECK (rule_key <> ''),
 rule_version integer NOT NULL CHECK (rule_version >= 1),
 mode text NOT NULL CHECK (mode IN ('observe','on')),
 recipient_staff_id uuid NOT NULL,
 subject_key text NOT NULL CHECK (subject_key <> ''),
 business_date date NOT NULL,
 urgent boolean NOT NULL DEFAULT false,
 facts jsonb NOT NULL,
 fallback_text text NOT NULL CHECK (fallback_text <> ''),
 ai_text text,
 outcome text NOT NULL CHECK (outcome IN ('emitted','deduped','cooldown','max_times','expired','daily_cap')),
 feedback text CHECK (feedback IS NULL OR feedback IN ('helpful','not_helpful')),
 feedback_by uuid,
 feedback_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK ((feedback IS NULL AND feedback_by IS NULL AND feedback_at IS NULL)
     OR (feedback IS NOT NULL AND feedback_by IS NOT NULL AND feedback_at IS NOT NULL)),
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, recipient_staff_id) REFERENCES staff (tenant_id, id),
 FOREIGN KEY (tenant_id, feedback_by) REFERENCES staff (tenant_id, id)
);
CREATE UNIQUE INDEX ai_reminders_emitted_unique ON ai_reminders
 (tenant_id, store_id, rule_key, mode, recipient_staff_id, subject_key, business_date)
 WHERE outcome = 'emitted';
CREATE INDEX ai_reminders_gate ON ai_reminders
 (store_id, rule_key, recipient_staff_id, subject_key, business_date, outcome);
CREATE INDEX ai_reminders_daily ON ai_reminders
 (store_id, recipient_staff_id, mode, business_date)
 WHERE outcome = 'emitted' AND NOT urgent;
CREATE INDEX ai_reminders_summary ON ai_reminders (store_id, rule_key, business_date, outcome);
ALTER TABLE ai_reminders ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_reminders
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

GRANT SELECT, INSERT ON ai_reminder_rules TO salon_app;
GRANT UPDATE (mode, updated_by, updated_at) ON ai_reminder_rules TO salon_app;
GRANT SELECT, INSERT ON ai_reminder_runs TO salon_app;
GRANT UPDATE (status, failures, last_error, matched, updated_at) ON ai_reminder_runs TO salon_app;
GRANT SELECT, INSERT ON ai_reminders TO salon_app;
GRANT UPDATE (ai_text, feedback, feedback_by, feedback_at) ON ai_reminders TO salon_app;

DROP INDEX ai_outbox_digest;
DROP INDEX ai_outbox_digest_event_unique;
ALTER TABLE ai_outbox DROP CONSTRAINT ai_outbox_digest_subject_check;
ALTER TABLE ai_outbox DROP CONSTRAINT ai_outbox_digest_fkey;
ALTER TABLE ai_outbox DROP COLUMN digest_id;
GRANT UPDATE (tier, body, queued_at, status, sent_at, read_at, withdrawn_at) ON ai_outbox TO salon_app;
