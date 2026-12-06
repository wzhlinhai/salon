-- +goose Up
-- AI 浏览商家后台的每日页数（工单 #560，ADR-0017）：本店每个营业日 AI 一共打开了多少个页面，超过门店设置 ai_browse_daily_pages 就不再打开，
-- 避免触发平台风控。每个门店每个营业日一行，按原子自增计数。
CREATE TABLE ai_browse_pages (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 business_date date NOT NULL,
 pages integer NOT NULL CHECK (pages > 0),
 PRIMARY KEY (store_id, business_date),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
ALTER TABLE ai_browse_pages ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_browse_pages
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE ON ai_browse_pages TO salon_app;

-- +goose Down
DROP TABLE ai_browse_pages;
