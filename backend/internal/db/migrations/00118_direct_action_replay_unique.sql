-- +goose Up
-- #727：员工对话同一轮（run_id）里，同一操作、同样参数只执行一次；崩溃/丢租约重放命中已有记录直接返回。
-- 修复前同 run/操作/同参数可能已留下多条记录（重放 bug）；先按 (store_id, run_id, operation, md5(input::text))
-- 去重，保留最早执行的一条（executed_at, id 最小）作为重放的已有结果与审计对象，其余重复记录删除（同一逻辑操作只留一条）。
WITH ranked AS (
  SELECT id, row_number() OVER (
    PARTITION BY store_id, run_id, operation, md5(input::text)
    ORDER BY executed_at, id
  ) AS rn
  FROM ai_direct_actions
  WHERE run_id IS NOT NULL
)
DELETE FROM ai_direct_actions a USING ranked r WHERE a.id = r.id AND r.rn > 1;
CREATE UNIQUE INDEX ai_direct_actions_run_op_input_unique
  ON ai_direct_actions (store_id, run_id, operation, md5(input::text))
  WHERE run_id IS NOT NULL;
-- +goose Down
DROP INDEX ai_direct_actions_run_op_input_unique;
