-- name: CreateDraft :one
INSERT INTO ai_drafts (tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at,run_id,input_digest)
VALUES ($1,$2,$3,$4,$5,$6,$6,$7,'pending',$8,$9,$10,$11,$12) RETURNING *;

-- name: LockDraft :one
SELECT * FROM ai_drafts WHERE store_id=$1 AND id=$2 FOR NO KEY UPDATE;

-- name: GetDraft :one
SELECT * FROM ai_drafts WHERE store_id=$1 AND id=$2;

-- name: ListPendingDrafts :many
SELECT * FROM ai_drafts WHERE store_id = @store_id AND status = 'pending' AND expires_at > @now
ORDER BY created_at, id;

-- name: ListDecidedDrafts :many
-- 已处理 = 待确认且未到期以外的全部（含持久化仍是 pending 但已到期的）。before_id 指向不存在或别店的草稿时比较为空，返回空页。
SELECT a.* FROM ai_drafts a
WHERE a.store_id = @store_id AND NOT (a.status = 'pending' AND a.expires_at > @now)
    AND (sqlc.narg(before_id)::uuid IS NULL OR (a.created_at, a.id) < (SELECT b.created_at, b.id FROM ai_drafts b WHERE b.id = sqlc.narg(before_id) AND b.store_id = @store_id))
ORDER BY a.created_at DESC, a.id DESC
LIMIT sqlc.arg(row_limit);

-- name: SaveDraft :one
UPDATE ai_drafts SET params=$3,summary=$4,status=$5,decided_at=$6,decided_by=$7,reject_reason=$8,reject_by_ai=$9,version=version+1
WHERE store_id=$1 AND id=$2 RETURNING *;

-- name: AddDraftEvent :exec
INSERT INTO ai_draft_events (tenant_id,store_id,draft_id,kind,before_params,before_summary,after_params,actor_id,at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9);

-- name: DraftEvents :many
SELECT * FROM ai_draft_events WHERE store_id=$1 AND draft_id=$2 ORDER BY ordinal;

-- name: DraftAuditIDs :many
SELECT id FROM audit_log WHERE store_id=$1 AND draft_id=$2 ORDER BY at,id;

-- name: SetDraftsReminder :exec
UPDATE ai_drafts SET reminder_id = sqlc.arg(reminder_id)
WHERE store_id = sqlc.arg(store_id) AND initiator = sqlc.arg(initiator)
  AND id = ANY(sqlc.arg(ids)::uuid[]) AND reminder_id IS NULL;

-- name: ListDraftsByReminders :many
SELECT * FROM ai_drafts
WHERE store_id = sqlc.arg(store_id) AND reminder_id = ANY(sqlc.arg(reminder_ids)::uuid[]) AND status = 'pending'
ORDER BY created_at, id;

-- name: CreateDraftStep :exec
INSERT INTO ai_draft_steps (tenant_id,store_id,draft_id,seq,operation,params,preview)
VALUES ($1,$2,$3,$4,$5,$6,$7);

-- name: ListDraftSteps :many
SELECT * FROM ai_draft_steps
WHERE store_id = sqlc.arg(store_id) AND draft_id = ANY(sqlc.arg(draft_ids)::uuid[])
ORDER BY draft_id, seq;

-- name: SetDraftStepResult :exec
UPDATE ai_draft_steps SET result = sqlc.arg(result)
WHERE store_id = sqlc.arg(store_id) AND draft_id = sqlc.arg(draft_id) AND seq = sqlc.arg(seq);

-- name: SetDraftResult :exec
UPDATE ai_drafts SET result = sqlc.arg(result) WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id);

-- name: ListDueDrafts :many
-- 到期仍待确认的草稿，加锁；后台扫描和起草时的批量过期共用，逐张标过期并通知。
SELECT * FROM ai_drafts
WHERE store_id = sqlc.arg(store_id) AND status = 'pending' AND expires_at <= sqlc.arg(now)::timestamptz
ORDER BY id
FOR NO KEY UPDATE;

-- name: InsertDraftFeedback :one
-- 记一条草稿结果；同一草稿同一结果已有就不写（返回无行），重复通知靠它去重。
INSERT INTO ai_draft_feedback (tenant_id, store_id, draft_id, outcome, inbox_id, subject_kind, subject_id, note, created_at, delivered_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(draft_id), sqlc.arg(outcome), sqlc.arg(inbox_id),
        sqlc.arg(subject_kind), sqlc.arg(subject_id), sqlc.arg(note), sqlc.arg(created_at), sqlc.narg(delivered_at))
ON CONFLICT (draft_id, outcome) DO NOTHING
RETURNING *;

-- name: ListUndeliveredDraftFeedback :many
-- 这个收件箱在这个对象上还没带给模型的草稿结果，按时间顺序。
SELECT * FROM ai_draft_feedback
WHERE store_id = sqlc.arg(store_id) AND inbox_id = sqlc.arg(inbox_id)
  AND subject_kind = sqlc.arg(subject_kind) AND subject_id = sqlc.arg(subject_id) AND delivered_at IS NULL
ORDER BY created_at, id;

-- name: MarkDraftFeedbackDelivered :exec
UPDATE ai_draft_feedback SET delivered_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND id = ANY(sqlc.arg(ids)::uuid[]) AND delivered_at IS NULL;

-- name: HasPendingPreDraftForSubject :one
-- 同一门店、同一对象（预约）、同一操作是否已有待确认草稿：按 params 里的 id（对象编号）和 operation 判，不限于当前提醒（#725）。
SELECT EXISTS (
  SELECT 1 FROM ai_drafts
  WHERE store_id = sqlc.arg(store_id) AND status = 'pending' AND operation = sqlc.arg(operation)
    AND (params->>'id')::uuid = sqlc.arg(subject_id)::uuid
) AS exists;


-- name: ExpirePendingDraftsForSubject :execrows
-- 对象状态变化（预约取消/到店等）后，把挂在该对象提醒下仍待确认的草稿标为过期（#725）。
UPDATE ai_drafts d SET status = 'expired'
FROM ai_outbox o
WHERE d.reminder_id = o.id AND d.store_id = $1 AND d.status = 'pending'
  AND o.subject_kind = $2 AND o.subject_id = $3;

-- name: GetAIDraftByRun :one
-- #727：同一运行、同一操作、同一输入摘要已有的草稿（重放直接返回，不再试跑/新建）。
SELECT * FROM ai_drafts
WHERE store_id = $1 AND run_id = $2 AND operation = $3 AND input_digest = $4
LIMIT 1;

-- name: LockDraftReplay :exec
-- #727：同一（门店、运行、操作、参数摘要）的起草串行化；后到的事务等先到者提交后重新查已有草稿，不撞唯一索引。
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(key)::text, 0));
