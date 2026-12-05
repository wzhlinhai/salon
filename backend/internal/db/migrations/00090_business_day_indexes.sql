-- +goose Up
-- 营业日判断（工单 #271）：BusinessDaysInRange 按 store_id + business_date 范围查这些表，补上定位范围的索引。
-- 已有可用索引的表不重复加：orders、sale_payments、aftersale_refunds、guest_visits、collections、performance_entries。
CREATE INDEX checkouts_business_date ON checkouts (store_id, business_date);
CREATE INDEX card_count_ledger_business_date ON card_count_ledger (store_id, business_date);
CREATE INDEX card_adjustments_business_date ON card_adjustments (store_id, business_date);
CREATE INDEX card_upgrades_business_date ON card_upgrades (store_id, business_date);
CREATE INDEX card_refunds_business_date ON card_refunds (store_id, business_date);
CREATE INDEX card_transfers_business_date ON card_transfers (store_id, business_date);
CREATE INDEX order_voids_business_date ON order_voids (store_id, business_date);
CREATE INDEX card_points_ledger_business_date ON card_points_ledger (store_id, business_date);
CREATE INDEX card_ledger_business_date ON card_ledger (store_id, business_date);
CREATE INDEX debts_business_date ON debts (store_id, business_date);
CREATE INDEX debt_repayments_business_date ON debt_repayments (store_id, business_date);
CREATE INDEX red_packets_business_date ON red_packets (store_id, business_date);
-- CollectionEventAts：_range 让外层按 store_id + at 窗口定位事件；_first 给取首条事件的子查询（按 tenant_id, collection_id 找，ORDER BY at, id LIMIT 1）。
CREATE INDEX collection_events_range ON collection_events (store_id, at);
CREATE INDEX collection_events_first ON collection_events (tenant_id, collection_id, at, id);

-- +goose Down
DROP INDEX collection_events_range;
DROP INDEX collection_events_first;
DROP INDEX red_packets_business_date;
DROP INDEX debt_repayments_business_date;
DROP INDEX debts_business_date;
DROP INDEX card_ledger_business_date;
DROP INDEX card_points_ledger_business_date;
DROP INDEX order_voids_business_date;
DROP INDEX card_transfers_business_date;
DROP INDEX card_refunds_business_date;
DROP INDEX card_upgrades_business_date;
DROP INDEX card_adjustments_business_date;
DROP INDEX card_count_ledger_business_date;
DROP INDEX checkouts_business_date;
