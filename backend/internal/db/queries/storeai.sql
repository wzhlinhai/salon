-- name: StoreTenant :one
SELECT tenant_id FROM stores WHERE id = sqlc.arg(store_id);

-- name: InsertStoreInbox :exec
INSERT INTO ai_inboxes (tenant_id, store_id, staff_id)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), NULL)
ON CONFLICT DO NOTHING;

-- name: InsertStaffInbox :exec
INSERT INTO ai_inboxes (tenant_id, store_id, staff_id)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(staff_id))
ON CONFLICT DO NOTHING;

-- name: GetStoreInbox :one
SELECT * FROM ai_inboxes
WHERE tenant_id = sqlc.arg(tenant_id) AND store_id = sqlc.arg(store_id) AND staff_id IS NULL;

-- name: GetStaffInbox :one
SELECT * FROM ai_inboxes
WHERE tenant_id = sqlc.arg(tenant_id) AND store_id = sqlc.arg(store_id) AND staff_id = sqlc.arg(staff_id);

-- name: ListInboxesWithPending :many
SELECT
  i.*,
  EXISTS (
    SELECT 1 FROM ai_inbox_events e
    WHERE e.tenant_id = i.tenant_id AND e.store_id = i.store_id AND e.inbox_id = i.id
      AND e.subject_kind = 'ai_conversation'
      AND (
        (e.status = 'pending' AND e.not_before <= sqlc.arg(pending_before))
        OR (e.status = 'running' AND (i.lease_until IS NULL OR i.lease_until < sqlc.arg(lease_before)))
      )
  )::boolean AS has_chat
FROM ai_inboxes i
WHERE i.store_id = sqlc.arg(store_id)
  AND (
    EXISTS (
      SELECT 1 FROM ai_inbox_events e
      WHERE e.tenant_id = i.tenant_id AND e.store_id = i.store_id AND e.inbox_id = i.id
        AND e.status = 'pending' AND e.not_before <= sqlc.arg(pending_before)
    )
    OR (
      (i.lease_until IS NULL OR i.lease_until < sqlc.arg(lease_before))
      AND EXISTS (
        SELECT 1 FROM ai_inbox_events e
        WHERE e.tenant_id = i.tenant_id AND e.store_id = i.store_id AND e.inbox_id = i.id
          AND e.status = 'running'
      )
    )
  )
ORDER BY has_chat DESC, i.id;

-- name: InsertInboxEvent :execrows
INSERT INTO ai_inbox_events (tenant_id, store_id, inbox_id, kind, source_key, subject_kind, subject_id, payload, status, attempts, not_before, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(inbox_id), sqlc.arg(kind), sqlc.arg(source_key),
        sqlc.narg(subject_kind), sqlc.narg(subject_id), sqlc.arg(payload)::jsonb, 'pending', 0, sqlc.arg(not_before), sqlc.arg(created_at))
ON CONFLICT (inbox_id, source_key) DO NOTHING;

-- name: ListInboxEvents :many
SELECT * FROM ai_inbox_events WHERE inbox_id = sqlc.arg(inbox_id) ORDER BY created_at, id;

-- name: ClaimInboxLease :one
UPDATE ai_inboxes
SET lease_token = sqlc.arg(lease_token), lease_until = sqlc.arg(lease_until)
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id)
  AND (lease_until IS NULL OR lease_until < sqlc.arg(now))
RETURNING *;

-- name: RenewInboxLease :one
UPDATE ai_inboxes SET lease_until = sqlc.arg(lease_until)
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id) AND lease_token = sqlc.arg(lease_token)
RETURNING *;

-- name: ReleaseInboxLease :exec
UPDATE ai_inboxes SET lease_until = NULL
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id) AND lease_token = sqlc.arg(lease_token);

-- name: ResetRunningEvents :many
-- #727：只有真正开始运行过的（attempt_started）中断才消耗重试次数；认领后没开始就被遗留为 running 的退回 pending、不扣次数。
UPDATE ai_inbox_events
SET status = CASE WHEN attempt_started AND attempts >= sqlc.arg(max_attempts)::int THEN 'failed' ELSE 'pending' END,
    last_error = CASE WHEN attempt_started AND attempts >= sqlc.arg(max_attempts)::int THEN sqlc.arg(failure_message) ELSE last_error END,
    attempt_started = false
WHERE store_id = sqlc.arg(store_id) AND inbox_id = sqlc.arg(inbox_id) AND status = 'running'
RETURNING *;

