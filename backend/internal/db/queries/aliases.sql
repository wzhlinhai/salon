-- name: LockAliases :exec
-- 同一门店同一种实体的别名改动串行：先查重名再写，不让两个人同时占同一个叫法。
SELECT pg_advisory_xact_lock(hashtextextended('aliases:' || sqlc.arg(store_id)::uuid::text || ':' || sqlc.arg(kind)::text, 0));

-- name: ListAliases :many
-- 本门店一批实体各自的别名，按加入先后。entity_id 是顾客、项目或员工的编号，由 kind 决定。
SELECT coalesce(customer_id, item_id, staff_id)::uuid AS entity_id, alias
FROM aliases
WHERE store_id = sqlc.arg(store_id)
  AND kind = sqlc.arg(kind)::text
  AND coalesce(customer_id, item_id, staff_id) = ANY(sqlc.arg(entity_ids)::uuid[])
ORDER BY created_at, id;

-- name: FindAliasHolder :one
-- 本门店这种实体里谁已经用了这个别名（不分大小写）；没有则无行。
SELECT coalesce(customer_id, item_id, staff_id)::uuid AS entity_id
FROM aliases
WHERE store_id = sqlc.arg(store_id) AND kind = sqlc.arg(kind)::text AND lower(alias) = lower(sqlc.arg(alias)::text);

-- name: InsertAlias :exec
INSERT INTO aliases (tenant_id, store_id, kind, customer_id, item_id, staff_id, alias)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(kind), sqlc.narg(customer_id), sqlc.narg(item_id), sqlc.narg(staff_id), sqlc.arg(alias));

-- name: DeleteAliases :exec
DELETE FROM aliases
WHERE store_id = sqlc.arg(store_id)
  AND kind = sqlc.arg(kind)::text
  AND coalesce(customer_id, item_id, staff_id) = sqlc.arg(entity_id)::uuid
  AND alias = ANY(sqlc.arg(removed)::text[]);

-- name: MergedCustomerAliasesExceedLimit :one
-- 合并顾客会改挂租户内所有门店的别名，按门店分别检查上限，不读取别名内容。
SELECT EXISTS (
    SELECT 1 FROM aliases
    WHERE kind = 'customer' AND customer_id = ANY(sqlc.arg(customer_ids)::uuid[])
    GROUP BY store_id
    HAVING count(*) > sqlc.arg(max_aliases)::int
);

-- name: MergeCustomerAliases :exec
-- 合并顾客：被合并顾客的别名归到保留顾客（别名在门店里本来就唯一，不会撞）。
UPDATE aliases SET customer_id = sqlc.arg(keep_id) WHERE kind = 'customer' AND customer_id = sqlc.arg(merged_id);

-- name: ResolveEntityByName :many
-- 按叫法找本店顾客、项目或员工（名称或别名，包含匹配，不分大小写）；已合并的顾客不返回。exact 表示整个叫法完全相同。
SELECT c.id, coalesce(c.name, '')::text AS name, ''::text AS alias, lower(c.name) = lower(sqlc.arg(term)::text) AS exact, true::boolean AS active
FROM customers c
WHERE sqlc.arg(kind)::text = 'customer' AND c.store_id = sqlc.arg(store_id) AND c.merged_into IS NULL AND c.name IS NOT NULL
  AND strpos(lower(c.name), lower(sqlc.arg(term)::text)) > 0
UNION ALL
SELECT c.id, coalesce(c.name, '')::text, a.alias, lower(a.alias) = lower(sqlc.arg(term)::text), true::boolean
FROM aliases a JOIN customers c ON c.id = a.customer_id
WHERE sqlc.arg(kind)::text = 'customer' AND a.store_id = sqlc.arg(store_id) AND a.kind = 'customer' AND c.store_id = a.store_id AND c.merged_into IS NULL
  AND strpos(lower(a.alias), lower(sqlc.arg(term)::text)) > 0
UNION ALL
SELECT i.id, i.name, ''::text, lower(i.name) = lower(sqlc.arg(term)::text), i.active
FROM items i
WHERE sqlc.arg(kind)::text = 'item' AND i.store_id = sqlc.arg(store_id) AND strpos(lower(i.name), lower(sqlc.arg(term)::text)) > 0
UNION ALL
SELECT i.id, i.name, a.alias, lower(a.alias) = lower(sqlc.arg(term)::text), i.active
FROM aliases a JOIN items i ON i.id = a.item_id
WHERE sqlc.arg(kind)::text = 'item' AND a.store_id = sqlc.arg(store_id) AND a.kind = 'item' AND i.store_id = a.store_id
  AND strpos(lower(a.alias), lower(sqlc.arg(term)::text)) > 0
UNION ALL
SELECT s.id, s.name, ''::text, lower(s.name) = lower(sqlc.arg(term)::text), s.active
FROM staff s
WHERE sqlc.arg(kind)::text = 'staff' AND s.store_id = sqlc.arg(store_id) AND strpos(lower(s.name), lower(sqlc.arg(term)::text)) > 0
UNION ALL
SELECT s.id, s.name, a.alias, lower(a.alias) = lower(sqlc.arg(term)::text), s.active
FROM aliases a JOIN staff s ON s.id = a.staff_id
WHERE sqlc.arg(kind)::text = 'staff' AND a.store_id = sqlc.arg(store_id) AND a.kind = 'staff' AND s.store_id = a.store_id
  AND strpos(lower(a.alias), lower(sqlc.arg(term)::text)) > 0;

-- name: ListStaffNames :many
-- 本店全部员工的姓名和别名（含已停用）：去标识把它们当本店员工，不打码。
SELECT s.name FROM staff s WHERE s.store_id = sqlc.arg(store_id)
UNION
SELECT a.alias FROM aliases a WHERE a.store_id = sqlc.arg(store_id) AND a.kind = 'staff';

-- name: ListCustomerAliasesByIDs :many
-- 这些顾客的全部别名（本店）：去标识把别名当顾客姓名换成代号。
SELECT customer_id::uuid AS customer_id, alias FROM aliases
WHERE store_id = sqlc.arg(store_id) AND kind = 'customer' AND customer_id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY created_at, id;

-- name: ListCustomersAliasedInText :many
-- 本店顾客的别名（至少两个字）出现在这段文字里的顾客：去标识靠它给只用别名提到的顾客分配代号。
SELECT a.customer_id::uuid AS customer_id, a.alias
FROM aliases a
WHERE a.store_id = sqlc.arg(store_id) AND a.kind = 'customer'
  AND char_length(a.alias) >= 2
  AND strpos(sqlc.arg(body)::text, a.alias) > 0;
