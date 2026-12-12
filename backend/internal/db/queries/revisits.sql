-- name: ListRevisitCandidates :many
-- 回访候选：每位顾客的负责员工是最近一次已结账单里第一位在职的服务员工；
-- 同一员工按优先级（有余量在前，其次没来天数长）取前 (per_staff - 今天已分配) 的两倍条；今天已满额的员工不出。
-- 卡里有余量的顾客要距上次到店至少 card_idle_days 天才列；总行数不超过 max_rows。不含姓名、手机号和备注。
-- self_id 不为空时（调用者查看顾客是"本人"范围）只列 customers.responsible_staff_id 是本人的顾客，
-- 在排名和 max_rows 之前过滤，more 的判断和收窄后的行一致。
WITH last_paid AS (
  SELECT DISTINCT ON (o.customer_id) o.customer_id, o.id AS order_id, o.business_date
  FROM orders o
  JOIN customers cu ON cu.tenant_id = o.tenant_id AND cu.id = o.customer_id
  LEFT JOIN checkouts c ON c.tenant_id = o.tenant_id AND c.id = o.checkout_id
  WHERE o.store_id = sqlc.arg(store_id) AND o.status = 'paid'
    AND cu.merged_into IS NULL AND cu.phone IS NOT NULL
    AND (sqlc.narg(self_id)::uuid IS NULL OR cu.responsible_staff_id = sqlc.narg(self_id))
  ORDER BY o.customer_id, o.business_date DESC, COALESCE(c.at, o.opened_at) DESC, o.id DESC
),
owner AS (
  SELECT lp.customer_id, lp.business_date, st.staff_id
  FROM last_paid lp
  CROSS JOIN LATERAL (
    SELECT p.staff_id
    FROM order_items oi
    JOIN order_item_positions p ON p.tenant_id = oi.tenant_id AND p.order_item_id = oi.id
    JOIN staff s ON s.tenant_id = p.tenant_id AND s.id = p.staff_id AND s.store_id = sqlc.arg(store_id) AND s.active
    WHERE oi.order_id = lp.order_id AND oi.store_id = sqlc.arg(store_id)
      AND oi.item_kind = 'service' AND oi.removed_at IS NULL
    ORDER BY oi.added_at, oi.id, p.slot
    LIMIT 1
  ) st
),
valid_cards AS (
  SELECT c.id, c.customer_id, l.principal_after, l.bonus_after
  FROM cards c
  JOIN LATERAL (SELECT principal_after, bonus_after FROM card_ledger WHERE card_id = c.id AND store_id = sqlc.arg(store_id) ORDER BY at DESC, id DESC LIMIT 1) l ON true
  WHERE c.store_id = sqlc.arg(store_id) AND c.status = 'active'
    AND (c.expires_on IS NULL OR c.expires_on >= sqlc.arg(today)::date)
),
balances AS (
  SELECT customer_id, sum(principal_after + bonus_after) AS stored_balance
  FROM valid_cards GROUP BY customer_id
),
card_counts AS (
  SELECT vc.customer_id, sum(l.paid_after + l.gift_after)::bigint AS count_remaining
  FROM valid_cards vc
  JOIN card_items ci ON ci.card_id = vc.id AND ci.store_id = sqlc.arg(store_id)
  JOIN LATERAL (SELECT paid_after, gift_after FROM card_count_ledger WHERE card_id = ci.card_id AND item_id = ci.item_id AND store_id = sqlc.arg(store_id) ORDER BY at DESC, id DESC LIMIT 1) l ON true
  GROUP BY vc.customer_id
),
facts AS (
  SELECT ow.customer_id, ow.staff_id,
         (sqlc.arg(today)::date - ow.business_date)::int AS days_since_last_visit,
         COALESCE(cc.count_remaining, 0)::bigint AS remaining_count,
         COALESCE(ba.stored_balance, 0)::text AS remaining_amount,
         (COALESCE(cc.count_remaining, 0) > 0 OR COALESCE(ba.stored_balance, 0) > 0) AS has_balance
  FROM owner ow
  LEFT JOIN balances ba ON ba.customer_id = ow.customer_id
  LEFT JOIN card_counts cc ON cc.customer_id = ow.customer_id
),
eligible AS (
  SELECT f.*,
         CASE WHEN f.has_balance AND f.days_since_last_visit >= sqlc.arg(card_idle_days)::int
              THEN 'card_balance' ELSE 'lapsed' END::text AS reason
  FROM facts f
  WHERE ((f.has_balance AND f.days_since_last_visit >= sqlc.arg(card_idle_days)::int)
         OR f.days_since_last_visit > sqlc.arg(lapsed_days)::int)
    AND NOT EXISTS (
      SELECT 1 FROM ai_revisits r
      WHERE r.store_id = sqlc.arg(store_id) AND r.customer_id = f.customer_id
        AND (sqlc.arg(today)::date - r.business_date) < GREATEST(sqlc.arg(cooldown_days)::int, 1))
    AND NOT EXISTS (
      SELECT 1 FROM appointments a
      WHERE a.store_id = sqlc.arg(store_id) AND a.kind = 'appointment'
        AND a.status IN ('pending','confirmed','completed')
        AND a.customer_id = f.customer_id
        AND a.starts_at >= sqlc.arg(today_start)::timestamptz AND a.starts_at < sqlc.arg(today_end)::timestamptz)
),
assigned AS (
  SELECT staff_id, count(*)::int AS n FROM ai_revisits
  WHERE store_id = sqlc.arg(store_id) AND business_date = sqlc.arg(today)::date
  GROUP BY staff_id
),
ranked AS (
  SELECT e.*, row_number() OVER (
    PARTITION BY e.staff_id
    ORDER BY e.has_balance DESC, e.days_since_last_visit DESC, e.customer_id) AS rn,
    (sqlc.arg(per_staff)::int - COALESCE(a.n, 0)) AS room
  FROM eligible e
  LEFT JOIN assigned a ON a.staff_id = e.staff_id
)
SELECT customer_id, staff_id, reason, days_since_last_visit, remaining_count, remaining_amount
FROM ranked
WHERE rn <= room * 2
ORDER BY staff_id, rn
LIMIT sqlc.arg(max_rows)::int;

