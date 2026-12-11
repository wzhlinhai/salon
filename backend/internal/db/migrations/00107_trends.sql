-- +goose Up
-- 美发热点追踪（工单 #641）：门店自己的关键词和公众号名单、每周采集的快照、采集的调用记录、每周简报。
-- 对外只发关键词和公众号名字；这些表里没有顾客和员工资料。外部来源的标题、摘要是外部文字，进门店 AI 前再限长加标记。

-- 关键词名单：每店最多 20 个（操作层限，见 internal/trends）。
CREATE TABLE trend_keywords (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 keyword text NOT NULL CHECK (btrim(keyword) <> '' AND char_length(keyword) <= 20),
 created_at timestamptz NOT NULL,
 UNIQUE (tenant_id, id),
 UNIQUE (store_id, keyword),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
ALTER TABLE trend_keywords ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON trend_keywords
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT, DELETE ON trend_keywords TO salon_app;

-- 公众号名单：每店最多 20 个。
CREATE TABLE trend_accounts (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 name text NOT NULL CHECK (btrim(name) <> '' AND char_length(name) <= 40),
 created_at timestamptz NOT NULL,
 UNIQUE (tenant_id, id),
 UNIQUE (store_id, name),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
ALTER TABLE trend_accounts ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON trend_accounts
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT, DELETE ON trend_accounts TO salon_app;

-- 每周快照：一个平台一个词一周一行；week_start 是该周的周一（门店所在时区的日期）。
-- top 是互动最高的几条（标题已限长、互动数、发布时间、链接）；platform_index 是来源自己给的指数，没有就空。
CREATE TABLE trend_snapshots (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 platform text NOT NULL CHECK (platform IN ('xiaohongshu','douyin')),
 keyword text NOT NULL CHECK (btrim(keyword) <> ''),
 week_start date NOT NULL,
 sample_count integer NOT NULL CHECK (sample_count >= 0),
 interaction_total bigint NOT NULL CHECK (interaction_total >= 0),
 interaction_median bigint NOT NULL CHECK (interaction_median >= 0),
 hot_count integer NOT NULL CHECK (hot_count >= 0 AND hot_count <= sample_count),
 platform_index bigint CHECK (platform_index IS NULL OR platform_index >= 0),
 top jsonb NOT NULL DEFAULT '[]'::jsonb,
 created_at timestamptz NOT NULL,
 UNIQUE (tenant_id, id),
 UNIQUE (store_id, platform, keyword, week_start),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
ALTER TABLE trend_snapshots ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON trend_snapshots
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON trend_snapshots TO salon_app;

-- 公众号文章：按名单取，同一篇（article_key，来源给的文章编号或链接）每店只存一次。
CREATE TABLE trend_articles (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 article_key text NOT NULL CHECK (btrim(article_key) <> ''),
 account text NOT NULL CHECK (btrim(account) <> ''),
 title text NOT NULL,
 summary text NOT NULL,
 url text NOT NULL,
 published_at timestamptz NOT NULL,
 week_start date NOT NULL,
 created_at timestamptz NOT NULL,
 UNIQUE (tenant_id, id),
 UNIQUE (store_id, article_key),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
ALTER TABLE trend_articles ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON trend_articles
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON trend_articles TO salon_app;

-- 调用记录：每次向来源发的一次请求一行，结果分成功、要重新登录、其他错误。
-- 本月调用次数上限、各平台状态（最近一次是不是要重新登录）和 #638 告警的失败次数都从这里算。
CREATE TABLE trend_calls (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 platform text NOT NULL CHECK (platform IN ('xiaohongshu','douyin','wechat')),
 kind text NOT NULL CHECK (kind IN ('keyword','account')),
 target text NOT NULL,
 outcome text NOT NULL CHECK (outcome IN ('ok','login_expired','error')),
 called_at timestamptz NOT NULL,
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
CREATE INDEX trend_calls_store_time ON trend_calls (store_id, called_at);
ALTER TABLE trend_calls ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON trend_calls
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON trend_calls TO salon_app;

-- 采集占位：每店每周一行，先占到的才采集；采完（含到月上限停下）记 finished_at。
-- 占位后超过一轮的总期限还没采完（进程中途退出）的，下一轮可以重新接手，只采本周还没调过的词。
CREATE TABLE trend_collections (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 week_start date NOT NULL,
 started_at timestamptz NOT NULL,
 finished_at timestamptz,
 UNIQUE (tenant_id, id),
 UNIQUE (store_id, week_start),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
ALTER TABLE trend_collections ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON trend_collections
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON trend_collections TO salon_app;
GRANT UPDATE (started_at, finished_at) ON trend_collections TO salon_app;

-- 每周简报：门店 AI 写，每店每周一份。
CREATE TABLE trend_briefs (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 week_start date NOT NULL,
 body text NOT NULL CHECK (btrim(body) <> ''),
 created_at timestamptz NOT NULL,
 UNIQUE (tenant_id, id),
 UNIQUE (store_id, week_start),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
ALTER TABLE trend_briefs ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON trend_briefs
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON trend_briefs TO salon_app;

ALTER TABLE audit_log DROP CONSTRAINT audit_log_target_kind_check,
 ADD CONSTRAINT audit_log_target_kind_check CHECK (target_kind IN ('customer','staff','role','customer_source','item','item_category','card_type','card','card_upgrade_rule','order','red_packet','debt','commission_scheme','base_salary','payroll_adjustment','payroll_month','shift','staff_shift','punch','attendance_approval','collection','coupon_redemption','import_batch','data_export','rotation_queue','groupbuy_deal','groupbuy_settlement','appointment','appointment_block','day_close','closing','aftersale','ai_reminder_rule','ai_direct_action','trend_keyword','trend_account'));

-- +goose Down
DELETE FROM audit_log WHERE target_kind IN ('trend_keyword','trend_account');
ALTER TABLE audit_log DROP CONSTRAINT audit_log_target_kind_check,
 ADD CONSTRAINT audit_log_target_kind_check CHECK (target_kind IN ('customer','staff','role','customer_source','item','item_category','card_type','card','card_upgrade_rule','order','red_packet','debt','commission_scheme','base_salary','payroll_adjustment','payroll_month','shift','staff_shift','punch','attendance_approval','collection','coupon_redemption','import_batch','data_export','rotation_queue','groupbuy_deal','groupbuy_settlement','appointment','appointment_block','day_close','closing','aftersale','ai_reminder_rule','ai_direct_action'));
DROP TABLE trend_briefs;
DROP TABLE trend_collections;
DROP TABLE trend_calls;
DROP TABLE trend_articles;
DROP TABLE trend_snapshots;
DROP TABLE trend_accounts;
DROP TABLE trend_keywords;
