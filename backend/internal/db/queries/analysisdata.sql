-- 数据分析数据集（工单 #556，ADR-0016）：每条查询的 SELECT 列表就是该数据集的白名单，
-- 不用 SELECT *，不含顾客姓名、手机号、生日、地址和任何自由文字列；新增列不会自动带出去。
-- 全部按本店（store_id）和营业日窗口取，列都转成文本（空值为空串），时刻用北京时间。
-- row_limit 比导出上限多取一行，调用方据此判断数据集是否过大。

-- name: AnalysisOrders :many
SELECT o.id::text AS order_id,
       o.business_date::text AS business_date,
       o.customer_id::text AS customer_id,
       o.status::text AS status,
       o.gender::text AS gender,
       o.designated::text AS designated,
       o.backfill::text AS backfill,
       o.opened_by::text AS opened_by,
       to_char(o.opened_at AT TIME ZONE 'Asia/Shanghai', 'YYYY-MM-DD HH24:MI') AS opened_at,
       COALESCE(c.business_date::text, '')::text AS settled_business_date,
       COALESCE(v.business_date::text, '')::text AS voided_business_date,
       COALESCE(o.merged_into::text, '')::text AS merged_into
FROM orders o
LEFT JOIN checkouts c ON c.tenant_id = o.tenant_id AND c.id = o.checkout_id
LEFT JOIN order_voids v ON v.tenant_id = o.tenant_id AND v.order_id = o.id
WHERE o.store_id = sqlc.arg(store_id) AND o.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
ORDER BY o.business_date, o.opened_at, o.id
LIMIT sqlc.arg(row_limit);

-- name: AnalysisOrderItems :many
SELECT i.id::text AS order_item_id,
       i.order_id::text AS order_id,
       o.business_date::text AS business_date,
       o.customer_id::text AS customer_id,
       i.item_id::text AS item_id,
       i.item_name::text AS item_name,
       i.item_kind::text AS item_kind,
       COALESCE(i.category_id::text, '')::text AS category_id,
       i.price::text AS price,
       i.discount::text AS discount,
       i.price_source::text AS price_source,
       COALESCE(i.labor_fee_amount::text, '')::text AS labor_fee_amount,
       COALESCE(i.labor_fee_percent::text, '')::text AS labor_fee_percent,
       to_char(i.added_at AT TIME ZONE 'Asia/Shanghai', 'YYYY-MM-DD HH24:MI') AS added_at,
       (i.removed_at IS NOT NULL)::text AS removed
FROM order_items i
JOIN orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
WHERE i.store_id = sqlc.arg(store_id) AND o.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
ORDER BY o.business_date, i.added_at, i.id
LIMIT sqlc.arg(row_limit);

-- name: AnalysisItems :many
SELECT i.id::text AS item_id,
       i.name::text AS name,
       i.kind::text AS kind,
       COALESCE(i.category_id::text, '')::text AS category_id,
       COALESCE(g.name, '')::text AS category_name,
       i.price::text AS price,
       i.duration_minutes::text AS duration_minutes,
       i.bookable::text AS bookable,
       i.active::text AS active,
       to_char(i.created_at AT TIME ZONE 'Asia/Shanghai', 'YYYY-MM-DD') AS created_on
FROM items i
LEFT JOIN item_categories g ON g.tenant_id = i.tenant_id AND g.id = i.category_id
WHERE i.store_id = sqlc.arg(store_id)
ORDER BY i.created_at, i.id
LIMIT sqlc.arg(row_limit);

-- name: AnalysisPayments :many
SELECT p.id::text AS payment_id,
       p.order_id::text AS order_id,
       p.checkout_id::text AS checkout_id,
       c.business_date::text AS business_date,
       o.customer_id::text AS customer_id,
       p.method::text AS method,
       p.amount::text AS amount,
       COALESCE(p.card_id::text, '')::text AS card_id,
       COALESCE(p.order_item_id::text, '')::text AS order_item_id
FROM order_payments p
JOIN checkouts c ON c.tenant_id = p.tenant_id AND c.id = p.checkout_id
JOIN orders o ON o.tenant_id = p.tenant_id AND o.id = p.order_id
WHERE p.store_id = sqlc.arg(store_id) AND c.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
ORDER BY c.business_date, p.id
LIMIT sqlc.arg(row_limit);

