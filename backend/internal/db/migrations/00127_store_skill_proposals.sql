-- +goose Up
-- 门店自定义 SOP 技能建议卡（#r3）：员工或 AI 提议沉淀为门店长期 SOP，必须经老板显式批准后才进入生效技能集。
-- 待审批、已驳回、已撤回、已替代、已停用的建议卡不生效；同一门店同一 slug 同时最多只有一条生效（approved）。
CREATE TABLE store_skill_proposals (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id uuid NOT NULL,
    store_id uuid NOT NULL,
    slug text NOT NULL CHECK (slug ~ '^[a-z][a-z0-9_]{1,63}$'),
    title text NOT NULL CHECK (char_length(btrim(title)) BETWEEN 1 AND 80),
    summary text NOT NULL CHECK (char_length(btrim(summary)) BETWEEN 1 AND 120),
    runs text[] NOT NULL CHECK (cardinality(runs) >= 1 AND runs <@ ARRAY['chat', 'staff', 'store']::text[]),
    body text NOT NULL CHECK (char_length(btrim(body)) BETWEEN 1 AND 1500),
    source_kind text NOT NULL CHECK (source_kind IN ('manual', 'ai_proposal')),
    source_note text NOT NULL DEFAULT '' CHECK (char_length(source_note) <= 200),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'withdrawn', 'superseded', 'disabled')),
    proposed_by uuid NOT NULL,
    proposed_at timestamptz NOT NULL DEFAULT now(),
    reviewed_by uuid,
    reviewed_at timestamptz,
    review_reason text NOT NULL DEFAULT '' CHECK (char_length(review_reason) <= 200),
    updated_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
    FOREIGN KEY (tenant_id, proposed_by) REFERENCES staff (tenant_id, id),
    FOREIGN KEY (tenant_id, reviewed_by) REFERENCES staff (tenant_id, id),
    CONSTRAINT store_skill_proposals_review_check CHECK (
        (status IN ('pending', 'withdrawn') AND reviewed_by IS NULL AND reviewed_at IS NULL)
        OR (status IN ('approved', 'rejected', 'superseded', 'disabled') AND reviewed_by IS NOT NULL AND reviewed_at IS NOT NULL)
    )
);

CREATE UNIQUE INDEX store_skill_proposals_one_approved_per_slug
    ON store_skill_proposals (store_id, slug)
    WHERE status = 'approved';

CREATE INDEX store_skill_proposals_store_status_idx
    ON store_skill_proposals (store_id, status, updated_at DESC);

ALTER TABLE store_skill_proposals ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON store_skill_proposals
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE ON store_skill_proposals TO salon_app;

ALTER TABLE audit_log DROP CONSTRAINT audit_log_target_kind_check,
    ADD CONSTRAINT audit_log_target_kind_check CHECK (target_kind IN ('customer','staff','role','customer_source','item','item_category','card_type','card','card_upgrade_rule','order','red_packet','debt','commission_scheme','base_salary','payroll_adjustment','payroll_month','shift','staff_shift','punch','attendance_approval','collection','coupon_redemption','import_batch','data_export','rotation_queue','groupbuy_deal','groupbuy_settlement','appointment','appointment_block','day_close','closing','aftersale','ai_reminder_rule','ai_direct_action','trend_keyword','trend_account','store_skill_proposal'));

-- +goose Down
DELETE FROM audit_log WHERE target_kind = 'store_skill_proposal';
ALTER TABLE audit_log DROP CONSTRAINT audit_log_target_kind_check,
    ADD CONSTRAINT audit_log_target_kind_check CHECK (target_kind IN ('customer','staff','role','customer_source','item','item_category','card_type','card','card_upgrade_rule','order','red_packet','debt','commission_scheme','base_salary','payroll_adjustment','payroll_month','shift','staff_shift','punch','attendance_approval','collection','coupon_redemption','import_batch','data_export','rotation_queue','groupbuy_deal','groupbuy_settlement','appointment','appointment_block','day_close','closing','aftersale','ai_reminder_rule','ai_direct_action','trend_keyword','trend_account'));
DROP TABLE store_skill_proposals;
