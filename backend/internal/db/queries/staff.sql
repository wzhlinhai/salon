-- CreateStaff 不写 self_bookable，RETURNING 只列 00053 之前的列：
-- 历史迁移测试会在旧版本 schema 上调用 staff.Bootstrap，引用新列会让旧库升级前失败。
-- 新建后需要开启自助预约时，由 create_staff 再调用 UpdateStaffProfile。
-- name: CreateStaff :one
INSERT INTO staff (tenant_id, store_id, name, number, level_id, position_id, login_account, password_hash)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id, tenant_id, store_id, name, number, level_id, position_id, login_account, password_hash, active, deactivated_at, created_at, token_version, failed_logins, locked_until;

-- name: GetStaff :one
SELECT * FROM staff WHERE id = $1;

-- name: LockStaff :one
SELECT * FROM staff WHERE id = $1 FOR UPDATE;

-- name: LockStaffNoKey :one
SELECT sqlc.embed(staff), COALESCE(locked_until > clock_timestamp(), false)::boolean AS locked
FROM staff WHERE id = $1 FOR NO KEY UPDATE;

-- name: ListStaff :many
SELECT * FROM staff WHERE store_id = $1 ORDER BY active DESC, number, id;

-- name: UpdateStaffProfile :one
UPDATE staff SET name = $2, number = $3, level_id = $4, position_id = $5, self_bookable = $6
WHERE id = $1
RETURNING *;

-- name: SetStaffLogin :execrows
UPDATE staff SET login_account = $2, password_hash = $3, token_version = token_version + 1, failed_logins = 0, locked_until = NULL WHERE id = $1;

-- name: SetStaffPassword :execrows
UPDATE staff SET password_hash = $2, token_version = token_version + 1 WHERE id = $1 AND login_account IS NOT NULL;

-- name: SetStaffActive :execrows
UPDATE staff
SET active = sqlc.arg(active)::boolean,
    deactivated_at = CASE WHEN sqlc.arg(active)::boolean THEN NULL ELSE now() END,
    token_version = CASE WHEN sqlc.arg(active)::boolean THEN token_version ELSE token_version + 1 END
WHERE id = sqlc.arg(id) AND active <> sqlc.arg(active)::boolean;

-- name: RecordFailedLogin :exec
UPDATE staff SET
    failed_logins = CASE WHEN failed_logins + 1 >= @threshold::integer THEN 0 ELSE failed_logins + 1 END,
    locked_until = CASE WHEN failed_logins + 1 >= @threshold::integer THEN clock_timestamp() + @lock_duration::interval ELSE locked_until END
WHERE id = @id;

-- name: ResetFailedLogins :exec
UPDATE staff SET failed_logins = 0 WHERE id = $1;

-- name: ShareStaffMany :many
SELECT * FROM staff WHERE id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY id FOR SHARE;

-- name: StaffNames :many
SELECT id, name FROM staff WHERE store_id = @store_id AND id = ANY(@ids::uuid[]);

-- name: StaffLevels :many
SELECT id, name, level_id FROM staff WHERE store_id = @store_id AND active AND id = ANY(@ids::uuid[]);

-- name: GetSelfBookableStaff :one
SELECT * FROM staff WHERE store_id = @store_id AND id = @id AND active AND self_bookable;

-- name: LockSelfBookableStaff :one
SELECT * FROM staff WHERE store_id = @store_id AND id = @id AND active AND self_bookable FOR SHARE;

-- name: ListSelfBookableStaff :many
SELECT s.id, s.name, l.name AS level_name
FROM staff s
LEFT JOIN levels l ON l.tenant_id = s.tenant_id AND l.id = s.level_id
WHERE s.store_id = @store_id AND s.active AND s.self_bookable
ORDER BY s.number, s.id;
