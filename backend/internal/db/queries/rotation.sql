-- name: CreateRotationQueue :one
INSERT INTO rotation_queues (tenant_id, store_id, name, created_by)
VALUES ($1,$2,$3,$4) RETURNING *;

-- name: LockRotationQueue :one
SELECT * FROM rotation_queues WHERE store_id = @store_id AND id = @id FOR NO KEY UPDATE;

-- name: GetRotationQueue :one
SELECT * FROM rotation_queues WHERE store_id = @store_id AND id = @id;

-- name: LockRotationQueueForUpdate :one
SELECT * FROM rotation_queues WHERE store_id = @store_id AND id = @id FOR UPDATE;

-- name: LockAllRotationQueues :many
SELECT * FROM rotation_queues WHERE store_id = @store_id ORDER BY id FOR NO KEY UPDATE;

-- name: UpdateRotationQueue :one
UPDATE rotation_queues SET name = @name, active = @active WHERE store_id = @store_id AND id = @id RETURNING *;

-- name: ListRotationQueues :many
SELECT * FROM rotation_queues WHERE store_id = $1 ORDER BY active DESC, name, id;

-- name: DeleteRotationMember :exec
DELETE FROM rotation_members WHERE store_id = @store_id AND queue_id = @queue_id AND staff_id = @staff_id;

-- name: ShiftRotationMemberOrder :exec
UPDATE rotation_members SET sort_order = sort_order + 1000000
WHERE store_id = @store_id AND queue_id = @queue_id AND staff_id = @staff_id;

-- name: UpdateRotationMemberOrder :exec
UPDATE rotation_members SET sort_order = @sort_order
WHERE store_id = @store_id AND queue_id = @queue_id AND staff_id = @staff_id;

-- name: AddRotationMember :exec
INSERT INTO rotation_members (tenant_id, store_id, queue_id, staff_id, sort_order)
VALUES ($1,$2,$3,$4,$5);

-- name: ListRotationMembers :many
SELECT m.*, s.name AS staff_name, s.number AS staff_number
FROM rotation_members m JOIN staff s ON s.tenant_id = m.tenant_id AND s.id = m.staff_id
WHERE m.store_id = @store_id AND m.queue_id = @queue_id
ORDER BY m.sort_order, m.id;

-- name: ListAllRotationMembers :many
SELECT m.*, s.name AS staff_name, s.number AS staff_number
FROM rotation_members m JOIN staff s ON s.tenant_id = m.tenant_id AND s.id = m.staff_id
WHERE m.store_id = $1
ORDER BY m.queue_id, m.sort_order, m.id;

-- name: GetRotationMember :one
SELECT * FROM rotation_members WHERE store_id = @store_id AND queue_id = @queue_id AND staff_id = @staff_id;

-- name: MaxRotationPosition :one
SELECT COALESCE(MAX(position), 0)::int FROM rotation_turns
WHERE store_id = @store_id AND queue_id = @queue_id AND business_date = @business_date;

-- name: InsertRotationTurn :one
INSERT INTO rotation_turns (tenant_id, store_id, queue_id, business_date, staff_id, position, status)
VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING *;

-- name: InsertRotationTurns :exec
INSERT INTO rotation_turns (tenant_id,store_id,queue_id,business_date,staff_id,position,status)
SELECT @tenant_id, @store_id, @queue_id, @business_date, t.staff_id, t.position::int, 'off'
FROM unnest(sqlc.arg(staff_ids)::uuid[]) WITH ORDINALITY AS t(staff_id, position);

-- name: LockRotationTurns :many
SELECT t.*, s.name AS staff_name, s.number AS staff_number
FROM rotation_turns t JOIN staff s ON s.tenant_id = t.tenant_id AND s.id = t.staff_id
WHERE t.store_id = @store_id AND t.queue_id = @queue_id AND t.business_date = @business_date
ORDER BY t.position, t.staff_id
FOR UPDATE OF t;

-- name: ListRotationTurns :many
SELECT t.*, s.name AS staff_name, s.number AS staff_number
FROM rotation_turns t JOIN staff s ON s.tenant_id = t.tenant_id AND s.id = t.staff_id
WHERE t.store_id = @store_id AND t.queue_id = @queue_id AND t.business_date = @business_date
ORDER BY t.position, t.staff_id;

-- name: ListPreviousRotationTurns :many
SELECT t.* FROM rotation_turns t
WHERE t.store_id = @store_id AND t.queue_id = @queue_id
 AND t.business_date = (
   SELECT max(p.business_date) FROM rotation_turns p
   WHERE p.store_id = @store_id AND p.queue_id = @queue_id AND p.business_date < @business_date
 )
ORDER BY t.position, t.staff_id;

