-- +goose Up
-- 草稿结果送回起草方（工单 #486、#487）：员工对话里起的草稿过期、提醒带出的草稿确认/拒绝/过期，各记一行。
-- 一张草稿同一种结果只有一行（draft_id, outcome 唯一）：重复通知靠它去重，不会送两次。
-- 提醒带出的草稿：note 是下次这位员工的 AI 在同一对象（subject）上跑员工收件箱运行时放进模型输入的那句话，
--   delivered_at 为空表示还没带过，带进一次运行并保存后记上时刻；它不是收件箱事件，所以写它不会让 worker 去调模型。
-- 员工对话里起的草稿过期：note 已直接写进对话，行里记 delivered_at 只为去重，subject 是那个会话。
CREATE TABLE ai_draft_feedback (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 draft_id uuid NOT NULL,
 outcome text NOT NULL CHECK (outcome IN ('confirmed','rejected','expired')),
 inbox_id uuid NOT NULL,
 subject_kind text NOT NULL CHECK (subject_kind <> ''),
 subject_id uuid NOT NULL,
 note text NOT NULL CHECK (note <> ''),
 created_at timestamptz NOT NULL,
 delivered_at timestamptz,
 UNIQUE (tenant_id, store_id, id),
 UNIQUE (draft_id, outcome),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id, draft_id) REFERENCES ai_drafts (tenant_id, store_id, id),
 FOREIGN KEY (tenant_id, store_id, inbox_id) REFERENCES ai_inboxes (tenant_id, store_id, id)
);
CREATE INDEX ai_draft_feedback_pending ON ai_draft_feedback (inbox_id, subject_kind, subject_id, created_at, id) WHERE delivered_at IS NULL;
ALTER TABLE ai_draft_feedback ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_draft_feedback
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_draft_feedback TO salon_app;
GRANT UPDATE (delivered_at) ON ai_draft_feedback TO salon_app;

-- +goose Down
DROP TABLE ai_draft_feedback;
