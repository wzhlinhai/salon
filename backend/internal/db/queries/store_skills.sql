-- name: LockStoreSkillApproval :exec
-- 同一门店的技能审批串行：先拿门店级排队锁，再锁建议卡业务行，避免同 slug 并发冲突及生效总数上限并发击穿，且永无 AB-BA 死锁。
SELECT pg_advisory_xact_lock(hashtextextended('store_skill:' || sqlc.arg(store_id)::uuid::text, 0));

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
-- 只读取本店已由老板批准生效（approved）的门店 SOP 技能，按 slug 排序并限制最多 30 条。
SELECT id, slug, title, summary, runs, body, reviewed_at, updated_at
FROM store_skill_proposals
WHERE store_id = sqlc.arg(store_id) AND status = 'approved'
ORDER BY slug
LIMIT 30;

-- name: CountApprovedStoreSkillsExcludingSlug :one
-- 统计本店除当前 slug 外已生效的门店 SOP 数量，用于控制单店生效技能总数上限（同 slug 覆盖升级不计新增）。
SELECT COUNT(*)::int
FROM store_skill_proposals
WHERE store_id = sqlc.arg(store_id) AND status = 'approved' AND slug <> sqlc.arg(slug);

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

-- name: DisableStoreSkillProposal :one
-- 老板停用一条已生效的门店 SOP，AI 不再使用它；谁在何时停用记在修改记录里，原审批人和备注保留。
UPDATE store_skill_proposals
SET status = 'disabled',
    updated_at = sqlc.arg(now)
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id) AND status = 'approved'
RETURNING *;
