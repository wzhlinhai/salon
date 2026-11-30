-- name: CreateDraft :one
INSERT INTO ai_drafts (tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at)
VALUES ($1,$2,$3,$4,$5,$6,$6,$7,'pending',$8,$9,$10) RETURNING *;

-- name: LockDraft :one
SELECT * FROM ai_drafts WHERE store_id=$1 AND id=$2 FOR NO KEY UPDATE;

-- name: GetDraft :one
SELECT * FROM ai_drafts WHERE store_id=$1 AND id=$2;

-- name: ListDrafts :many
SELECT * FROM ai_drafts WHERE store_id=$1 ORDER BY created_at, id;

-- name: SaveDraft :one
UPDATE ai_drafts SET params=$3,summary=$4,status=$5,decided_at=$6,decided_by=$7,reject_reason=$8,version=version+1
WHERE store_id=$1 AND id=$2 RETURNING *;

-- name: AddDraftEvent :exec
INSERT INTO ai_draft_events (tenant_id,store_id,draft_id,kind,before_params,before_summary,after_params,actor_id,at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9);

-- name: DraftEvents :many
SELECT * FROM ai_draft_events WHERE store_id=$1 AND draft_id=$2 ORDER BY ordinal;

-- name: DraftAuditIDs :many
SELECT id FROM audit_log WHERE store_id=$1 AND draft_id=$2 ORDER BY at,id;

-- name: ExpireStoreDrafts :exec
WITH locked AS MATERIALIZED (
 SELECT x.id FROM ai_drafts x WHERE x.store_id= @store_id AND x.status='pending' AND x.expires_at<= @now::timestamptz
 ORDER BY x.id FOR NO KEY UPDATE
), expired AS (
 UPDATE ai_drafts d SET status='expired',decided_at= @now
 FROM locked l WHERE d.id=l.id
 RETURNING d.*
)
INSERT INTO ai_draft_events (tenant_id,store_id,draft_id,kind,before_params,after_params,actor_id,at)
SELECT tenant_id,store_id,id,'expired',params,params,@actor_id,@now FROM expired;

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
