-- name: ListCustomerOverview :many
WITH base AS (
  SELECT cu.* FROM customers cu
  WHERE cu.store_id=sqlc.arg(store_id)
    AND cu.merged_into IS NULL
    AND cu.phone IS NOT NULL
    AND (sqlc.narg(customer_id)::uuid IS NULL OR cu.id = sqlc.narg(customer_id))
    AND (sqlc.narg(responsible_staff_id)::uuid IS NULL OR cu.responsible_staff_id = sqlc.narg(responsible_staff_id))
    AND (sqlc.narg(self_id)::uuid IS NULL OR cu.responsible_staff_id = sqlc.narg(self_id))
    AND (sqlc.arg(query)::text = '' OR
      CASE
        WHEN sqlc.arg(query)::text ~ '^[0-9]{11}$' THEN cu.phone = sqlc.arg(query)
        WHEN sqlc.arg(query)::text ~ '^[0-9]{4}$' THEN right(cu.phone, 4) = sqlc.arg(query)
        ELSE strpos(lower(coalesce(cu.name, '')), lower(sqlc.arg(query))) > 0
          OR EXISTS (SELECT 1 FROM aliases a
            WHERE a.customer_id = cu.id AND a.store_id = cu.store_id AND a.kind = 'customer'
              AND strpos(lower(a.alias), lower(sqlc.arg(query))) > 0)
      END)
),
spend AS (
  SELECT o.customer_id,COALESCE(sum(oi.price-oi.discount),0) AS total_spend
  FROM orders o
  JOIN base b ON b.id=o.customer_id
  JOIN order_items oi ON oi.order_id=o.id AND oi.store_id=sqlc.arg(store_id) AND oi.removed_at IS NULL
  WHERE o.store_id=sqlc.arg(store_id) AND o.status='paid'
  GROUP BY o.customer_id
),
card_totals AS (
  SELECT cb.customer_id,sum(cb.stored_balance) AS stored_balance,sum(cb.count_remaining)::bigint AS count_remaining
  FROM customer_active_card_balances cb
  JOIN base b ON b.id=cb.customer_id
  WHERE cb.store_id=sqlc.arg(store_id) AND (cb.expires_on IS NULL OR cb.expires_on >= sqlc.arg(today)::date)
  GROUP BY cb.customer_id
),
next_appointments AS (
  SELECT DISTINCT ON (a.customer_id) a.customer_id,a.id
  FROM appointments a
  JOIN base b ON b.id=a.customer_id
  WHERE a.store_id=sqlc.arg(store_id) AND a.kind='appointment'
    AND a.status IN ('pending','confirmed') AND a.starts_at >= sqlc.arg(now)::timestamptz
  ORDER BY a.customer_id,a.starts_at,a.id
),
metrics AS (
  SELECT b.*,
         COALESCE(v.visit_count,0)::int AS visit_count,
         v.first_visit_date,
         v.last_visit_date,
         CASE WHEN v.last_visit_date IS NULL THEN NULL ELSE (sqlc.arg(today)::date-v.last_visit_date)::int END AS days_since_last_visit,
         v.cycle_days
  FROM base b LEFT JOIN customer_visit_metrics v ON v.store_id=sqlc.arg(store_id) AND v.customer_id=b.id
),
enriched AS (
  SELECT m.*,
         CASE WHEN m.cycle_days IS NOT NULL AND m.days_since_last_visit-m.cycle_days > 0
              THEN m.days_since_last_visit-m.cycle_days END AS overdue_days
  FROM metrics m
),
filtered AS (
  SELECT e.*,
         COALESCE(sp.total_spend,0) AS total_spend,
         COALESCE(ct.stored_balance,0) AS stored_balance,
         COALESCE(ct.count_remaining,0)::bigint AS count_remaining,
         na.id AS next_appointment_id
  FROM enriched e
  LEFT JOIN spend sp ON sp.customer_id=e.id
  LEFT JOIN card_totals ct ON ct.customer_id=e.id
  LEFT JOIN next_appointments na ON na.customer_id=e.id
  WHERE CASE sqlc.arg(segment)::text
    WHEN 'all' THEN true
    WHEN 'today' THEN EXISTS (
      SELECT 1 FROM appointments a
      WHERE a.store_id=sqlc.arg(store_id) AND a.kind='appointment'
        AND a.status IN ('pending','confirmed','completed')
        AND a.customer_id=e.id
        AND a.starts_at >= sqlc.arg(today_start)::timestamptz AND a.starts_at < sqlc.arg(today_end)::timestamptz)
    WHEN 'due' THEN e.overdue_days > 0 AND e.days_since_last_visit <= sqlc.arg(stale_days)::int AND na.id IS NULL
    WHEN 'balance' THEN COALESCE(ct.stored_balance,0) > 0 OR COALESCE(ct.count_remaining,0) > 0
    WHEN 'new' THEN e.first_visit_date BETWEEN (sqlc.arg(today)::date-(sqlc.arg(new_days)::int-1)) AND sqlc.arg(today)::date
      AND NOT EXISTS (SELECT 1 FROM customer_imported i WHERE i.store_id=sqlc.arg(store_id) AND i.customer_id=e.id)
    WHEN 'sleeping' THEN e.visit_count >= 1 AND e.days_since_last_visit > sqlc.arg(stale_days)::int
    ELSE false
  END
)
SELECT f.id,f.tenant_id,f.store_id,f.name,f.phone,f.gender,f.source_id,
       f.responsible_staff_id,f.note,f.merged_into,f.created_by,f.created_at,f.created_by_customer,
       f.hair_texture,f.preferences,f.dislikes,
       f.visit_count,
       COALESCE(f.first_visit_date::text,'')::text AS first_visit_date,
       COALESCE(f.last_visit_date::text,'')::text AS last_visit_date,
       COALESCE(f.days_since_last_visit,-1)::int AS days_since_last_visit,
       COALESCE(f.cycle_days::int,-1)::int AS cycle_days,
       COALESCE(f.overdue_days::int,-1)::int AS overdue_days,
       f.total_spend::text AS total_spend,
       f.stored_balance::text AS stored_balance,
       f.count_remaining,
       f.next_appointment_id,
       count(*) OVER ()::bigint AS total