-- name: TakePendingEvents :many
WITH picked AS (
  SELECT e.id FROM ai_inbox_events e
  WHERE e.store_id = sqlc.arg(store_id) AND e.inbox_id = sqlc.arg(inbox_id)
    AND e.status = 'pending' AND e.not_before <= sqlc.arg(now)
    AND e.attempts < sqlc.arg(max_attempts)::int
  ORDER BY e.created_at, e.id
  LIMIT 50
  FOR NO KEY UPDATE SKIP LOCKED
),
updated AS (
  UPDATE ai_inbox_events
  SET status = 'running', lease_token = sqlc.arg(lease_token), last_error = NULL, attempt_started = false
  WHERE id IN (SELECT id FROM picked)
  RETURNING *
)
SELECT * FROM updated ORDER BY created_at, id;

-- name: StartEventsAttempt :execrows
-- #727：真正开始运行这一组时才消耗一次重试次数（attempts+1、attempt_started=true）；认领本身不扣。
UPDATE ai_inbox_events
SET attempts = attempts + 1, attempt_started = true
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND store_id = sqlc.arg(store_id) AND lease_token = sqlc.arg(lease_token)
  AND status = 'running' AND attempt_started = false;

-- name: ReleaseUnstartedEvents :execrows
-- #727：收件箱总超时/退出时，把本租约下还没开始的组退回 pending、清租约，attempts 不变（从未运行过，不消耗次数）。
UPDATE ai_inbox_events
SET status = 'pending', lease_token = NULL, attempt_started = false
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND store_id = sqlc.arg(store_id) AND lease_token = sqlc.arg(lease_token)
  AND status = 'running' AND attempt_started = false;

-- name: TakeFollowUpEvents :many
-- 排队输入：运行快结束时取同一分组键的新事件，接到当前会话继续跑。条件同 TakePendingEvents，再加分组键，
-- 并要求收件箱租约仍是本 token 且没过期，租约丢了一条都不取。分组键为空（无对象）时只取无对象、且不是单独成组的周期事件（汇总、夜间整理、告警检查、回访清单）。
WITH picked AS (
  SELECT e.id FROM ai_inbox_events e
  WHERE e.store_id = sqlc.arg(store_id) AND e.inbox_id = sqlc.arg(inbox_id)
    AND e.status = 'pending' AND e.not_before <= sqlc.arg(now)
    AND e.attempts < sqlc.arg(max_attempts)::int
    AND EXISTS (
      SELECT 1 FROM ai_inboxes i
      WHERE i.id = e.inbox_id AND i.store_id = e.store_id
        AND i.lease_token = sqlc.arg(lease_token) AND i.lease_until > sqlc.arg(now)
    )
    AND (
      (e.subject_kind = sqlc.narg(subject_kind)::text AND e.subject_id = sqlc.narg(subject_id)::uuid)
      OR (
        sqlc.narg(subject_kind)::text IS NULL AND e.subject_kind IS NULL AND e.subject_id IS NULL
        AND NOT (e.kind = 'periodic_due' AND e.payload->>'periodic_key' IN ('digest_daily', 'digest_weekly', 'memory_nightly', 'ai_alert_check', 'revisit_list'))
      )
    )
  ORDER BY e.created_at, e.id
  LIMIT 50
  FOR NO KEY UPDATE OF e SKIP LOCKED
),
updated AS (
  UPDATE ai_inbox_events
  SET status = 'running', attempts = attempts + 1, lease_token = sqlc.arg(lease_token), last_error = NULL, attempt_started = true
  WHERE id IN (SELECT id FROM picked)
  RETURNING *
)
SELECT * FROM updated ORDER BY created_at, id;

-- name: FinishEvents :exec
UPDATE ai_inbox_events
SET status = 'done', done_at = sqlc.arg(done_at), session_id = sqlc.arg(session_id),
    last_error = NULL, lease_token = NULL
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND store_id = sqlc.arg(store_id) AND lease_token = sqlc.arg(lease_token);

-- name: FailOrRetryEvents :many
UPDATE ai_inbox_events
SET status = CASE WHEN attempts >= sqlc.arg(max_attempts_status)::int THEN 'failed' ELSE 'pending' END,
    not_before = CASE WHEN attempts >= sqlc.arg(max_attempts_due)::int THEN not_before
                      ELSE sqlc.arg(now)::timestamptz + make_interval(mins => attempts) END,
    last_error = sqlc.arg(last_error),
    session_id = COALESCE(sqlc.narg(session_id), session_id),
    lease_token = NULL
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND store_id = sqlc.arg(store_id) AND lease_token = sqlc.arg(lease_token)
RETURNING *;

-- FailEventsNow 不看重试次数，直接把一组事件置 failed：撞上运行上限或重复调用时用，重试也不会有别的结果。
-- name: FailEventsNow :many
UPDATE ai_inbox_events
SET status = 'failed', last_error = sqlc.arg(last_error), session_id = COALESCE(sqlc.narg(session_id), session_id), lease_token = NULL
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND store_id = sqlc.arg(store_id) AND lease_token = sqlc.arg(lease_token)
RETURNING *;

