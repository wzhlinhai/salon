-- +goose Up
-- AI 直接执行低风险操作（工单 #644，ADR-0014）：员工在自己的对话里说要改，AI 经分类器放行后直接改，并留下这张记录用来撤回。
-- 一行是一次直接执行：操作名、参数、结果、撤回要用的原值和反向操作的参数、对话和消息、执行人、分类器的判断；撤回后记撤回时间和撤回人。
-- 对话和消息不加外键：员工撤回自己的话或删会话时，已经改了的数据和这条记录都要留着。
CREATE TABLE ai_direct_actions (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 staff_id uuid NOT NULL,
 operation text NOT NULL CHECK (btrim(operation) <> ''),
 input jsonb NOT NULL,
 output jsonb NOT NULL,
 before jsonb,
 -- 执行完马上读出的对象状态指纹：撤回前再读一次，不一致说明执行之后又被改过。
 after jsonb,
 inverse_operation text NOT NULL CHECK (btrim(inverse_operation) <> ''),
 inverse_params jsonb NOT NULL,
 summary text NOT NULL CHECK (btrim(summary) <> ''),
 conversation_id uuid,
 message_id uuid,
 run_id uuid,
 verdict jsonb NOT NULL,
 business_day date NOT NULL,
 executed_at timestamptz NOT NULL,
 undone_at timestamptz,
 undone_by uuid,
 CHECK ((undone_at IS NULL) = (undone_by IS NULL)),
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, staff_id) REFERENCES staff (tenant_id, id),
 FOREIGN KEY (tenant_id, undone_by) REFERENCES staff (tenant_id, id)
);
CREATE INDEX ai_direct_actions_message ON ai_direct_actions (store_id, conversation_id, executed_at);
ALTER TABLE ai_direct_actions ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_direct_actions
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_direct_actions TO salon_app;
GRANT UPDATE (message_id, undone_at, undone_by) ON ai_direct_actions TO salon_app;

ALTER TABLE audit_log DROP CONSTRAINT audit_log_target_kind_check,
 ADD CONSTRAINT audit_log_target_kind_check CHECK (target_kind IN ('customer','staff','role','customer_source','item','item_category','card_type','card','card_upgrade_rule','order','red_packet','debt','commission_scheme','base_salary','payroll_adjustment','payroll_month','shift','staff_shift','punch','attendance_approval','collection','coupon_redemption','import_batch','data_export','rotation_queue','groupbuy_deal','groupbuy_settlement','appointment','appointment_block','day_close','closing','aftersale','ai_reminder_rule','ai_direct_action'));

-- +goose Down
DELETE FROM audit_log WHERE target_kind = 'ai_direct_action';
ALTER TABLE audit_log DROP CONSTRAINT audit_log_target_kind_check,
 ADD CONSTRAINT audit_log_target_kind_check CHECK (target_kind IN ('customer','staff','role','customer_source','item','item_category','card_type','card','card_upgrade_rule','order','red_packet','debt','commission_scheme','base_salary','payroll_adjustment','payroll_month','shift','staff_shift','punch','attendance_approval','collection','coupon_redemption','import_batch','data_export','rotation_queue','groupbuy_deal','groupbuy_settlement','appointment','appointment_block','day_close','closing','aftersale','ai_reminder_rule'));
DROP TABLE ai_direct_actions;
