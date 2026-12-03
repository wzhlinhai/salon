-- +goose Up
-- 服务中也能接点客（工单 #479）：轮牌行记这段服务的开始时刻和还没结账的穿插点客数。
ALTER TABLE rotation_turns
 ADD COLUMN serving_since timestamptz,
 ADD COLUMN serving_extra integer NOT NULL DEFAULT 0 CHECK (serving_extra >= 0);

-- 现有服务中的行：开始时刻取该员工该队列该营业日最近一次接客事件，没有事件时取行的更新时刻。
UPDATE rotation_turns t
SET serving_since = COALESCE(
 (SELECT max(e.created_at) FROM rotation_events e
  WHERE e.store_id = t.store_id AND e.queue_id = t.queue_id AND e.business_date = t.business_date
   AND e.staff_id = t.staff_id AND e.kind = 'assign'),
 t.updated_at)
WHERE t.status = 'serving';

ALTER TABLE rotation_turns
 ADD CONSTRAINT rotation_turns_serving_since_check CHECK ((status = 'serving') = (serving_since IS NOT NULL)),
 ADD CONSTRAINT rotation_turns_extra_only_serving CHECK (status = 'serving' OR serving_extra = 0);

ALTER TABLE rotation_events DROP CONSTRAINT rotation_events_kind_check,
 ADD CONSTRAINT rotation_events_kind_check CHECK (kind IN ('join','leave','assign','assign_parallel','release','skip','auto_skip','cover','uncover','rest','rest_end','drag','advance_whole','advance_half','advance_designated_no_turn','advance_parallel','release_on_checkout'));

-- +goose Down
DELETE FROM rotation_events WHERE kind IN ('assign_parallel','advance_parallel','release_on_checkout');
ALTER TABLE rotation_events DROP CONSTRAINT rotation_events_kind_check,
 ADD CONSTRAINT rotation_events_kind_check CHECK (kind IN ('join','leave','assign','release','skip','auto_skip','cover','uncover','rest','rest_end','drag','advance_whole','advance_half','advance_designated_no_turn'));
ALTER TABLE rotation_turns
 DROP CONSTRAINT rotation_turns_extra_only_serving,
 DROP CONSTRAINT rotation_turns_serving_since_check,
 DROP COLUMN serving_extra,
 DROP COLUMN serving_since;
