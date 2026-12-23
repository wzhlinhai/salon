-- name: LockClosing :exec
SELECT pg_advisory_xact_lock(hashtextextended(CAST(sqlc.arg(store_id)::uuid AS text) || '/closing', 0));

-- name: LockClosingShared :exec
SELECT pg_advisory_xact_lock_shared(hashtextextended(CAST(sqlc.arg(store_id)::uuid AS text) || '/closing', 0));

-- name: GetStoreSealing :one
SELECT * FROM store_sealings WHERE store_id=sqlc.arg(store_id);

-- name: SetStoreSealing :exec
INSERT INTO store_sealings (tenant_id,store_id,sealed_through)
VALUES (sqlc.arg(tenant_id),sqlc.arg(store_id),sqlc.arg(sealed_through))
ON CONFLICT (tenant_id,store_id) DO UPDATE
SET sealed_through=EXCLUDED.sealed_through,updated_at=clock_timestamp();

-- name: AddClosingEvent :one
INSERT INTO closing_events (tenant_id,store_id,business_date,previous_through,kind,reason,actor_id,at)
VALUES (sqlc.arg(tenant_id),sqlc.arg(store_id),sqlc.arg(business_date),sqlc.arg(previous_through),sqlc.arg(kind),sqlc.arg(reason),sqlc.arg(actor_id),sqlc.arg(at))
RETURNING *;

-- name: LatestSealEvent :one
SELECT * FROM closing_events
WHERE store_id=sqlc.arg(store_id) AND kind='seal' AND business_date=sqlc.arg(business_date)
ORDER BY at DESC, id DESC LIMIT 1;

-- name: LatestClosingEvent :one
SELECT * FROM closing_events
WHERE store_id=sqlc.arg(store_id)
ORDER BY at DESC, id DESC LIMIT 1;

-- name: EarliestOpenOrderDate :one
SELECT min(business_date)::date AS business_date FROM orders
WHERE store_id=sqlc.arg(store_id) AND status='open';

-- name: CollectionCreatedAts :many
SELECT created_at, business_date FROM collections
WHERE store_id=sqlc.arg(store_id)
  AND (business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
       OR (created_at >= sqlc.arg(window_from) AND created_at < sqlc.arg(window_to)));

-- name: CollectionEventAts :many
SELECT e.at, c.business_date,
       e.id = (SELECT e2.id FROM collection_events e2
               WHERE e2.tenant_id=e.tenant_id AND e2.collection_id=e.collection_id
               ORDER BY e2.at, e2.id LIMIT 1) AS initial
FROM collection_events e JOIN collections c ON c.tenant_id=e.tenant_id AND c.id=e.collection_id
WHERE e.store_id=sqlc.arg(store_id)
  AND e.at >= sqlc.arg(window_from) AND e.at < sqlc.arg(window_to);

-- name: CouponRedemptionAts :many
SELECT x.created_at AS at FROM coupon_redemptions x
WHERE x.store_id=sqlc.arg(store_id) AND x.created_at >= sqlc.arg(window_from) AND x.created_at < sqlc.arg(window_to)
UNION ALL
SELECT x.redeemed_at AS at FROM coupon_redemptions x
WHERE x.store_id=sqlc.arg(store_id) AND x.redeemed_at IS NOT NULL AND x.redeemed_at >= sqlc.arg(window_from) AND x.redeemed_at < sqlc.arg(window_to)
UNION ALL
SELECT x.revoked_at AS at FROM coupon_redemptions x
WHERE x.store_id=sqlc.arg(store_id) AND x.revoked_at IS NOT NULL AND x.revoked_at >= sqlc.arg(window_from) AND x.revoked_at < sqlc.arg(window_to);

-- name: UndoCardLedgerDates :many
SELECT l.business_date FROM import_batch_records r
JOIN card_ledger l ON l.tenant_id=r.tenant_id AND l.id=r.entity_id
WHERE r.tenant_id=sqlc.arg(tenant_id) AND r.batch_id=sqlc.arg(batch_id) AND r.kind='card_ledger';

-- name: UndoCardCountDates :many
SELECT l.business_date FROM import_batch_records r
JOIN card_count_ledger l ON l.tenant_id=r.tenant_id AND l.id=r.entity_id
WHERE r.tenant_id=sqlc.arg(tenant_id) AND r.batch_id=sqlc.arg(batch_id) AND r.kind='card_count_ledger';

-- name: UndoCardPointsDates :many
SELECT l.business_date FROM import_batch_records r
JOIN card_points_ledger l ON l.tenant_id=r.tenant_id AND l.id=r.entity_id
WHERE r.tenant_id=sqlc.arg(tenant_id) AND r.batch_id=sqlc.arg(batch_id) AND r.kind='card_points_ledger';