-- DeferEventsOnCircuitOpen 在上游熔断开启期间把后台事件退回 pending、回滚本次 attempts 消耗并推迟 not_before，
-- 避免短暂上游停服耗尽 MaxAttempts 导致批量永久 failed 与告警轰炸。
-- name: DeferEventsOnCircuitOpen :execrows
UPDATE ai_inbox_events
SET status = 'pending',
    attempts = GREATEST(attempts - 1, 0),
    attempt_started = false,
    not_before = sqlc.arg(not_before),
    last_error = sqlc.arg(last_error),
    session_id = COALESCE(sqlc.narg(session_id), session_id),
    lease_token = NULL
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND store_id = sqlc.arg(store_id) AND lease_token = sqlc.arg(lease_token)
  AND status = 'running';

-- name: ListOwnerIDs :many
SELECT DISTINCT s.id FROM staff s
JOIN staff_roles sr ON sr.staff_id = s.id AND sr.store_id = s.store_id
JOIN roles r ON r.id = sr.role_id
WHERE s.store_id = sqlc.arg(store_id) AND r.is_owner
ORDER BY s.id;

-- HasOutboxForSubject 报告收件人在这个对象上是否已有未撤回的提醒（待发或已发，不论哪天）。
-- name: HasOutboxForSubject :one
SELECT EXISTS (
  SELECT 1 FROM ai_outbox
  WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
    AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
    AND status IN ('queued','sent')
) AS exists;

-- name: GetOpenSession :one
SELECT * FROM ai_sessions
WHERE store_id = sqlc.arg(store_id) AND inbox_id = sqlc.arg(inbox_id)
  AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
  AND status <> 'closed'
ORDER BY updated_at DESC, id DESC
LIMIT 1;

-- name: ListSessions :many
SELECT * FROM ai_sessions WHERE inbox_id = sqlc.arg(inbox_id) ORDER BY created_at, id;

-- name: CreateSession :one
INSERT INTO ai_sessions (tenant_id, store_id, inbox_id, subject_kind, subject_id, status, waiting_for, messages, created_at, updated_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(inbox_id), sqlc.narg(subject_kind), sqlc.narg(subject_id),
        'active', NULL, '[]'::jsonb, sqlc.arg(now), sqlc.arg(now))
RETURNING *;

-- SaveSession 存运行的最终结果：运行到头了（成功，或最终失败），检查点标记一并清掉。
-- name: SaveSession :one
UPDATE ai_sessions
SET status = sqlc.arg(status), waiting_for = sqlc.narg(waiting_for), messages = sqlc.arg(messages)::jsonb, updated_at = sqlc.arg(updated_at),
    run_event_ids = NULL
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id)
RETURNING *;

-- SetSessionEndReason 记下这个会话最近一次运行的结束原因（工单 #495）；每次运行结束覆盖一次。
-- name: SetSessionEndReason :exec
UPDATE ai_sessions SET end_reason = sqlc.arg(end_reason)
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id);

-- InsertAIRunEnd 记下一次运行是怎么结束的（工单 #495）：每次运行结束一行，后台按它数每天各种结束原因。
-- name: InsertAIRunEnd :exec
INSERT INTO ai_run_ends (tenant_id, store_id, inbox_id, session_id, end_reason, ended_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(inbox_id), sqlc.arg(session_id), sqlc.arg(end_reason), sqlc.arg(ended_at));

-- SaveSessionCheckpoint 在运行中途存检查点：只改消息和已接进消息的事件编号，状态和等待对象不动。
-- name: SaveSessionCheckpoint :exec
UPDATE ai_sessions
SET messages = sqlc.arg(messages)::jsonb, run_event_ids = sqlc.arg(run_event_ids)::uuid[], updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id);

-- ClearSessionCheckpoint 在事件最终失败而会话消息不另存时清掉检查点标记。
-- name: ClearSessionCheckpoint :exec
UPDATE ai_sessions SET run_event_ids = NULL
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id);

-- name: DueTimers :many
SELECT * FROM ai_timers
WHERE store_id = sqlc.arg(store_id) AND status = 'scheduled' AND due_at <= sqlc.arg(now)
ORDER BY due_at, id
FOR NO KEY UPDATE SKIP LOCKED;

-- name: ListTimers :many
SELECT * FROM ai_timers WHERE inbox_id = sqlc.arg(inbox_id) ORDER BY created_at, id;

-- name: FireTimer :exec
UPDATE ai_timers SET status = 'fired' WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id);

-- name: RescheduleTimer :exec
UPDATE ai_timers SET due_at = sqlc.arg(due_at) WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id);

-- name: UpsertFollowUpTimer :one
INSERT INTO ai_timers (tenant_id, store_id, inbox_id, kind, subject_kind, subject_id, periodic_key, repeat, due_at, payload, status, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(inbox_id), 'follow_up', sqlc.arg(subject_kind), sqlc.arg(subject_id),
        NULL, NULL, sqlc.arg(due_at), sqlc.arg(payload)::jsonb, 'scheduled', sqlc.arg(created_at))
