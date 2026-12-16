-- +goose Up
-- 顾客概览与分组计数共用视图；全部启用 security_invoker = true，沿用调用方（salon_app）的 RLS 策略。
CREATE VIEW customer_imported WITH (security_invoker = true) AS
WITH RECURSIVE family(root_id, customer_id, tenant_id, store_id) AS (
  SELECT cu.id, cu.id, cu.tenant_id, cu.store_id
  FROM customers cu
  UNION ALL
  SELECT f.root_id, child.id, f.tenant_id, f.store_id
  FROM family f
  JOIN customers child ON child.tenant_id = f.tenant_id AND child.merged_into = f.customer_id AND child.store_id = f.store_id
)
SELECT DISTINCT f.store_id, f.root_id AS customer_id
FROM family f
JOIN import_batch_records r ON r.tenant_id = f.tenant_id AND r.store_id = f.store_id AND r.kind = 'customer' AND r.entity_id = f.customer_id;

CREATE VIEW customer_visit_metrics WITH (security_invoker = true) AS
SELECT o.store_id, o.customer_id,
       count(*)::int AS visit_count,
       min(o.business_date) AS first_visit_date,
       max(o.business_date) AS last_visit_date,
       CASE WHEN count(DISTINCT o.business_date) >= 2
            THEN round((max(o.business_date) - min(o.business_date))::numeric / (count(DISTINCT o.business_date) - 1))::int
       END AS cycle_days
FROM orders o
WHERE o.status = 'paid'
GROUP BY o.store_id, o.customer_id;

CREATE VIEW customer_active_card_balances WITH (security_invoker = true) AS
SELECT c.id, c.store_id, c.customer_id, c.expires_on,
       (l.principal_after + l.bonus_after) AS stored_balance,
       COALESCE((
         SELECT sum(cl.paid_after + cl.gift_after)::bigint
         FROM card_items ci
         JOIN LATERAL (
           SELECT paid_after, gift_after FROM card_count_ledger
           WHERE card_id = ci.card_id AND item_id = ci.item_id AND store_id = c.store_id
           ORDER BY at DESC, id DESC LIMIT 1
         ) cl ON true
         WHERE ci.card_id = c.id AND ci.store_id = c.store_id
       ), 0)::bigint AS count_remaining
FROM cards c
JOIN LATERAL (
  SELECT principal_after, bonus_after FROM card_ledger
  WHERE card_id = c.id AND store_id = c.store_id
  ORDER BY at DESC, id DESC LIMIT 1
) l ON true
WHERE c.status = 'active';

GRANT SELECT ON customer_imported, customer_visit_metrics, customer_active_card_balances TO salon_app;

-- +goose Down
DROP VIEW customer_active_card_balances;
DROP VIEW customer_visit_metrics;
DROP VIEW customer_imported;
