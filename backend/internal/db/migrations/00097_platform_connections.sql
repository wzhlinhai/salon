-- +goose Up
-- 商家后台连接（工单 #559，ADR-0017）：门店在美团、点评商家后台上的登录态。
-- storage_state 是加密后的 Playwright storageState（"v1:" 加 base64，密钥来自部署配置，库里没有明文 cookie）；
-- 只有已连接时才有它，要重新连接时清空，断开连接则整行删掉。每个门店每个平台至多一行。
CREATE TABLE platform_connections (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 platform text NOT NULL CHECK (platform IN ('meituan', 'dianping')),
 status text NOT NULL CHECK (status IN ('connected', 'needs_reconnect')),
 storage_state text,
 connected_at timestamptz NOT NULL,
 last_ok_at timestamptz,
 PRIMARY KEY (store_id, platform),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 CHECK ((status = 'connected') = (storage_state IS NOT NULL))
);
ALTER TABLE platform_connections ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON platform_connections
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON platform_connections TO salon_app;

-- 登录会话：店主正在远程登录的浏览器会话，id 就是浏览器服务里的会话号。只有发起它的员工在发起它的门店能用；
-- 10 分钟没动静就关（last_active_at 是最后一次动静）。
CREATE TABLE platform_login_sessions (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 platform text NOT NULL CHECK (platform IN ('meituan', 'dianping')),
 staff_id uuid NOT NULL,
 created_at timestamptz NOT NULL,
 last_active_at timestamptz NOT NULL,
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, staff_id) REFERENCES staff (tenant_id, id)
);
CREATE INDEX platform_login_sessions_store ON platform_login_sessions (store_id, platform);
ALTER TABLE platform_login_sessions ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON platform_login_sessions
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON platform_login_sessions TO salon_app;

-- +goose Down
DROP TABLE platform_login_sessions;
DROP TABLE platform_connections;