ON CONFLICT (tenant_id, store_id, inbox_id, subject_kind, subject_id)
  WHERE kind = 'follow_up' AND status = 'scheduled'
DO UPDATE SET due_at = EXCLUDED.due_at, payload = EXCLUDED.payload
RETURNING *;

-- name: CancelFollowUpTimers :exec
UPDATE ai_timers SET status = 'cancelled'
WHERE store_id = sqlc.arg(store_id) AND inbox_id = sqlc.arg(inbox_id) AND kind = 'follow_up' AND status = 'scheduled'
  AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id);

-- name: UpsertPeriodicTimer :one
INSERT INTO ai_timers (tenant_id, store_id, inbox_id, kind, subject_kind, subject_id, periodic_key, repeat, due_at, payload, status, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(inbox_id), 'periodic', NULL, NULL, sqlc.arg(periodic_key), sqlc.arg(repeat),
        sqlc.arg(due_at), '{}'::jsonb, 'scheduled', sqlc.arg(created_at))
ON CONFLICT (tenant_id, store_id, inbox_id, periodic_key)
  WHERE kind = 'periodic'
DO UPDATE SET due_at = EXCLUDED.due_at, repeat = EXCLUDED.repeat, payload = EXCLUDED.payload, status = 'scheduled'
RETURNING *;

-- name: EnsurePeriodicTimer :execrows
INSERT INTO ai_timers (tenant_id, store_id, inbox_id, kind, subject_kind, subject_id, periodic_key, repeat, due_at, payload, status, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(inbox_id), 'periodic', NULL, NULL, sqlc.arg(periodic_key), sqlc.arg(repeat),
        sqlc.arg(due_at), '{}'::jsonb, 'scheduled', sqlc.arg(created_at))
ON CONFLICT (tenant_id, store_id, inbox_id, periodic_key)
  WHERE kind = 'periodic'
DO UPDATE SET due_at = EXCLUDED.due_at, repeat = EXCLUDED.repeat, status = 'scheduled'
WHERE ai_timers.status <> 'scheduled'
   OR (ai_timers.due_at > sqlc.arg(now)::timestamptz
       AND (ai_timers.due_at IS DISTINCT FROM EXCLUDED.due_at
            OR ai_timers.repeat IS DISTINCT FROM EXCLUDED.repeat));

-- 汇总和夜间整理的定时器：员工停用或离开本店后取消。
-- name: CancelDigestTimersForInactiveStaff :execrows
UPDATE ai_timers t SET status = 'cancelled'
FROM ai_inboxes i
JOIN staff s ON s.tenant_id = i.tenant_id AND s.id = i.staff_id
WHERE t.store_id = sqlc.arg(store_id) AND t.inbox_id = i.id AND i.store_id = t.store_id
  AND t.kind = 'periodic' AND t.periodic_key IN ('digest_daily','digest_weekly','memory_nightly') AND t.status = 'scheduled'
  AND (NOT s.active OR s.store_id <> sqlc.arg(store_id));

-- name: LockInbox :one
SELECT * FROM ai_inboxes WHERE id = sqlc.arg(inbox_id) FOR NO KEY UPDATE;

-- name: GetMemoryFile :one
SELECT * FROM ai_memory_files WHERE inbox_id = sqlc.arg(inbox_id) AND path = sqlc.arg(path);

-- name: UpsertMemoryFile :one
INSERT INTO ai_memory_files (tenant_id, store_id, inbox_id, path, content, updated_at, kind, source, durable, written_event_id)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(inbox_id), sqlc.arg(path), sqlc.arg(content), sqlc.arg(updated_at), sqlc.arg(kind), sqlc.arg(source), sqlc.arg(durable), sqlc.narg(written_event_id))
ON CONFLICT (inbox_id, path) DO UPDATE SET content = EXCLUDED.content, updated_at = EXCLUDED.updated_at,
  kind = EXCLUDED.kind, source = EXCLUDED.source, durable = EXCLUDED.durable, written_event_id = EXCLUDED.written_event_id
RETURNING *;

-- name: DeleteMemoryFile :exec
DELETE FROM ai_memory_files WHERE inbox_id = sqlc.arg(inbox_id) AND path = sqlc.arg(path);

-- name: ListMemoryFiles :many
SELECT path, octet_length(content)::int AS bytes, updated_at, kind, source, durable,
  split_part(content, E'\n', 1)::text AS first_line
FROM ai_memory_files WHERE inbox_id = sqlc.arg(inbox_id) ORDER BY path;

-- name: ListMemoryIndexSources :many
SELECT path, split_part(content, E'\n', 1)::text AS first_line, kind
FROM ai_memory_files
WHERE inbox_id = sqlc.arg(inbox_id) AND (path LIKE 'notes/%' OR path LIKE 'progress/%' OR path LIKE 'topics/%')
ORDER BY path;