FROM filtered f
ORDER BY
  CASE WHEN sqlc.arg(sort)::text='last_visit' THEN f.last_visit_date END DESC NULLS LAST,
  CASE WHEN sqlc.arg(sort)::text='overdue' THEN f.overdue_days END DESC NULLS LAST,
  CASE WHEN sqlc.arg(sort)::text='spend' THEN f.total_spend END DESC,
  CASE WHEN sqlc.arg(sort)::text='created' THEN f.created_at END DESC,
  f.id
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: ListCustomerOverviewVisitItems :many
SELECT lv.customer_id,oi.item_name
FROM customer_visit_metrics lv
JOIN orders o ON o.store_id=sqlc.arg(store_id) AND o.customer_id=lv.customer_id AND o.business_date=lv.last_visit_date AND o.status='paid'
JOIN order_items oi ON oi.order_id=o.id AND oi.store_id=sqlc.arg(store_id) AND oi.removed_at IS NULL
WHERE lv.store_id=sqlc.arg(store_id) AND lv.customer_id=ANY(sqlc.arg(customer_ids)::uuid[])
GROUP BY lv.customer_id,oi.item_name
ORDER BY lv.customer_id,min(oi.added_at),oi.item_name;

-- name: ListCustomerOverviewVisitStaff :many
SELECT lv.customer_id,s.id AS staff_id,s.name
FROM customer_visit_metrics lv
JOIN orders o ON o.store_id=sqlc.arg(store_id) AND o.customer_id=lv.customer_id AND o.business_date=lv.last_visit_date AND o.status='paid'
JOIN order_items oi ON oi.order_id=o.id AND oi.store_id=sqlc.arg(store_id) AND oi.removed_at IS NULL
JOIN order_item_positions p ON p.order_item_id=oi.id AND p.store_id=sqlc.arg(store_id)
JOIN staff s ON s.id=p.staff_id
WHERE lv.store_id=sqlc.arg(store_id) AND lv.customer_id=ANY(sqlc.arg(customer_ids)::uuid[])
GROUP BY lv.customer_id,s.id,s.name
ORDER BY lv.customer_id,min(p.slot),s.name,s.id;

-- name: ListCustomerOverviewAppointments :many
SELECT a.id,a.starts_at,s.id AS staff_id,s.name AS staff_name
FROM appointments a
JOIN staff s ON s.id=a.staff_id
WHERE a.store_id=sqlc.arg(store_id) AND a.id=ANY(sqlc.arg(appointment_ids)::uuid[]);
