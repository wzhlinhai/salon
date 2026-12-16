-- name: ListPlatformConnections :many
-- 本店各平台的连接状态；不取登录态密文。
SELECT platform, status, connected_at, last_ok_at
FROM platform_connections
WHERE store_id = sqlc.arg(store_id)
ORDER BY platform;

-- name: GetPlatformConnectionState :one
-- 运行时取用：状态和登录态密文（没连接时没有行，要重新连接时密文为空）。
SELECT status, storage_state, connected_at, last_ok_at
FROM platform_connections
WHERE store_id = sqlc.arg(store_id) AND platform = sqlc.arg(platform);

-- name: UpsertPlatformConnection :one
-- 完成连接：存下新的登录态，状态变成已连接；重新连接时覆盖原来那一行。
INSERT INTO platform_connections (tenant_id, store_id, platform, status, storage_state, connected_at, last_ok_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(platform), 'connected', sqlc.arg(storage_state), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (store_id, platform) DO UPDATE
SET status = 'connected', storage_state = EXCLUDED.storage_state, connected_at = EXCLUDED.connected_at, last_ok_at = EXCLUDED.last_ok_at
RETURNING platform, status, connected_at, last_ok_at;

-- name: UpdatePlatformConnectionState :execrows
-- 运行结束时刷新登录态，或发现跳回登录页时标成要重新连接并清空失效登录态；只改取用时的那一次连接。
UPDATE platform_connections
SET status = sqlc.arg(status),
    storage_state = sqlc.narg(storage_state),
    last_ok_at = COALESCE(sqlc.narg(last_ok_at), last_ok_at)
WHERE store_id = sqlc.arg(store_id) AND platform = sqlc.arg(platform) AND status = 'connected' AND connected_at = sqlc.arg(connected_at);

-- name: DeletePlatformConnection :execrows
-- 断开连接：整行删掉，登录态随之清空。
DELETE FROM platform_connections WHERE store_id = sqlc.arg(store_id) AND platform = sqlc.arg(platform);

-- name: InsertPlatformLoginSession :exec
INSERT INTO platform_login_sessions (tenant_id, store_id, id, platform, staff_id, created_at, last_active_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(id), sqlc.arg(platform), sqlc.arg(staff_id), sqlc.arg(now), sqlc.arg(now));

-- name: GetPlatformLoginSession :one
SELECT platform, staff_id, created_at, last_active_at
FROM platform_login_sessions
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id);

-- name: TouchPlatformLoginSession :exec
UPDATE platform_login_sessions SET last_active_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id);

-- name: DeletePlatformLoginSessions :many
-- 按会话编号、平台或过期时间删除登录会话，返回会话号让调用者去关浏览器里的那一份。
DELETE FROM platform_login_sessions
WHERE store_id = sqlc.arg(store_id)
  AND (sqlc.narg(id)::uuid IS NULL OR id = sqlc.narg(id))
  AND (sqlc.narg(platform)::text IS NULL OR platform = sqlc.narg(platform))
  AND (sqlc.narg(cutoff)::timestamptz IS NULL OR last_active_at <= sqlc.narg(cutoff) OR created_at <= sqlc.narg(created_cutoff))
RETURNING id;

-- name: LockPlatformLogin :exec
-- 同一门店同一平台的开始连接排队：事务结束时释放。
SELECT pg_advisory_xact_lock(hashtextextended(
  CAST(sqlc.arg(store_id)::uuid AS text) || '/platform_login/' || sqlc.arg(platform)::text, 0));
