-- 员工自己定的定时任务。

-- name: LockStaffTasks :exec
-- 建任务前按员工排队，数量上限才数得准。
SELECT pg_advisory_xact_lock(hashtextextended('ai_staff_tasks:' || sqlc.arg(staff_id)::uuid::text, 0));

-- name: InsertStaffTask :one
INSERT INTO ai_staff_tasks (tenant_id, store_id, staff_id, title, prompt, repeat, at_time, weekdays, month_day, due_at, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(staff_id), sqlc.arg(title), sqlc.arg(prompt), sqlc.arg(repeat), sqlc.arg(at_time),
        sqlc.arg(weekdays)::int[], sqlc.narg(month_day), sqlc.arg(due_at), sqlc.arg(created_at))
RETURNING *;

-- 办完的一次性任务只留最近 20 条给本人看，不占名额。
-- name: ListStaffTasks :many
SELECT * FROM ai_staff_tasks t
WHERE t.store_id = sqlc.arg(store_id) AND t.staff_id = sqlc.arg(staff_id)
  AND (t.status <> 'done' OR t.id IN (
    SELECT d.id FROM ai_staff_tasks d
    WHERE d.store_id = sqlc.arg(store_id) AND d.staff_id = sqlc.arg(staff_id) AND d.status = 'done'
    ORDER BY d.last_run_at DESC, d.id LIMIT 20))
ORDER BY (t.status = 'done'), t.due_at, t.id;

-- name: CountOpenStaffTasks :one
SELECT count(*) FROM ai_staff_tasks WHERE store_id = sqlc.arg(store_id) AND staff_id = sqlc.arg(staff_id) AND status <> 'done';

-- name: LockStaffTask :one
SELECT * FROM ai_staff_tasks
WHERE store_id = sqlc.arg(store_id) AND staff_id = sqlc.arg(staff_id) AND id = sqlc.arg(id)
FOR NO KEY UPDATE;

-- name: SetStaffTaskStatus :one
UPDATE ai_staff_tasks SET status = sqlc.arg(status), due_at = sqlc.arg(due_at)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id)
RETURNING *;

-- name: DeleteStaffTask :execrows
DELETE FROM ai_staff_tasks WHERE store_id = sqlc.arg(store_id) AND staff_id = sqlc.arg(staff_id) AND id = sqlc.arg(id);

-- 停用或离开本店的员工，任务不跑。
-- name: DueStaffTasks :many
SELECT t.* FROM ai_staff_tasks t
JOIN staff s ON s.tenant_id = t.tenant_id AND s.id = t.staff_id
WHERE t.store_id = sqlc.arg(store_id) AND t.status = 'active' AND t.due_at <= sqlc.arg(now)
  AND s.active AND s.store_id = t.store_id
ORDER BY t.due_at, t.id
LIMIT 50
FOR NO KEY UPDATE OF t SKIP LOCKED;

-- name: FinishStaffTaskRun :exec
UPDATE ai_staff_tasks
SET status = sqlc.arg(status), due_at = sqlc.arg(due_at), last_run_at = sqlc.arg(last_run_at), conversation_id = sqlc.arg(conversation_id)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id);
