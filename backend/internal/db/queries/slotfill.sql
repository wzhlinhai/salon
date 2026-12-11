-- name: ListSlotCustomersByPhone :many
-- 槽位解析（工单 #615）：本店按完整手机号找顾客，已合并的不算。
SELECT * FROM customers
WHERE store_id = sqlc.arg(store_id) AND merged_into IS NULL AND phone = sqlc.arg(phone)::text
ORDER BY created_at, id;

-- name: ListSlotCustomersByLast4 :many
-- 槽位解析：本店按手机后四位找顾客，已合并的不算。
SELECT * FROM customers
WHERE store_id = sqlc.arg(store_id) AND merged_into IS NULL AND right(phone, 4) = sqlc.arg(last4)::text
ORDER BY created_at, id;

-- name: ListSlotStaff :many
-- 槽位解析：本店这些员工和他们的岗位名（没设岗位为空）。
SELECT s.id, s.name, s.active, coalesce(p.name, '')::text AS position_name
FROM staff s LEFT JOIN positions p ON p.id = s.position_id
WHERE s.store_id = sqlc.arg(store_id) AND s.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: ListSlotItemPositions :many
-- 槽位解析：这些项目的岗位和岗位名，按岗位号。
SELECT ip.item_id, ip.slot, ip.required, p.name AS position_name
FROM item_positions ip JOIN positions p ON p.id = ip.position_id
WHERE ip.store_id = sqlc.arg(store_id) AND ip.item_id = ANY(sqlc.arg(item_ids)::uuid[])
ORDER BY ip.item_id, ip.slot;

-- name: ListSlotActiveStaff :many
-- 槽位解析：本店在职员工和岗位名。员工在卡片上点完项目、这个项目却没说谁做时，列出来给员工点。
SELECT s.id, s.name, coalesce(p.name, '')::text AS position_name
FROM staff s LEFT JOIN positions p ON p.id = s.position_id
WHERE s.store_id = sqlc.arg(store_id) AND s.active
ORDER BY s.name, s.id;
