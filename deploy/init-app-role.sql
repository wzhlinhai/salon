-- 创建或更新低权限应用运行角色（#731）。
-- 使用示例（以 postgres/salon 属主连接执行）：
--   psql "$MIGRATE_DATABASE_URL" -v app_user=salon_runtime -v app_password='...' -f deploy/init-app-role.sql
--
-- 该角色既不是 superuser 也没有 BYPASSRLS，仅允许加入 salon_app 角色执行业务操作。

\set ON_ERROR_STOP on

SELECT format(
  'CREATE ROLE %I LOGIN PASSWORD %L NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION',
  :'app_user',
  :'app_password'
)
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = :'app_user')
\gexec

SELECT format(
  'ALTER ROLE %I LOGIN PASSWORD %L NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION',
  :'app_user',
  :'app_password'
)
\gexec

SELECT format('GRANT salon_app TO %I', :'app_user')
\gexec

SELECT format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), :'app_user')
\gexec

SELECT format('GRANT USAGE ON SCHEMA public TO %I', :'app_user')
\gexec