-- name: ListMemoryNotes :many
SELECT path, content, kind, source, durable, updated_at
FROM ai_memory_files
WHERE inbox_id = sqlc.arg(inbox_id) AND (path LIKE 'notes/%' OR path LIKE 'progress/%')
ORDER BY path;

-- name: ListRecallMemoryFiles :many
SELECT path, content, kind, source, durable, updated_at
FROM ai_memory_files
WHERE inbox_id = sqlc.arg(inbox_id) AND (path LIKE 'notes/%' OR path LIKE 'progress/%' OR path LIKE 'topics/%')
ORDER BY path;

-- name: CountMemoryFiles :one
SELECT count(*)::bigint AS count FROM ai_memory_files WHERE inbox_id = sqlc.arg(inbox_id);

-- name: ListAlwaysMemoryFiles :many
SELECT path, content FROM ai_memory_files
WHERE inbox_id = sqlc.arg(inbox_id) AND path IN ('instructions.md','core.md','index.md','reported.md')
ORDER BY path;

-- name: LockOutboxSubject :exec
SELECT pg_advisory_xact_lock(hashtextextended(
  CAST(sqlc.arg(store_id)::uuid AS text) || '/ai_outbox/' ||
  sqlc.arg(subject_kind)::text || '/' || CAST(sqlc.arg(subject_id)::uuid AS text), 0));

-- name: GetActiveStaffForShare :one
SELECT id FROM staff
WHERE tenant_id = sqlc.arg(tenant_id) AND store_id = sqlc.arg(store_id) AND id = sqlc.arg(staff_id) AND active
FOR SHARE;

-- name: GetStaffInStoreForShare :one
SELECT id FROM staff
WHERE tenant_id = sqlc.arg(tenant_id) AND store_id = sqlc.arg(store_id) AND id = sqlc.arg(staff_id)
FOR SHARE;

-- name: GetQueuedOutbox :one
SELECT * FROM ai_outbox
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id) AND status = 'queued'
ORDER BY queued_at DESC, id DESC
LIMIT 1;

-- name: ListQueuedNowOutbox :many
SELECT * FROM ai_outbox
WHERE store_id = sqlc.arg(store_id) AND status = 'queued' AND tier = 'now'
  AND subject_kind <> 'digest'
ORDER BY queued_at, id;

-- name: ReplaceQueuedOutbox :one
UPDATE ai_outbox SET body = sqlc.arg(body), tier = sqlc.arg(tier), queued_at = sqlc.arg(queued_at)
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id) AND status = 'queued'
RETURNING *;

-- name: GetSentOutboxParent :one
SELECT * FROM ai_outbox
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
  AND status = 'sent' AND parent_id IS NULL AND digest_id IS NULL
ORDER BY sent_at DESC, id DESC
LIMIT 1;

-- name: HasSentDigestBetween :one
SELECT EXISTS (
  SELECT 1 FROM ai_outbox
  WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
    AND tier = sqlc.arg(tier) AND subject_kind = 'digest' AND status = 'sent'
    AND sent_at >= sqlc.arg(from_at) AND sent_at < sqlc.arg(to_at)
) AS exists;

-- name: InsertOutbox :one
INSERT INTO ai_outbox (tenant_id, store_id, recipient_id, tier, subject_kind, subject_id, parent_id, body, status, session_id, queued_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(recipient_id), sqlc.arg(tier), sqlc.arg(subject_kind), sqlc.arg(subject_id),
        sqlc.narg(parent_id), sqlc.arg(body), 'queued', sqlc.narg(session_id), sqlc.arg(queued_at))
RETURNING *;

-- name: ListOutboxForRecipient :many
SELECT * FROM ai_outbox
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
ORDER BY queued_at, id;

-- name: DispatchNowOutbox :exec
UPDATE ai_outbox SET status = 'sent', sent_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND status = 'queued' AND tier = 'now';

-- name: WithdrawOutbox :exec
UPDATE ai_outbox SET status = 'withdrawn', withdrawn_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
  AND status <> 'withdrawn';

-- name: LockRequest :one
SELECT * FROM ai_requests WHERE id = sqlc.arg(id) FOR NO KEY UPDATE;

-- name: GetRequest :one
SELECT * FROM ai_requests WHERE id = sqlc.arg(id);

-- name: InsertRequest :one
INSERT INTO ai_requests (tenant_id, store_id, to_staff_id, kind, subject_kind, subject_id, options, due_at,
                         status, answer, answered_at, previous_id, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(to_staff_id), sqlc.arg(kind), sqlc.arg(subject_kind), sqlc.arg(subject_id),
        sqlc.arg(options)::jsonb, sqlc.narg(due_at), 'open', NULL, NULL, sqlc.narg(previous_id), sqlc.arg(created_at))