-- name: HasRevisitsBetween :one
SELECT EXISTS (
  SELECT 1 FROM ai_revisits
  WHERE store_id = sqlc.arg(store_id)
    AND created_at >= sqlc.arg(from_at) AND created_at < sqlc.arg(to_at)
) AS exists;

-- name: LockRevisitDay :exec
SELECT pg_advisory_xact_lock(hashtextextended(
  CAST(sqlc.arg(store_id)::uuid AS text) || '/ai_revisits/' || sqlc.arg(business_date)::date::text, 0));

-- name: GetCustomerForRevisitShare :one
SELECT id FROM customers
WHERE tenant_id = sqlc.arg(tenant_id) AND store_id = sqlc.arg(store_id) AND id = sqlc.arg(customer_id)
  AND merged_into IS NULL
FOR SHARE;

-- name: HasRevisitInCooldown :one
SELECT EXISTS (
  SELECT 1 FROM ai_revisits
  WHERE store_id = sqlc.arg(store_id) AND customer_id = sqlc.arg(customer_id)
    AND (sqlc.arg(today)::date - business_date) < GREATEST(sqlc.arg(cooldown_days)::int, 1)
) AS exists;

-- name: CountStaffRevisitsOnDay :one
SELECT count(*)::bigint FROM ai_revisits
WHERE store_id = sqlc.arg(store_id) AND staff_id = sqlc.arg(staff_id) AND business_date = sqlc.arg(business_date);

-- name: InsertRevisit :one
INSERT INTO ai_revisits (tenant_id, store_id, business_date, staff_id, customer_id, reason, script, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(business_date), sqlc.arg(staff_id),
        sqlc.arg(customer_id), sqlc.arg(reason), sqlc.arg(script), sqlc.arg(created_at))
RETURNING id;

-- name: ListMyRevisits :many
SELECT r.id, r.customer_id, cu.name AS customer_name, r.reason, r.script, r.status, r.reaction
FROM ai_revisits r
JOIN customers cu ON cu.tenant_id = r.tenant_id AND cu.id = r.customer_id
WHERE r.store_id = sqlc.arg(store_id) AND r.staff_id = sqlc.arg(staff_id)
  AND r.business_date = sqlc.arg(business_date)
ORDER BY r.created_at, r.id;

-- name: ListRevisitFacts :many
-- 回访项的实时事实：距上次到店天数和卡里余量（次数、金额）。
WITH ids AS (SELECT unnest(sqlc.arg(customer_ids)::uuid[]) AS customer_id),
last_visit AS (
  SELECT o.customer_id, max(o.business_date) AS last_date
  FROM orders o JOIN ids ON ids.customer_id = o.customer_id
  WHERE o.store_id = sqlc.arg(store_id) AND o.status = 'paid'
  GROUP BY o.customer_id
),
valid_cards AS (
  SELECT c.id, c.customer_id, l.principal_after, l.bonus_after
  FROM cards c
  JOIN ids ON ids.customer_id = c.customer_id
  JOIN LATERAL (SELECT principal_after, bonus_after FROM card_ledger WHERE card_id = c.id AND store_id = sqlc.arg(store_id) ORDER BY at DESC, id DESC LIMIT 1) l ON true
  WHERE c.store_id = sqlc.arg(store_id) AND c.status = 'active'
    AND (c.expires_on IS NULL OR c.expires_on >= sqlc.arg(today)::date)
),
balances AS (
  SELECT customer_id, sum(principal_after + bonus_after) AS stored_balance
  FROM valid_cards GROUP BY customer_id
),
card_counts AS (
  SELECT vc.customer_id, sum(l.paid_after + l.gift_after)::bigint AS count_remaining
  FROM valid_cards vc
  JOIN card_items ci ON ci.card_id = vc.id AND ci.store_id = sqlc.arg(store_id)
  JOIN LATERAL (SELECT paid_after, gift_after FROM card_count_ledger WHERE card_id = ci.card_id AND item_id = ci.item_id AND store_id = sqlc.arg(store_id) ORDER BY at DESC, id DESC LIMIT 1) l ON true
  GROUP BY vc.customer_id
)
SELECT ids.customer_id::uuid AS customer_id,
       COALESCE(sqlc.arg(today)::date - lv.last_date, 0)::int AS days_since_last_visit,
       COALESCE(cc.count_remaining, 0)::bigint AS remaining_count,
       COALESCE(ba.stored_balance, 0)::text AS remaining_amount
FROM ids
LEFT JOIN last_visit lv ON lv.customer_id = ids.customer_id
LEFT JOIN balances ba ON ba.customer_id = ids.customer_id
LEFT JOIN card_counts cc ON cc.customer_id = ids.customer_id;

-- name: GetRevisitForUpdate :one
SELECT * FROM ai_revisits
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id) AND staff_id = sqlc.arg(staff_id)
FOR NO KEY UPDATE;

-- name: HandleRevisit :exec
UPDATE ai_revisits SET status = sqlc.arg(status), handled_at = sqlc.arg(handled_at), reaction = sqlc.narg(reaction)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id);
