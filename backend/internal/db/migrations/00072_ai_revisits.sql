-- +goose Up
-- 门店 AI 骨架第 5 步 5b：回访清单。AI 每天给每位员工挑几位要回访的顾客并写好话术。

CREATE TABLE ai_revisits (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 business_date date NOT NULL,
 staff_id uuid NOT NULL,
 customer_id uuid NOT NULL,
 reason text NOT NULL CHECK (reason IN ('card_balance','lapsed')),
 script text NOT NULL CHECK (char_length(script) BETWEEN 1 AND 120),
 status text NOT NULL DEFAULT 'open' CHECK (status IN ('open','done','skipped')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 handled_at timestamptz,
 CHECK ((status = 'open') = (handled_at IS NULL)),
 UNIQUE (tenant_id, id),
 UNIQUE (tenant_id, store_id, business_date, customer_id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, staff_id) REFERENCES staff (tenant_id, id),
 FOREIGN KEY (tenant_id, customer_id) REFERENCES customers (tenant_id, id)
);
CREATE INDEX ai_revisits_staff_day ON ai_revisits (store_id, business_date, staff_id);
CREATE INDEX ai_revisits_customer ON ai_revisits (store_id, customer_id, business_date);
ALTER TABLE ai_revisits ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_revisits
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_revisits TO salon_app;
GRANT UPDATE (status, handled_at) ON ai_revisits TO salon_app;

-- +goose Down
DROP TABLE ai_revisits;
