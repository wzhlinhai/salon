-- name: CreateDebt :one
INSERT INTO debts (tenant_id,store_id,customer_id,amount,business_date,order_id,order_payment_id,note,recorded_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING *;

-- name: LockDebt :one
SELECT * FROM debts WHERE store_id=$1 AND id=$2 FOR NO KEY UPDATE;

-- name: GetDebt :one
SELECT * FROM debts WHERE store_id=$1 AND id=$2;

-- name: ListCustomerDebts :many
SELECT * FROM debts WHERE store_id=$1 AND customer_id=$2 ORDER BY id DESC;

-- name: ListDebtRepayments :many
SELECT * FROM debt_repayments WHERE store_id=$1 AND debt_id=ANY(sqlc.arg(debt_ids)::uuid[]) ORDER BY id;

-- name: CreateDebtRepayment :exec
INSERT INTO debt_repayments (tenant_id,store_id,debt_id,amount,method,business_date,repaid_by)
VALUES ($1,$2,$3,$4,$5,$6,$7);

-- name: MergeCustomerDebts :exec
UPDATE debts SET customer_id=sqlc.arg(keep_id) WHERE customer_id=sqlc.arg(merged_id);

-- name: DebtSummary :many
SELECT (d.order_id IS NOT NULL)::boolean AS is_order,
 sum(d.amount)::text AS amount, sum(COALESCE(r.repaid,0))::text AS repaid,
 sum(d.amount-COALESCE(r.repaid,0))::text AS outstanding,
 count(*) FILTER (WHERE d.amount>COALESCE(r.repaid,0))::bigint AS outstanding_count
FROM debts d LEFT JOIN (
 SELECT debt_id,sum(amount) AS repaid FROM debt_repayments GROUP BY debt_id
) r ON r.debt_id=d.id WHERE d.store_id=$1 AND NOT EXISTS (SELECT 1 FROM orders o WHERE o.id=d.order_id AND o.status='voided') GROUP BY (d.order_id IS NOT NULL);

-- name: LockOrderDebts :many
SELECT * FROM debts WHERE store_id=$1 AND order_id=$2 ORDER BY id FOR NO KEY UPDATE;

-- name: VoidedDebts :many
SELECT d.id FROM debts d JOIN orders o ON o.id=d.order_id WHERE d.store_id=$1 AND d.id=ANY(sqlc.arg(debt_ids)::uuid[]) AND o.status='voided';

-- name: ListOutstandingDebts :many
SELECT d.* FROM debts d
WHERE d.store_id=$1
  AND NOT EXISTS (SELECT 1 FROM orders o WHERE o.store_id=$1 AND o.id=d.order_id AND o.status='voided')
  AND d.amount > COALESCE((SELECT sum(r.amount) FROM debt_repayments r WHERE r.store_id=$1 AND r.debt_id=d.id), 0)
ORDER BY d.business_date,d.id;

-- name: ListDebtOrderItemNames :many
SELECT order_id,item_name FROM order_items
WHERE store_id=sqlc.arg(store_id) AND order_id=ANY(sqlc.arg(order_ids)::uuid[]) AND removed_at IS NULL
ORDER BY order_id,added_at,id;