-- name: AnalysisPerformance :many
SELECT e.id::text AS entry_id,
       e.kind::text AS kind,
       e.business_date::text AS business_date,
       COALESCE(e.order_id::text, '')::text AS order_id,
       COALESCE(e.order_item_id::text, '')::text AS order_item_id,
       COALESCE(e.staff_id::text, '')::text AS staff_id,
       COALESCE(s.name, '')::text AS staff_name,
       COALESCE(e.position_id::text, '')::text AS position_id,
       COALESCE(p.name, '')::text AS position_name,
       e.method::text AS method,
       e.paid_amount::text AS paid_amount,
       e.ratio::text AS ratio,
       e.amount::text AS amount,
       e.commission_paid_amount::text AS commission_paid_amount,
       e.commission_amount::text AS commission_amount,
       COALESCE(e.purchase, '')::text AS purchase,
       (e.reverses_id IS NOT NULL)::text AS is_reversal
FROM performance_entries e
LEFT JOIN staff s ON s.tenant_id = e.tenant_id AND s.id = e.staff_id
LEFT JOIN positions p ON p.tenant_id = e.tenant_id AND p.id = e.position_id
WHERE e.store_id = sqlc.arg(store_id) AND e.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
ORDER BY e.business_date, e.created_at, e.id
LIMIT sqlc.arg(row_limit);

-- name: AnalysisStaff :many
SELECT s.id::text AS staff_id,
       s.number::text AS number,
       s.name::text AS name,
       COALESCE(s.position_id::text, '')::text AS position_id,
       COALESCE(p.name, '')::text AS position_name,
       COALESCE(l.name, '')::text AS level_name,
       s.active::text AS active
FROM staff s
LEFT JOIN positions p ON p.tenant_id = s.tenant_id AND p.id = s.position_id
LEFT JOIN levels l ON l.tenant_id = s.tenant_id AND l.id = s.level_id
WHERE s.store_id = sqlc.arg(store_id)
ORDER BY s.number, s.id
LIMIT sqlc.arg(row_limit);

-- name: AnalysisCustomers :many
SELECT c.id::text AS customer_id,
       COALESCE(c.gender, '')::text AS gender,
       COALESCE(c.source_id::text, '')::text AS source_id,
       COALESCE(src.name, '')::text AS source_name,
       COALESCE(c.responsible_staff_id::text, '')::text AS responsible_staff_id,
       to_char(c.created_at AT TIME ZONE 'Asia/Shanghai', 'YYYY-MM-DD') AS created_on,
       COALESCE(c.merged_into::text, '')::text AS merged_into
FROM customers c
LEFT JOIN customer_sources src ON src.tenant_id = c.tenant_id AND src.id = c.source_id
WHERE c.store_id = sqlc.arg(store_id)
ORDER BY c.created_at, c.id
LIMIT sqlc.arg(row_limit);

-- name: AnalysisCards :many
SELECT k.id::text AS card_id,
       k.customer_id::text AS customer_id,
       k.card_type_id::text AS card_type_id,
       t.name::text AS card_type_name,
       t.kind::text AS card_kind,
       to_char(k.opened_at AT TIME ZONE 'Asia/Shanghai', 'YYYY-MM-DD') AS opened_on,
       COALESCE(k.expires_on::text, '')::text AS expires_on,
       k.status::text AS status
FROM cards k
JOIN card_types t ON t.tenant_id = k.tenant_id AND t.id = k.card_type_id
WHERE k.store_id = sqlc.arg(store_id)
ORDER BY k.opened_at, k.id
LIMIT sqlc.arg(row_limit);

-- name: AnalysisCardLedger :many
SELECT l.id::text AS ledger_id,
       l.card_id::text AS card_id,
       k.customer_id::text AS customer_id,
       l.kind::text AS kind,
       l.business_date::text AS business_date,
       l.principal_delta::text AS principal_delta,
       l.bonus_delta::text AS bonus_delta,
       l.principal_after::text AS principal_after,
       l.bonus_after::text AS bonus_after,
       (l.reverses_id IS NOT NULL)::text AS is_reversal
FROM card_ledger l
JOIN cards k ON k.tenant_id = l.tenant_id AND k.id = l.card_id
WHERE l.store_id = sqlc.arg(store_id) AND l.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
ORDER BY l.business_date, l.at, l.id
LIMIT sqlc.arg(row_limit);
