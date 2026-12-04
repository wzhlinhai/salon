-- name: CreateOrder :one
INSERT INTO orders (tenant_id,store_id,customer_id,gender,designated,settings_snapshot_id,business_date,opened_by,backfill,opened_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING *;

-- name: LockOrder :one
SELECT * FROM orders WHERE store_id=$1 AND id=$2 FOR NO KEY UPDATE;

-- name: GetOrder :one
SELECT * FROM orders WHERE store_id=$1 AND id=$2;

-- name: ListOpenOrders :many
SELECT * FROM orders WHERE store_id=$1 AND status='open' ORDER BY opened_at,id;

-- name: ListOrdersByDate :many
SELECT * FROM orders
WHERE store_id = sqlc.arg(store_id)
 AND business_date = sqlc.arg(business_date)
 AND status IN ('paid','voided')
 AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status))
 AND (sqlc.narg(customer_id)::uuid IS NULL OR customer_id = sqlc.narg(customer_id))
ORDER BY opened_at DESC, id DESC
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountOrdersByDate :one
SELECT count(*) FROM orders
WHERE store_id = sqlc.arg(store_id)
 AND business_date = sqlc.arg(business_date)
 AND status IN ('paid','voided')
 AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status))
 AND (sqlc.narg(customer_id)::uuid IS NULL OR customer_id = sqlc.narg(customer_id));

-- name: CreateOrderItem :one
INSERT INTO order_items (tenant_id,store_id,order_id,item_id,item_name,price,price_source,level_id,added_by,item_kind,labor_fee_amount,labor_fee_percent,category_id,category_ratio,added_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) RETURNING *;

-- name: AddOrderItemPosition :exec
INSERT INTO order_item_positions (tenant_id,store_id,order_item_id,slot,position_id,required,staff_id,share_percent)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8);

-- name: ListOrderItems :many
SELECT oi.* FROM order_items oi
WHERE oi.store_id=$1 AND oi.order_id=ANY(sqlc.arg(order_ids)::uuid[]) ORDER BY oi.added_at,oi.id;

-- name: ListOrderItemPositions :many
SELECT * FROM order_item_positions WHERE store_id=$1 AND order_item_id=ANY(sqlc.arg(item_ids)::uuid[]) ORDER BY order_item_id,slot;

-- name: MergeCustomerOrders :exec
WITH locked AS MATERIALIZED (
 SELECT o.id FROM orders o WHERE o.customer_id=sqlc.arg(merged_id) ORDER BY o.id FOR NO KEY UPDATE
)
UPDATE orders o SET customer_id=sqlc.arg(keep_id) WHERE o.id IN (SELECT id FROM locked);

-- name: GetOrderItem :one
SELECT * FROM order_items WHERE store_id=$1 AND order_id=$2 AND id=$3;

-- name: OrderInvolvesStaff :one
SELECT EXISTS (
 SELECT 1 FROM orders o WHERE o.store_id=$1 AND o.id=$2 AND
 (o.opened_by=sqlc.arg(staff_id) OR EXISTS (
  SELECT 1 FROM order_items i JOIN order_item_positions p ON p.order_item_id=i.id
  WHERE i.store_id=o.store_id AND i.order_id=o.id AND p.staff_id=sqlc.arg(staff_id)
 ))
)::boolean;

-- name: RemoveOrderItem :exec
UPDATE order_items SET removed_at=clock_timestamp(), removed_by=$2 WHERE id=$1;

-- name: SetOrderItemStaff :exec
UPDATE order_item_positions SET staff_id=$3 WHERE order_item_id=$1 AND slot=$2;

-- name: RequoteOrderItem :exec
UPDATE order_items SET price=$2, price_source=$3, level_id=$4 WHERE id=$1;

-- name: RepriceOrderItem :exec
UPDATE order_items SET price=$2, price_source='manual', level_id=NULL, reprice_reason=$3 WHERE id=$1;

-- name: MoveMergedOrderItems :exec
UPDATE order_items SET order_id=sqlc.arg(order_id)
WHERE store_id=sqlc.arg(store_id) AND order_id=ANY(sqlc.arg(merged_order_ids)::uuid[]);

-- name: MarkOrderMerged :exec
UPDATE orders SET status='merged', merged_into=sqlc.arg(merged_into) WHERE store_id=sqlc.arg(store_id) AND id=sqlc.arg(id);

-- name: CreateCheckout :one
INSERT INTO checkouts (tenant_id,store_id,business_date,checked_out_by,at)
VALUES ($1,$2,$3,$4,$5) RETURNING *;


