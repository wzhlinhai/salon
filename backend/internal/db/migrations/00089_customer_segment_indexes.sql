-- +goose Up
-- 顾客分组计数（工单 #260）：查询在同一连接执行多次后改用通用计划时，按顾客逐个查预约，走这条索引。
-- 定制计划仍走 appointments_range。通用计划本身的问题见 #535。
CREATE INDEX appointments_customer ON appointments (store_id, customer_id, starts_at);

-- +goose Down
DROP INDEX appointments_customer;
