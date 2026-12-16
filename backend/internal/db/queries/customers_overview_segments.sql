-- name: CustomerOverviewSegments :one
WITH base AS (
  SELECT cu.* FROM customers cu
  WHERE cu.store_id=sqlc.arg(store_id)
    AND cu.merged_into IS NULL
    AND cu.phone IS NOT NULL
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
-- 每个集合一次扫出「本月到店、今天有预约、今天到店」的顾客，再按顾客 ID 连接；不在每位顾客上各跑一次相关子查询。
month_visits AS (
  SELECT DISTINCT o.customer_id FROM orders o
  WHERE o.store_id=sqlc.arg(store_id) AND o.status='paid'
    AND date_trunc('month',o.business_date)::date=date_trunc('month',sqlc.arg(today)::date)::date
),
today_appointments AS (
  SELECT DISTINCT a.customer_id FROM appointments a
  WHERE a.store_id=sqlc.arg(store_id) AND a.kind='appointment'
    AND a.status IN ('pending','confirmed','completed')
    AND a.starts_at >= sqlc.arg(today_start)::timestamptz AND a.starts_at < sqlc.arg(today_end)::timestamptz
),
arrived_today AS (
  SELECT DISTINCT o.customer_id FROM orders o
  WHERE o.store_id=sqlc.arg(store_id)
    AND o.status NOT IN ('voided','merged') AND o.business_date=sqlc.arg(today)::date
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
metric_rows AS (
  SELECT e.*,
         COALESCE(ct.stored_balance,0) AS stored_balance,
         COALESCE(ct.count_remaining,0)::bigint AS count_remaining,
         na.id AS next_appointment_id,
         (mv.customer_id IS NOT NULL) AS visited_this_month,
         (ta.customer_id IS NOT NULL) AS has_today_appointment,
         (ar.customer_id IS NOT NULL) AS arrived,
         (e.overdue_days > 0 AND e.days_since_last_visit <= sqlc.arg(stale_days)::int AND na.id IS NULL) AS due,
         (COALESCE(ct.stored_balance,0) > 0 OR COALESCE(ct.count_remaining,0) > 0) AS has_balance,
         (e.first_visit_date BETWEEN (sqlc.arg(today)::date-(sqlc.arg(new_days)::int-1)) AND sqlc.arg(today)::date
          AND im.customer_id IS NULL) AS is_new
  FROM enriched e
  LEFT JOIN card_totals ct ON ct.customer_id=e.id
  LEFT JOIN next_appointments na ON na.customer_id=e.id
  LEFT JOIN month_visits mv ON mv.customer_id=e.id
  LEFT JOIN today_appointments ta ON ta.customer_id=e.id
  LEFT JOIN arrived_today ar ON ar.customer_id=e.id
  LEFT JOIN customer_imported im ON im.store_id=sqlc.arg(store_id) AND im.customer_id=e.id
)
SELECT count(*)::bigint AS all_count,
       count(*) FILTER (WHERE visited_this_month)::bigint AS visited_this_month,
       count(*) FILTER (WHERE has_today_appointment)::bigint AS today_count,
       count(*) FILTER (WHERE has_today_appointment AND arrived)::bigint AS today_arrived,
       count(*) FILTER (WHERE due)::bigint AS due_count,
       count(*) FILTER (WHERE due AND has_balance)::bigint AS due_with_balance,
       count(*) FILTER (WHERE has_balance)::bigint AS balance_count,
       COALESCE(sum(stored_balance) FILTER (WHERE has_balance),0)::text AS stored_total,
       count(*) FILTER (WHERE is_new)::bigint AS new_count,
       count(*) FILTER (WHERE is_new AND visit_count=1)::bigint AS new_single_visit,
       count(*) FILTER (WHERE visit_count >= 1 AND days_since_last_visit > sqlc.arg(stale_days)::int)::bigint AS sleeping_count
FROM metric_rows;

-- name: ForceCustomPlans :exec
-- 只对当前事务生效。分组计数的参数每次都是具体值，通用计划把各 CTE 的基数估成 1，选了嵌套循环（约 8 倍慢，工单 #535）。
SELECT set_config('plan_cache_mode', 'force_custom_plan', true);