-- name: ListOrderPayments :many
SELECT p.*, d.id AS debt_id, (-l.principal_delta)::numeric AS principal, (-l.bonus_delta)::numeric AS bonus, c.item_id AS count_item_id, (-COALESCE(c.paid_delta,0))::int AS paid, (-COALESCE(c.gift_delta,0))::int AS gift, ci.unit_price::numeric AS count_unit_price, ct.name AS card_name
FROM order_payments p LEFT JOIN card_ledger l ON l.id = p.card_ledger_id
LEFT JOIN card_count_ledger c ON c.id = p.card_count_ledger_id
LEFT JOIN card_items ci ON ci.card_id=p.card_id AND ci.item_id=c.item_id
LEFT JOIN cards card ON card.tenant_id=p.tenant_id AND card.id=p.card_id
LEFT JOIN card_types ct ON ct.tenant_id=card.tenant_id AND ct.id=card.card_type_id
LEFT JOIN debts d ON d.order_payment_id=p.id
WHERE p.store_id=$1 AND p.order_id=ANY(sqlc.arg(order_ids)::uuid[]) ORDER BY p.id;

-- name: ListCustomerOrders :many
SELECT o.* FROM orders o
WHERE o.store_id=sqlc.arg(store_id) AND o.customer_id=sqlc.arg(customer_id)
 AND o.status IN ('paid','voided')
 AND (sqlc.narg(before_id)::uuid IS NULL OR (o.opened_at,o.id) < (SELECT opened_at,id FROM orders WHERE id=sqlc.narg(before_id) AND store_id=sqlc.arg(store_id)))
ORDER BY o.opened_at DESC,o.id DESC LIMIT sqlc.arg(row_limit);

-- name: MarkOrderPaid :exec
UPDATE orders SET status='paid', checkout_id=sqlc.arg(checkout_id) WHERE store_id=sqlc.arg(store_id) AND id=sqlc.arg(id);

-- name: CheckoutOrderItem :exec
UPDATE order_items SET price=$2,price_source=$3,level_id=$4,card_type_id=$5,discount=$6 WHERE id=$1;

-- name: CreateOrderVoid :one
INSERT INTO order_voids (tenant_id,store_id,order_id,reason,business_date,voided_by)
VALUES ($1,$2,$3,$4,$5,$6) RETURNING *;

-- name: MarkOrderVoided :exec
UPDATE orders SET status='voided' WHERE store_id=$1 AND id=$2;

-- name: CreateOrderStaffChange :one
INSERT INTO order_staff_changes (tenant_id,store_id,order_id,order_item_id,business_date,before_staff,after_staff,changed_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING *;

-- name: ListOrderStaffChanges :many
SELECT * FROM order_staff_changes WHERE store_id=$1 AND order_id=ANY(sqlc.arg(order_ids)::uuid[]) ORDER BY created_at,id;

-- name: HasBlockingAftersale :one
SELECT EXISTS(
 SELECT 1 FROM aftersales WHERE store_id=sqlc.arg(store_id) AND order_id=sqlc.arg(order_id) AND status IN ('pending','approved')
)::boolean AS exists;

-- name: ListOrderVoids :many
SELECT * FROM order_voids WHERE store_id=$1 AND order_id=ANY(sqlc.arg(order_ids)::uuid[]);

-- name: GetCheckout :one
SELECT * FROM checkouts WHERE store_id=$1 AND id=$2;

-- name: ListCheckoutOrders :many
SELECT * FROM orders WHERE store_id=$1 AND checkout_id=$2 ORDER BY id;

-- name: ListCheckoutCardBalances :many
SELECT p.card_id, card.customer_id, l.principal_after, l.bonus_after, l.at
FROM order_payments p
JOIN cards card ON card.tenant_id=p.tenant_id AND card.id=p.card_id
JOIN card_ledger l ON l.tenant_id=p.tenant_id AND l.id=p.card_ledger_id
WHERE p.store_id=$1 AND p.checkout_id=$2 AND p.method='card'
ORDER BY p.card_id, l.at DESC, l.id DESC;

-- name: ListCheckoutCountBalances :many
SELECT p.card_id, card.customer_id, c.item_id, i.name AS item_name, c.paid_after, c.gift_after, c.at
FROM order_payments p
JOIN cards card ON card.tenant_id=p.tenant_id AND card.id=p.card_id
JOIN card_count_ledger c ON c.tenant_id=p.tenant_id AND c.id=p.card_count_ledger_id
JOIN items i ON i.tenant_id=c.tenant_id AND i.id=c.item_id
WHERE p.store_id=$1 AND p.checkout_id=$2 AND p.method='count'
ORDER BY p.card_id, c.item_id, c.at DESC, c.id DESC;