-- name: UndoCreatedCardTimes :many
SELECT c.opened_at FROM import_batch_records r
JOIN cards c ON c.tenant_id=r.tenant_id AND c.id=r.entity_id
WHERE r.tenant_id=sqlc.arg(tenant_id) AND r.batch_id=sqlc.arg(batch_id) AND r.kind='card' AND r.created;

-- name: UndoCreatedCustomerTimes :many
SELECT c.created_at FROM import_batch_records r
JOIN customers c ON c.tenant_id=r.tenant_id AND c.id=r.entity_id
WHERE r.tenant_id=sqlc.arg(tenant_id) AND r.batch_id=sqlc.arg(batch_id) AND r.kind='customer' AND r.created;

-- name: OpenOrdersThrough :many
SELECT id FROM orders
WHERE store_id=sqlc.arg(store_id) AND status='open' AND business_date <= sqlc.arg(through_date)
ORDER BY id;

-- name: BusinessDaysInRange :many
SELECT x.business_date FROM orders x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM checkouts x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM card_ledger x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM card_count_ledger x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM card_adjustments x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM card_upgrades x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM card_refunds x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM card_transfers x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM debts x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM debt_repayments x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM red_packets x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM order_voids x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM aftersale_refunds x JOIN aftersales a ON a.tenant_id=x.tenant_id AND a.id=x.aftersale_id
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date AND a.status='approved'
UNION
SELECT x.business_date FROM sale_payments x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM card_points_ledger x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM guest_visits x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM collections x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
UNION
SELECT x.business_date FROM performance_entries x
WHERE x.store_id=sqlc.arg(store_id) AND x.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
ORDER BY business_date;

-- name: NextDayCloseVersion :one
SELECT COALESCE(max(version),0)+1 AS version FROM day_closes
WHERE store_id=sqlc.arg(store_id) AND business_date=sqlc.arg(business_date);

-- name: AddDayClose :one
INSERT INTO day_closes (tenant_id,store_id,business_date,version,system,differences,cash_counted,unionpay_actual,wechat_actual,alipay_actual,note,created_by)
VALUES (sqlc.arg(tenant_id),sqlc.arg(store_id),sqlc.arg(business_date),sqlc.arg(version),sqlc.arg(system),sqlc.arg(differences),sqlc.arg(cash_counted),sqlc.arg(unionpay_actual),sqlc.arg(wechat_actual),sqlc.arg(alipay_actual),sqlc.arg(note),sqlc.arg(created_by))
RETURNING *;

-- name: ListDayCloseVersions :many
SELECT * FROM day_closes
WHERE store_id=sqlc.arg(store_id) AND business_date=sqlc.arg(business_date)
ORDER BY version DESC;

-- name: ListCurrentDayCloses :many
SELECT DISTINCT ON (business_date) * FROM day_closes
WHERE store_id=sqlc.arg(store_id) AND business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
ORDER BY business_date,version DESC;

