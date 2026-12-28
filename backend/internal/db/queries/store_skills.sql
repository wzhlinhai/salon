-- name: LockStoreSkillSlug :exec
-- 同一门店同一技能标识的审批串行：避免并发批准同一 slug 时竞争唯一生效索引。
SELECT pg_advisory_xact_lock(hashtextextended('store_skill:' || sqlc.arg(store_id)::uuid::text || ':' || sqlc.arg(slug)::text, 0));

-- name: InsertStoreSkillProposal :one
-- 新建一条待审批的门店 SOP 技能建议卡；初始状态永远为 pending，绝不直接生效。
INSERT INTO store_skill_proposals (
    tenant_id, store_id, slug, title, summary, runs, body,
    source_kind, source_note, status, proposed_by, proposed_at,
    reviewed_by, reviewed_at, review_reason, updated_at
) VALUES (
    sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(slug), sqlc.arg(title), sqlc.arg(summary),
    sqlc.arg(runs)::text[], sqlc.arg(body), sqlc.arg(source_kind), sqlc.arg(source_note),
    'pending', sqlc.arg(proposed_by), sqlc.arg(now),
    NULL, NULL, '', sqlc.arg(now)
)
RETURNING *;

-- name: GetStoreSkillProposalForUpdate :one
-- 锁住本店一条技能建议卡，用于审批、驳回或撤回。
SELECT * FROM store_skill_proposals
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id)
FOR NO KEY UPDATE;

-- name: ListStoreSkillProposals :many
-- 列出本店技能建议卡，可按状态筛选，按最近更新时间倒序。
SELECT p.id, p.tenant_id, p.store_id, p.slug, p.title, p.summary, p.runs, p.body,
       p.source_kind, p.source_note, p.status, p.proposed_by, p.proposed_at,
       p.reviewed_by, p.reviewed_at, p.review_reason, p.updated_at,
       ps.name AS proposer_name,
       coalesce(rs.name, '')::text AS reviewer_name
FROM store_skill_proposals p
JOIN staff ps ON ps.tenant_id = p.tenant_id AND ps.id = p.proposed_by
LEFT JOIN staff rs ON rs.tenant_id = p.tenant_id AND rs.id = p.reviewed_by
WHERE p.store_id = sqlc.arg(store_id)
  AND (sqlc.narg(status)::text IS NULL OR p.status = sqlc.narg(status)::text)
ORDER BY p.updated_at DESC, p.id;

-- name: ListApprovedStoreSkills :many
-- 只读取本店已由老板批准生效（approved）的门店 SOP 技能，按 slug 排序。
SELECT id, slug, title, summary, runs, body, reviewed_at, updated_at
FROM store_skill_proposals
WHERE store_id = sqlc.arg(store_id) AND status = 'approved'
ORDER BY slug;

-- name: SupersedeApprovedStoreSkillBySlug :exec
-- 将本店同一 slug 此前已生效的技能标为已替代，以便新批准的版本生效。
UPDATE store_skill_proposals
SET status = 'superseded', updated_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND slug = sqlc.arg(slug) AND status = 'approved';

-- name: ApproveStoreSkillProposal :one
-- 老板批准一条待审批建议卡使其生效。
UPDATE store_skill_proposals
SET status = 'approved',
    reviewed_by = sqlc.arg(reviewed_by),
    reviewed_at = sqlc.arg(now),
    review_reason = sqlc.arg(review_reason),
    updated_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id) AND status = 'pending'
RETURNING *;

-- name: RejectStoreSkillProposal :one
-- 老板驳回一条待审批建议卡，永不生效。
UPDATE store_skill_proposals
SET status = 'rejected',
    reviewed_by = sqlc.arg(reviewed_by),
    reviewed_at = sqlc.arg(now),
    review_reason = sqlc.arg(review_reason),
    updated_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id) AND status = 'pending'
RETURNING *;

-- name: WithdrawStoreSkillProposal :one
-- 提议人或老板撤回一条待审批建议卡，永不生效。
UPDATE store_skill_proposals
SET status = 'withdrawn',
    updated_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id) AND status = 'pending'
RETURNING *;
