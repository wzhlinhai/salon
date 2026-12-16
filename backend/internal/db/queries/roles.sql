-- name: CreateRole :one
INSERT INTO roles (tenant_id, store_id, name, is_owner) VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: LockRole :one
SELECT id FROM roles WHERE id = $1 AND store_id = $2 FOR UPDATE;

-- name: ListRoles :many
SELECT * FROM roles WHERE store_id = $1 ORDER BY is_owner DESC, created_at, id;

-- name: RenameRole :execrows
UPDATE roles SET name = $2 WHERE id = $1 AND NOT is_owner;

-- name: DeleteRole :execrows
DELETE FROM roles WHERE id = $1 AND NOT is_owner;

-- name: LockOwnerRole :one
SELECT id FROM roles WHERE store_id = $1 AND is_owner FOR NO KEY UPDATE;

-- name: ListRolePermissions :many
SELECT * FROM role_permissions WHERE role_id = ANY(@role_ids::uuid[]) ORDER BY role_id, permission;

-- DeleteRolePermission 只删除角色被收回的一项权限。
-- name: DeleteRolePermission :exec
DELETE FROM role_permissions WHERE role_id = $1 AND permission = $2;

-- UpsertRolePermission 新增或更新角色的权限配置（数据范围与时间窗口）。
-- name: UpsertRolePermission :exec
INSERT INTO role_permissions (tenant_id, store_id, role_id, permission, scope, window_days)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (role_id, permission) DO UPDATE SET scope = EXCLUDED.scope, window_days = EXCLUDED.window_days;

-- name: ListStaffRoles :many
SELECT r.* FROM roles r JOIN staff_roles sr ON sr.role_id = r.id
WHERE sr.staff_id = $1 ORDER BY r.is_owner DESC, r.created_at, r.id;

-- name: ListAllStaffRoles :many
SELECT sr.staff_id, sr.role_id FROM staff_roles sr WHERE sr.store_id = $1;

-- name: AddStaffRole :exec
INSERT INTO staff_roles (tenant_id, store_id, staff_id, role_id) VALUES ($1, $2, $3, $4);

-- DeleteStaffRoles 删除员工的一个指定角色或全部角色。
-- name: DeleteStaffRoles :exec
DELETE FROM staff_roles
WHERE staff_id = sqlc.arg(staff_id)
  AND (sqlc.narg(role_id)::uuid IS NULL OR role_id = sqlc.narg(role_id));

-- name: CountActiveOwners :one
SELECT count(*) FROM staff s
JOIN staff_roles sr ON sr.staff_id = s.id
JOIN roles r ON r.id = sr.role_id
WHERE r.store_id = $1 AND r.is_owner AND s.active;

-- name: ListRoleHolders :many
SELECT s.id, s.name FROM staff s JOIN staff_roles sr ON sr.staff_id = s.id
WHERE sr.store_id = $1 AND sr.role_id = $2
ORDER BY s.id;