-- name: DayMoneyFlows :many
-- 营业日资金流的唯一来源查询：按来源、营业日、收款方式汇总；正负号和现场/非现场归类、方式的名单都在 internal/dayflow。
SELECT 'checkout'::text AS source, c.business_date, p.method, COALESCE(sum(p.amount),0)::text AS amount
FROM order_payments p
JOIN checkouts c ON c.tenant_id=p.tenant_id AND c.id=p.checkout_id
WHERE p.store_id=sqlc.arg(store_id) AND c.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date AND p.method <> 'card'
GROUP BY c.business_date,p.method
UNION ALL
SELECT 'checkout'::text, c.business_date, 'card_principal'::text, COALESCE(sum(-l.principal_delta),0)::text
FROM order_payments p
JOIN checkouts c ON c.tenant_id=p.tenant_id AND c.id=p.checkout_id
JOIN card_ledger l ON l.tenant_id=p.tenant_id AND l.id=p.card_ledger_id
WHERE p.store_id=sqlc.arg(store_id) AND c.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date AND p.method='card'
GROUP BY c.business_date
UNION ALL
SELECT 'checkout'::text, c.business_date, 'card_bonus'::text, COALESCE(sum(-l.bonus_delta),0)::text
FROM order_payments p
JOIN checkouts c ON c.tenant_id=p.tenant_id AND c.id=p.checkout_id
JOIN card_ledger l ON l.tenant_id=p.tenant_id AND l.id=p.card_ledger_id
WHERE p.store_id=sqlc.arg(store_id) AND c.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date AND p.method='card'
GROUP BY c.business_date
UNION ALL
SELECT 'debt_repayment'::text, business_date, method, COALESCE(sum(amount),0)::text
FROM debt_repayments
WHERE store_id=sqlc.arg(store_id) AND business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
GROUP BY business_date,method
UNION ALL
SELECT 'sale'::text, business_date, method, COALESCE(sum(amount),0)::text
FROM sale_payments
WHERE store_id=sqlc.arg(store_id) AND business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
GROUP BY business_date,method
UNION ALL
SELECT 'card_refund'::text, business_date, method, COALESCE(sum(amount),0)::text
FROM card_refunds
WHERE store_id=sqlc.arg(store_id) AND business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date
GROUP BY business_date,method
UNION ALL
SELECT 'aftersale_refund'::text, r.business_date, r.method, COALESCE(sum(r.amount),0)::text
FROM aftersale_refunds r JOIN aftersales a ON a.tenant_id=r.tenant_id AND a.id=r.aftersale_id
WHERE r.store_id=sqlc.arg(store_id) AND r.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date AND a.status='approved'
GROUP BY r.business_date,r.method
UNION ALL
SELECT 'void'::text, v.business_date, p.method, COALESCE(sum(p.amount),0)::text
FROM order_voids v
JOIN order_payments p ON p.tenant_id=v.tenant_id AND p.order_id=v.order_id
WHERE v.store_id=sqlc.arg(store_id) AND v.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date AND p.method <> 'card'
GROUP BY v.business_date,p.method
UNION ALL
SELECT 'void'::text, v.business_date, 'card_principal'::text, COALESCE(sum(-l.principal_delta),0)::text
FROM order_voids v
JOIN order_payments p ON p.tenant_id=v.tenant_id AND p.order_id=v.order_id
JOIN card_ledger l ON l.tenant_id=p.tenant_id AND l.id=p.card_ledger_id
WHERE v.store_id=sqlc.arg(store_id) AND v.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date AND p.method='card'
GROUP BY v.business_date
UNION ALL
SELECT 'void'::text, v.business_date, 'card_bonus'::text, COALESCE(sum(-l.bonus_delta),0)::text
FROM order_voids v
JOIN order_payments p ON p.tenant_id=v.tenant_id AND p.order_id=v.order_id
JOIN card_ledger l ON l.tenant_id=p.tenant_id AND l.id=p.card_ledger_id
WHERE v.store_id=sqlc.arg(store_id) AND v.business_date BETWEEN sqlc.arg(date_from)::date AND sqlc.arg(date_to)::date AND p.method='card'
GROUP BY v.business_date;

-- name: DayCloseSummary :one
WITH unrecorded AS (
  SELECT (l.principal_delta + CASE WHEN l.kind='open' THEN COALESCE((SELECT sum(ci.unit_price * ci.paid_count_opened) FROM card_items ci WHERE ci.card_id=l.card_id),0) ELSE 0 END) AS amount
  FROM card_ledger l
  WHERE l.store_id=sqlc.arg(store_id) AND l.business_date=sqlc.arg(day)
    AND l.kind IN ('open','recharge','upgrade')
    AND (l.principal_delta + CASE WHEN l.kind='open' THEN COALESCE((SELECT sum(ci.unit_price * ci.paid_count_opened) FROM card_items ci WHERE ci.card_id=l.card_id),0) ELSE 0 END) > 0
    AND NOT EXISTS (SELECT 1 FROM sale_payments sp WHERE sp.tenant_id=l.tenant_id AND sp.card_ledger_id=l.id)
  UNION ALL
  SELECT r.price AS amount
  FROM red_packets r
  WHERE r.store_id=sqlc.arg(store_id) AND r.business_date=sqlc.arg(day)
    AND r.kind='sold' AND r.price > 0
    AND NOT EXISTS (SELECT 1 FROM sale_payments sp WHERE sp.tenant_id=r.tenant_id AND sp.red_packet_id=r.id)
)
SELECT
  COALESCE((SELECT sum(CASE WHEN gv.reverses_id IS NULL THEN gv.share ELSE -gv.share END) FROM guest_visits gv WHERE gv.store_id=sqlc.arg(store_id) AND gv.business_date=sqlc.arg(day)),0)::numeric(20,4)::text AS guest_visits,
  (SELECT count(*) FROM checkouts WHERE store_id=sqlc.arg(store_id) AND business_date=sqlc.arg(day))::bigint AS checkout_count,
  (SELECT count(*) FROM order_voids WHERE store_id=sqlc.arg(store_id) AND business_date=sqlc.arg(day))::bigint AS void_count,
  (SELECT count(*) FROM unrecorded)::bigint AS unrecorded_count,
  COALESCE((SELECT sum(amount) FROM unrecorded),0)::text AS unrecorded_amount;

-- name: AddSalePayment :exec
INSERT INTO sale_payments (tenant_id,store_id,card_ledger_id,red_packet_id,method,amount,business_date,created_by)
VALUES (sqlc.arg(tenant_id),sqlc.arg(store_id),sqlc.arg(card_ledger_id),sqlc.arg(red_packet_id),sqlc.arg(method),sqlc.arg(amount),sqlc.arg(business_date),sqlc.arg(created_by));