-- name: ListServingRotationTurns :many
SELECT t.* FROM rotation_turns t
WHERE t.store_id = @store_id AND t.business_date = @business_date
 AND t.status = 'serving' AND t.staff_id = ANY(sqlc.arg(staff_ids)::uuid[])
ORDER BY t.queue_id, t.position;

-- 轮牌行只存首单和人数；穿插单从本段接客事件取。事件 ID 为 uuidv7，
-- 同一队在锁下逐次追加；按首单事件分段，同一时刻撤销、重接也不会混到上一段。
-- 追到最后保留的单，不改历史事件。同一段有多个穿插单，或多队都在服务时一次取完。
-- name: ListServingRotationLinks :many
WITH RECURSIVE links AS (
 SELECT t.id AS turn_id, e.id AS event_id, e.kind, e.order_id
 FROM rotation_turns t
 JOIN LATERAL (
  SELECT a.id FROM rotation_events a
  WHERE a.store_id = t.store_id AND a.queue_id = t.queue_id AND a.business_date = t.business_date
   AND a.staff_id = t.staff_id AND a.kind = 'assign' AND a.created_at = t.serving_since
  ORDER BY a.id DESC LIMIT 1
 ) start_event ON true
 JOIN rotation_events e ON e.store_id = t.store_id AND e.queue_id = t.queue_id AND e.business_date = t.business_date
  AND e.staff_id = t.staff_id AND e.id >= start_event.id
  AND e.kind IN ('assign','assign_parallel','advance_parallel')
 WHERE t.store_id = @store_id AND t.status = 'serving'
  AND (sqlc.narg(turn_id)::uuid IS NULL OR t.id = sqlc.narg(turn_id)::uuid)
 UNION ALL
 SELECT l.turn_id, l.event_id, l.kind, m.merged_into
 FROM links l JOIN orders m ON m.store_id = @store_id AND m.id = l.order_id
 WHERE m.merged_into IS NOT NULL
)
SELECT l.turn_id, l.kind, l.order_id, COALESCE(o.status, '')::text AS order_status
FROM links l LEFT JOIN orders o ON o.store_id = @store_id AND o.id = l.order_id
WHERE o.merged_into IS NULL
ORDER BY l.turn_id, l.event_id;

-- name: MoveMergedRotationTurns :exec
UPDATE rotation_turns t
SET serving_order_id = CASE WHEN serving_order_id = ANY(@merged_order_ids::uuid[]) THEN @kept_id::uuid ELSE serving_order_id END,
 serving_extra = GREATEST(0, serving_extra - (SELECT count(*)::int FROM unnest(@duplicates::uuid[]) d(id) WHERE d.id = t.id)),
 updated_at = clock_timestamp()
WHERE t.store_id = @store_id AND t.status = 'serving'
 AND (serving_order_id = ANY(@merged_order_ids::uuid[]) OR t.id = ANY(@duplicates::uuid[]));

-- name: LockCheckoutRotationTurns :many
SELECT t.* FROM rotation_turns t
JOIN orders o ON o.tenant_id = t.tenant_id AND o.store_id = t.store_id AND o.id = sqlc.arg(order_id)::uuid
WHERE t.store_id = @store_id
 AND t.status = 'serving'
 AND (
  t.serving_order_id = sqlc.arg(order_id)::uuid
  OR t.id = ANY(@linked_turn_ids::uuid[])
  OR (
   t.staff_id = ANY(sqlc.arg(staff_ids)::uuid[])
   AND o.opened_at >= t.serving_since
   AND (t.serving_order_id IS NULL OR t.serving_extra > 0)
  )
 )
ORDER BY t.queue_id, t.business_date, t.position, t.staff_id
FOR UPDATE OF t;

-- name: ShiftRotationTurnPositions :exec
UPDATE rotation_turns SET position = position + 1000000
WHERE store_id = @store_id AND queue_id = @queue_id AND business_date = @business_date;

-- name: UpdateRotationTurn :exec
UPDATE rotation_turns
SET position = @position, status = @status, half_pending = @half_pending,
 rest_until = @rest_until, serving_order_id = @serving_order_id, serving_designated = @serving_designated,
 serving_extra = @serving_extra,
 serving_since = @serving_since,
 updated_at = clock_timestamp()
WHERE store_id = @store_id AND queue_id = @queue_id AND business_date = @business_date AND staff_id = @staff_id;

-- name: AddRotationEvent :one
INSERT INTO rotation_events
 (tenant_id, store_id, queue_id, business_date, staff_id, kind, reason, note,
  from_position, to_position, minutes, order_id, designated, actor_staff_id, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) RETURNING *;

-- name: AddRotationEventAt :one
INSERT INTO rotation_events
 (tenant_id, store_id, queue_id, business_date, staff_id, kind, reason, note,
  from_position, to_position, minutes, order_id, designated, actor_staff_id, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) RETURNING *;

