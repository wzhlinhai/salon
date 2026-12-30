-- name: CountUnidentifiedOrders :one
SELECT count(*)::bigint
FROM orders o
JOIN customers cu ON cu.tenant_id=o.tenant_id AND cu.id=o.customer_id
WHERE o.store_id=sqlc.arg(store_id) AND o.status='paid' AND cu.phone IS NULL
  AND (sqlc.narg(responsible_staff_id)::uuid IS NULL OR cu.responsible_staff_id=sqlc.narg(responsible_staff_id))
  AND (sqlc.narg(self_id)::uuid IS NULL OR cu.responsible_staff_id=sqlc.narg(self_id));

-- name: ListUnidentifiedOrders :many
-- 先取出这一页的单，再按单取项目、员工和团购，不为整张表算明细。
WITH page AS MATERIALIZED (
  SELECT o.id,o.customer_id,o.business_date,o.opened_at,o.gender
  FROM orders o
  JOIN customers cu ON cu.tenant_id=o.tenant_id AND cu.id=o.customer_id
  WHERE o.store_id=sqlc.arg(store_id) AND o.status='paid' AND cu.phone IS NULL
    AND (sqlc.narg(responsible_staff_id)::uuid IS NULL OR cu.responsible_staff_id=sqlc.narg(responsible_staff_id))
    AND (sqlc.narg(self_id)::uuid IS NULL OR cu.responsible_staff_id=sqlc.narg(self_id))
  ORDER BY o.business_date DESC,o.opened_at DESC,o.id DESC
  LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset)
)
SELECT p.id,p.customer_id,p.business_date,p.opened_at,p.gender,
       ARRAY(SELECT oi.item_name FROM order_items oi
             WHERE oi.store_id=sqlc.arg(store_id) AND oi.order_id=p.id AND oi.removed_at IS NULL
             ORDER BY oi.added_at,oi.id)::text[] AS item_names,
       ARRAY(SELECT s.name FROM order_items oi
             JOIN order_item_positions op ON op.store_id=oi.store_id AND op.order_item_id=oi.id
             JOIN staff s ON s.id=op.staff_id
             WHERE oi.store_id=sqlc.arg(store_id) AND oi.order_id=p.id AND oi.removed_at IS NULL
             GROUP BY s.id,s.name ORDER BY min(op.slot),s.name,s.id)::text[] AS staff_names,
       COALESCE((SELECT sum(oi.price-oi.discount) FROM order_items oi
                 WHERE oi.store_id=sqlc.arg(store_id) AND oi.order_id=p.id AND oi.removed_at IS NULL),0)::text AS amount,
       EXISTS (SELECT 1 FROM coupon_redemptions r
               WHERE r.store_id=sqlc.arg(store_id) AND r.order_id=p.id AND r.status='redeemed') AS groupbuy
FROM page p
ORDER BY p.business_date DESC,p.opened_at DESC,p.id DESC;
