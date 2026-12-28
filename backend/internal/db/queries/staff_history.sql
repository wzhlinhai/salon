-- name: StaffItemHistory :many
-- 一位员工做过的服务项目：主做（第一个岗位）和协助（其他岗位）各多少次，撤单和去掉的项目不算；
-- 用时只取单上只有这一个服务项目、单独结账、非补录、长短合理的单，算给主做的人，
-- 取他最近 window_size 单的中位数，再取往前 window_size 单的作对比；全店是每人最近 window_size 单合在一起的中位数。
-- 没有可用的单时中位数返回 0，调用方按单数判断够不够显示。
WITH lines AS (
  SELECT DISTINCT i.id, i.order_id, i.item_id, (p.slot = 1) AS lead
  FROM order_item_positions p
  JOIN order_items i ON i.tenant_id = p.tenant_id AND i.id = p.order_item_id
  JOIN orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
  WHERE p.store_id = sqlc.arg(store_id) AND p.staff_id = sqlc.arg(staff_id)::uuid
    AND i.removed_at IS NULL AND i.item_kind = 'service' AND o.status = 'paid'
),
done AS (
  SELECT x.item_id,
         (count(*) FILTER (WHERE x.lead))::bigint AS lead_count,
         (count(*) FILTER (WHERE NOT x.lead))::bigint AS assist_count
  FROM (SELECT l.id, l.item_id, bool_or(l.lead) AS lead FROM lines l GROUP BY l.id, l.item_id) x
  GROUP BY x.item_id
),
timed AS (
  SELECT i.item_id, p.staff_id, extract(epoch FROM c.at - o.opened_at) / 60 AS minutes,
         row_number() OVER (PARTITION BY i.item_id, p.staff_id ORDER BY c.at DESC, i.id) AS n
  FROM orders o
  JOIN checkouts c ON c.tenant_id = o.tenant_id AND c.id = o.checkout_id
  JOIN order_items i ON i.tenant_id = o.tenant_id AND i.order_id = o.id AND i.removed_at IS NULL AND i.item_kind = 'service'
  JOIN order_item_positions p ON p.tenant_id = i.tenant_id AND p.order_item_id = i.id AND p.slot = 1 AND p.staff_id IS NOT NULL
  WHERE o.store_id = sqlc.arg(store_id) AND o.status = 'paid' AND NOT o.backfill
    AND c.business_date >= sqlc.arg(since)::date
    AND i.item_id IN (SELECT d.item_id FROM done d)
    AND extract(epoch FROM c.at - o.opened_at) / 60 BETWEEN sqlc.arg(min_minutes)::int AND sqlc.arg(max_minutes)::int
    AND NOT EXISTS (SELECT 1 FROM order_items other WHERE other.tenant_id = i.tenant_id AND other.order_id = i.order_id
                      AND other.id <> i.id AND other.removed_at IS NULL AND other.item_kind = 'service')
    AND NOT EXISTS (SELECT 1 FROM orders beside WHERE beside.tenant_id = o.tenant_id AND beside.checkout_id = o.checkout_id AND beside.id <> o.id)
),
mine AS (
  SELECT t.item_id,
         count(*) FILTER (WHERE t.n <= sqlc.arg(window_size)::int) AS samples,
         percentile_cont(0.5) WITHIN GROUP (ORDER BY t.minutes) FILTER (WHERE t.n <= sqlc.arg(window_size)::int) AS median,
         count(*) FILTER (WHERE t.n > sqlc.arg(window_size)::int) AS previous_samples,
         percentile_cont(0.5) WITHIN GROUP (ORDER BY t.minutes) FILTER (WHERE t.n > sqlc.arg(window_size)::int) AS previous_median
  FROM timed t
  WHERE t.staff_id = sqlc.arg(staff_id)::uuid AND t.n <= 2 * sqlc.arg(window_size)::int
  GROUP BY t.item_id
),
everyone AS (
  SELECT t.item_id, count(*) AS samples, count(DISTINCT t.staff_id) AS people,
         percentile_cont(0.5) WITHIN GROUP (ORDER BY t.minutes) AS median
  FROM timed t
  WHERE t.n <= sqlc.arg(window_size)::int
  GROUP BY t.item_id
)
SELECT d.item_id, it.name AS item_name, d.lead_count, d.assist_count,
       COALESCE(m.samples, 0)::bigint AS samples, COALESCE(m.median, 0)::float8 AS median_minutes,
       COALESCE(m.previous_samples, 0)::bigint AS previous_samples, COALESCE(m.previous_median, 0)::float8 AS previous_median_minutes,
       COALESCE(e.samples, 0)::bigint AS store_samples, COALESCE(e.people, 0)::bigint AS store_people, COALESCE(e.median, 0)::float8 AS store_median_minutes
FROM done d
JOIN items it ON it.store_id = sqlc.arg(store_id) AND it.id = d.item_id
LEFT JOIN mine m ON m.item_id = d.item_id
LEFT JOIN everyone e ON e.item_id = d.item_id
ORDER BY d.lead_count + d.assist_count DESC, it.name, d.item_id;

-- name: StaffCustomerHistory :many
-- 一位员工主做过的顾客，一位一行，合并顾客时单子已转到保留的那位名下；没有手机号的未识别顾客不列。来的天数多的在前。
WITH served AS (
  SELECT DISTINCT o.id, o.customer_id, o.designated, c.business_date
  FROM order_item_positions p
  JOIN order_items i ON i.tenant_id = p.tenant_id AND i.id = p.order_item_id
  JOIN orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
  JOIN checkouts c ON c.tenant_id = o.tenant_id AND c.id = o.checkout_id
  WHERE p.store_id = sqlc.arg(store_id) AND p.staff_id = sqlc.arg(staff_id)::uuid AND p.slot = 1
    AND i.removed_at IS NULL AND i.item_kind = 'service' AND o.status = 'paid'
)
SELECT cu.id, cu.name, cu.responsible_staff_id,
       count(DISTINCT s.business_date)::bigint AS visits,
       bool_or(s.designated)::boolean AS designated,
       max(s.business_date)::date AS last_visit
FROM served s
JOIN customers cu ON cu.store_id = sqlc.arg(store_id) AND cu.id = s.customer_id
WHERE cu.phone IS NOT NULL
GROUP BY cu.id
ORDER BY visits DESC, last_visit DESC, cu.id;