RETURNING *;

-- name: SetRequestAnswered :one
UPDATE ai_requests SET status = 'answered', answer = sqlc.narg(answer), answered_at = sqlc.arg(answered_at), note = sqlc.narg(note)
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id)
RETURNING *;

-- name: SetRequestNote :one
-- 改交后原收件人的晚到回答：状态不变，只把本人最后怎么处理的说明记进原交办行。
UPDATE ai_requests SET note = sqlc.narg(note)
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id)
RETURNING *;

-- name: ListMyOpenRequestsForSubjects :many
-- 本人在这些对象上 open 的交办，每个对象只取最新一条；只按对象编号过滤，对象种类由调用方核对。
SELECT DISTINCT ON (r.subject_kind, r.subject_id) r.id, r.kind, r.options, r.subject_kind, r.subject_id
FROM ai_requests r
WHERE r.store_id = sqlc.arg(store_id) AND r.to_staff_id = sqlc.arg(staff_id) AND r.status = 'open'
  AND r.subject_id = ANY(sqlc.arg(subject_ids)::uuid[])
ORDER BY r.subject_kind, r.subject_id, r.created_at DESC, r.id DESC;

-- name: SetRequestReassigned :one
UPDATE ai_requests SET status = 'reassigned'
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id)
RETURNING *;

-- name: GetSuccessor :one
SELECT * FROM ai_requests WHERE previous_id = sqlc.arg(previous_id)
ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: SetRequestCancelled :one
UPDATE ai_requests SET status = 'cancelled'
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id)
RETURNING *;

-- name: ListMyReminderParents :many
SELECT p.*,
       COALESCE((SELECT max(r.sent_at) FROM ai_outbox r
                 WHERE r.tenant_id = p.tenant_id AND r.parent_id = p.id AND r.status = 'sent'),
                p.sent_at) AS last_sent_at
FROM ai_outbox p
WHERE p.store_id = sqlc.arg(store_id) AND p.recipient_id = sqlc.arg(recipient_id)
  AND p.status = 'sent' AND p.parent_id IS NULL AND p.digest_id IS NULL
ORDER BY last_sent_at DESC, p.id DESC
LIMIT 50;

-- name: ListMyReminderReplies :many
SELECT * FROM ai_outbox
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND parent_id = ANY(sqlc.arg(parent_ids)::uuid[]) AND status = 'sent'
ORDER BY sent_at, id;

-- name: CountMyUnreadReminders :one
SELECT count(*)::bigint AS count FROM ai_outbox
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND status = 'sent' AND read_at IS NULL AND digest_id IS NULL;

-- name: GetMyReminderParent :one
SELECT * FROM ai_outbox
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND status = 'sent' AND parent_id IS NULL AND digest_id IS NULL
FOR NO KEY UPDATE;

-- name: GetInbox :one
SELECT * FROM ai_inboxes WHERE id = sqlc.arg(id);

-- name: MarkMyReminderRead :exec
UPDATE ai_outbox SET read_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND status = 'sent' AND read_at IS NULL AND (id = sqlc.arg(id) OR parent_id = sqlc.arg(id) OR digest_id = sqlc.arg(id));

-- name: MarkMyRemindersReadForSubject :exec
-- 本人处理完一件事的交办后，把这件事上本人未读、未撤回的提醒（话题父条和后续）标为已读；汇总带上来的通知不动。
UPDATE ai_outbox SET read_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
  AND status = 'sent' AND read_at IS NULL AND digest_id IS NULL;

-- name: ListMyDigestNotifications :many
SELECT tenant_id, store_id, id, recipient_id, tier, subject_kind, subject_id, parent_id, body, status, session_id, queued_at, sent_at, read_at, withdrawn_at, digest_id
FROM (
  SELECT tenant_id, store_id, id, recipient_id, tier, subject_kind, subject_id, parent_id, body, status, session_id, queued_at, sent_at, read_at, withdrawn_at, digest_id,
         row_number() OVER (PARTITION BY digest_id ORDER BY sent_at, id) AS rn
  FROM ai_outbox
  WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
    AND digest_id = ANY(sqlc.arg(digest_ids)::uuid[]) AND status = 'sent'
) t
WHERE t.rn <= sqlc.arg(row_limit)::int
ORDER BY t.sent_at, t.id;

-- name: CancelOpenRequestsForSubject :exec
UPDATE ai_requests SET status = 'cancelled'
WHERE store_id = sqlc.arg(store_id) AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
  AND status = 'open';

-- name: IncrementRequestAttempt :one
UPDATE ai_requests SET attempt = attempt + 1
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id) AND status = 'open'
RETURNING *;

-- name: WithdrawOutboxForRecipient :exec
UPDATE ai_outbox SET status = 'withdrawn', withdrawn_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
  AND status <> 'withdrawn';