-- 某员工在某队列某营业日最新的一条轮牌事件：直接执行撤回前拿它判断这个人之后有没有被别人动过。
-- name: LatestRotationEventForStaff :one
SELECT id, kind, created_at FROM rotation_events
WHERE store_id = @store_id AND queue_id = @queue_id AND business_date = @business_date AND staff_id = @staff_id
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: ListRotationEvents :many
SELECT e.*, s.name AS staff_name, s.number AS staff_number, a.name AS actor_name
FROM rotation_events e
LEFT JOIN staff s ON s.tenant_id = e.tenant_id AND s.id = e.staff_id
JOIN staff a ON a.tenant_id = e.tenant_id AND a.id = e.actor_staff_id
WHERE e.store_id = @store_id AND e.business_date BETWEEN @from_date AND @to_date
 AND (sqlc.narg(queue_id)::uuid IS NULL OR e.queue_id = sqlc.narg(queue_id))
ORDER BY e.business_date, e.created_at, e.id;

-- name: RotationStats :many
WITH served AS (
 SELECT e.staff_id, e.order_id, bool_or(e.designated) AS designated
 FROM rotation_events e
 WHERE e.store_id = @store_id AND e.business_date BETWEEN @from_date AND @to_date
  AND e.staff_id IS NOT NULL AND e.order_id IS NOT NULL
  AND e.kind IN ('advance_whole','advance_half','advance_designated_no_turn','advance_parallel')
 GROUP BY e.staff_id, e.order_id
)
SELECT served.staff_id, s.name AS staff_name, s.number AS staff_number,
 count(*) FILTER (WHERE served.designated)::int AS designated_count,
 count(*) FILTER (WHERE NOT served.designated)::int AS rotation_count
FROM served JOIN staff s ON s.tenant_id = @tenant_id AND s.id = served.staff_id
GROUP BY served.staff_id, s.name, s.number
ORDER BY s.number, served.staff_id;

-- name: DeleteRotationHalfItem :exec
DELETE FROM rotation_half_items WHERE store_id = @store_id AND item_id = @item_id;

-- name: AddRotationHalfItem :exec
INSERT INTO rotation_half_items (tenant_id, store_id, item_id) VALUES ($1,$2,$3);

-- name: ListRotationHalfItems :many
SELECT h.item_id, i.name AS item_name FROM rotation_half_items h
JOIN items i ON i.tenant_id = h.tenant_id AND i.id = h.item_id
WHERE h.store_id = $1 ORDER BY i.name, h.item_id;

-- name: OrderServiceStaff :many
SELECT DISTINCT p.staff_id
FROM order_item_positions p JOIN order_items oi ON oi.tenant_id = p.tenant_id AND oi.id = p.order_item_id
WHERE p.store_id = @store_id AND oi.order_id = @order_id AND oi.removed_at IS NULL
 AND oi.item_kind = 'service' AND p.staff_id IS NOT NULL
ORDER BY p.staff_id;

-- name: OrderServiceItems :many
SELECT oi.item_id, oi.price, oi.discount, COALESCE(h.item_id IS NOT NULL, false)::boolean AS half_item
FROM order_items oi
LEFT JOIN rotation_half_items h ON h.tenant_id = oi.tenant_id AND h.store_id = oi.store_id AND h.item_id = oi.item_id
WHERE oi.store_id = @store_id AND oi.order_id = @order_id AND oi.removed_at IS NULL
 AND oi.item_kind = 'service'
ORDER BY oi.id;

-- name: LockRotationHalfItems :exec
SELECT pg_advisory_xact_lock(hashtextextended((@store_id::uuid)::text || '/rotation_half_items', 0));

-- name: ListFloorStaff :many
-- 在岗状态：本店在职员工、岗位，和今天还没结束的下一个预约或私约占位的开始时刻（到店开单后预约就完成了，不再算）。
SELECT s.id, s.name, s.position_id, p.name AS position_name,
       (SELECT min(a.starts_at) FROM appointments a
        WHERE a.store_id = s.store_id AND a.staff_id = s.id
          AND a.status IN ('pending','confirmed')
          AND a.ends_at > sqlc.arg(now) AND a.starts_at < sqlc.arg(day_end))::timestamptz AS next_appointment_at
FROM staff s
LEFT JOIN positions p ON p.store_id = s.store_id AND p.id = s.position_id
WHERE s.store_id = sqlc.arg(store_id) AND s.active
ORDER BY s.created_at, s.id;

-- name: ListDayRotationTurns :many
-- 本店几个队列某营业日的轮牌行（在岗状态一次读出，按队列分组）；按队列和营业日查，用得上 rotation_turns_day 索引。
SELECT t.* FROM rotation_turns t
WHERE t.store_id = @store_id AND t.queue_id = ANY(@queue_ids::uuid[]) AND t.business_date = @business_date
ORDER BY t.queue_id, t.position, t.staff_id;