-- name: LockCouponRedemptionSubject :one
SELECT * FROM coupon_redemptions
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id)
FOR SHARE;

-- name: LockAftersaleSubject :one
SELECT * FROM aftersales
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id)
FOR SHARE;

-- name: AftersaleRequestFacts :one
SELECT a.id, a.order_id, a.type, a.status, o.business_date AS order_business_date
FROM aftersales a
JOIN orders o ON o.tenant_id = a.tenant_id AND o.id = a.order_id
WHERE a.store_id = sqlc.arg(store_id) AND a.id = sqlc.arg(id);

-- name: GetOpenRequestForSubjectAndStaff :one
SELECT * FROM ai_requests
WHERE store_id = sqlc.arg(store_id) AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
  AND to_staff_id = sqlc.arg(to_staff_id) AND status = 'open'
ORDER BY created_at, id
LIMIT 1;

-- name: CancelFollowUpForRequest :exec
UPDATE ai_timers SET status = 'cancelled'
WHERE store_id = sqlc.arg(store_id) AND inbox_id = sqlc.arg(inbox_id) AND kind = 'follow_up' AND status = 'scheduled'
  AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
  AND payload->>'request_id' = sqlc.arg(request_id)::text;

-- name: InsertClassifierCheck :exec
INSERT INTO ai_classifier_checks (tenant_id, store_id, inbox_id, session_id, tool, args, decision, source, reason, model_reply, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(inbox_id), sqlc.narg(session_id), sqlc.arg(tool),
        sqlc.arg(args)::jsonb, sqlc.arg(decision), sqlc.arg(source), sqlc.narg(reason), sqlc.narg(model_reply),
        sqlc.arg(created_at));

-- name: ExistsReminderBody :one
SELECT EXISTS (
  SELECT 1 FROM ai_outbox
  WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
    AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
    AND body = sqlc.arg(body) AND status <> 'withdrawn'
) AS exists;

-- name: ListClassifierReminders :many
SELECT tier, body, status, COALESCE(sent_at, withdrawn_at, queued_at) AS at
FROM ai_outbox
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
  AND status <> 'withdrawn'
ORDER BY queued_at DESC, id DESC
LIMIT 5;

-- name: ListQueuedDigestReminders :many
SELECT * FROM ai_outbox
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND status = 'queued' AND tier = sqlc.arg(tier) AND queued_at <= sqlc.arg(queued_before)
ORDER BY queued_at, id
LIMIT sqlc.arg(row_limit)::int;

-- name: InsertDigestOutbox :one
INSERT INTO ai_outbox (tenant_id, store_id, recipient_id, tier, subject_kind, subject_id, parent_id, body, status, session_id, queued_at, sent_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(recipient_id), sqlc.arg(tier), 'digest', sqlc.arg(subject_id),
        NULL, sqlc.arg(body), 'sent', sqlc.narg(session_id), sqlc.arg(queued_at), sqlc.arg(sent_at))
ON CONFLICT (tenant_id, store_id, subject_kind, subject_id) WHERE subject_kind = 'digest' DO NOTHING
RETURNING *;

-- name: AttachDigestNotifications :execrows
UPDATE ai_outbox SET status = 'sent', sent_at = sqlc.arg(sent_at), digest_id = sqlc.arg(digest_id)
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND id = ANY(sqlc.arg(ids)::uuid[]) AND status = 'queued' AND tier = sqlc.arg(tier)
  AND queued_at <= sqlc.arg(queued_before);

-- name: ClosingAuditActions :many
SELECT action, at FROM audit_log
WHERE store_id = sqlc.arg(store_id) AND action = ANY(sqlc.arg(actions)::text[])
  AND at >= sqlc.arg(window_from) AND at < sqlc.arg(window_to);

-- name: ListUnlinkedRedemptionTimes :many
-- 工资锁定前检查：窗口内已核销、没关联单据的团购券；调用方再按营业日筛出该月。
SELECT id, COALESCE(redeemed_at, created_at)::timestamptz AS at
FROM coupon_redemptions
WHERE store_id = sqlc.arg(store_id) AND status = 'redeemed' AND order_id IS NULL
  AND COALESCE(redeemed_at, created_at) >= sqlc.arg(from_time)
  AND COALESCE(redeemed_at, created_at) < sqlc.arg(to_time)
ORDER BY COALESCE(redeemed_at, created_at), id;

-- name: ListPendingAftersaleIDs :many
-- 工资锁定前检查：待审批售后单，最早的在前；total 是全部待审批数，limit 只截返回行数。
SELECT id, count(*) OVER ()::bigint AS total
FROM aftersales
WHERE store_id = sqlc.arg(store_id) AND status = 'pending'
ORDER BY created_at, id
LIMIT sqlc.arg(row_limit);

-- GetReminderTopicParent 取收件人在一个对象上的话题父条：没撤回、没有父条、没被汇总带走；按现有话题规则至多一条。
-- name: GetReminderTopicParent :one
SELECT id FROM ai_outbox
WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
  AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
  AND status <> 'withdrawn' AND parent_id IS NULL AND digest_id IS NULL
ORDER BY queued_at DESC, id DESC
LIMIT 1;

-- name: AnyCustomerNameInTexts :one
-- 本店顾客里有没有人的姓名或别名（至少 2 个字）出现在给定的文字里：外部工具的参数不能带顾客姓名。
SELECT (EXISTS (
    SELECT 1 FROM customers cu
    WHERE cu.store_id = sqlc.arg(store_id) AND char_length(cu.name) >= 2
      AND EXISTS (SELECT 1 FROM unnest(sqlc.arg(texts)::text[]) AS t(text) WHERE strpos(t.text, cu.name) > 0)
) OR EXISTS (
    SELECT 1 FROM aliases a
    WHERE a.store_id = sqlc.arg(store_id) AND a.kind = 'customer' AND char_length(a.alias) >= 2
      AND EXISTS (SELECT 1 FROM unnest(sqlc.arg(texts)::text[]) AS t(text) WHERE strpos(t.text, a.alias) > 0)
))::boolean AS found;

-- name: GetOutboxByID :one
SELECT * FROM ai_outbox WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id);

-- name: InsertSentReply :one
-- 直接以「已发出」写一条话题下的跟进（系统写的，不经派发和抄送）。
INSERT INTO ai_outbox (tenant_id, store_id, recipient_id, tier, subject_kind, subject_id, parent_id, body, status, queued_at, sent_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(recipient_id), 'now', sqlc.arg(subject_kind), sqlc.arg(subject_id),
        sqlc.arg(parent_id), sqlc.arg(body), 'sent', sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: InsertMemoryVersion :exec
INSERT INTO ai_memory_versions (tenant_id, store_id, inbox_id, path, content, kind, durable, existed, file_source, action, origin, event_id, actor_id, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(inbox_id), sqlc.arg(path), sqlc.arg(content), sqlc.arg(kind), sqlc.arg(durable), sqlc.arg(existed),
  sqlc.arg(file_source), sqlc.arg(action), sqlc.arg(origin), sqlc.arg(event_id), sqlc.arg(actor_id), sqlc.arg(created_at));

-- name: ListMemoryVersions :many
SELECT v.id, v.path, octet_length(v.content)::int AS bytes, v.kind, v.durable, v.existed, v.file_source, v.action, v.origin, v.event_id, v.actor_id,
  st.name AS actor_name, v.created_at
FROM ai_memory_versions v
LEFT JOIN staff st ON st.tenant_id = v.tenant_id AND st.id = v.actor_id
WHERE v.inbox_id = sqlc.arg(inbox_id) AND v.path = sqlc.arg(path)
ORDER BY v.created_at DESC, v.id DESC
LIMIT sqlc.arg(row_limit);

-- name: GetMemoryVersion :one
SELECT v.id, v.path, v.content, octet_length(v.content)::int AS bytes, v.kind, v.durable, v.existed, v.file_source, v.action, v.origin, v.event_id, v.actor_id,
  st.name AS actor_name, v.created_at
FROM ai_memory_versions v
LEFT JOIN staff st ON st.tenant_id = v.tenant_id AND st.id = v.actor_id
WHERE v.inbox_id = sqlc.arg(inbox_id) AND v.id = sqlc.arg(id);

-- name: ListDeletedMemoryFiles :many
SELECT path, last_changed_at, last_action, first_line FROM (
  SELECT DISTINCT ON (v.path) v.path, v.created_at AS last_changed_at, v.action AS last_action, v.id,
    COALESCE((SELECT split_part(e.content, E'\n', 1) FROM ai_memory_versions e
              WHERE e.inbox_id = v.inbox_id AND e.path = v.path AND e.existed
              ORDER BY e.created_at DESC, e.id DESC LIMIT 1), '')::text AS first_line
  FROM ai_memory_versions v
  WHERE v.inbox_id = sqlc.arg(inbox_id)
    AND NOT EXISTS (SELECT 1 FROM ai_memory_files f WHERE f.inbox_id = v.inbox_id AND f.path = v.path)
  ORDER BY v.path, v.created_at DESC, v.id DESC
) latest
ORDER BY last_changed_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- name: HasOpenOutboxWithBody :one
-- 同一收件人、同一对象是否已有一条未撤回（queued 或 sent）、内容完全相同的提醒；同一种迟到提醒重复扫描时不再发（#725）。
SELECT EXISTS (
  SELECT 1 FROM ai_outbox
  WHERE store_id = sqlc.arg(store_id) AND recipient_id = sqlc.arg(recipient_id)
    AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id)
    AND status <> 'withdrawn' AND body = sqlc.arg(body)
) AS exists;
