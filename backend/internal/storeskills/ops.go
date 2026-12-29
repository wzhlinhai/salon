package storeskills

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// Register 声明门店 SOP 技能建议卡的六个后台操作（都不经 ops 通道向 AI 开放，审批仅限老板）。
func Register(r *ops.Registry) {
	ops.Register(r, ops.Operation[ProposeStoreSkillInput, Proposal]{
		Name: "propose_store_skill", Summary: "提交一条待审批的门店 SOP 技能建议卡（经老板批准后才生效）",
		Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone, Handle: proposeStoreSkill,
	})
	ops.Register(r, ops.Operation[ListStoreSkillProposalsInput, ProposalList]{
		Name: "list_store_skill_proposals", Summary: "列出本店的门店 SOP 技能建议卡，可按状态筛选",
		Kind: ops.Read, Permission: ops.LoggedIn, AI: ops.AINone, Handle: listStoreSkillProposals,
	})
	ops.Register(r, ops.Operation[ApproveStoreSkillInput, Proposal]{
		Name: "approve_store_skill", Summary: "老板批准一条待审批的门店 SOP 技能建议卡并使其立即生效",
		Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone, Handle: approveStoreSkill,
	})
	ops.Register(r, ops.Operation[RejectStoreSkillInput, Proposal]{
		Name: "reject_store_skill", Summary: "老板驳回一条待审批的门店 SOP 技能建议卡（永不生效）",
		Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone, Handle: rejectStoreSkill,
	})
	ops.Register(r, ops.Operation[WithdrawStoreSkillInput, Proposal]{
		Name: "withdraw_store_skill", Summary: "提议人或老板撤回一条待审批的门店 SOP 技能建议卡",
		Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone, Handle: withdrawStoreSkill,
	})
	ops.Register(r, ops.Operation[DisableStoreSkillInput, Proposal]{
		Name: "disable_store_skill", Summary: "老板停用一条已生效的门店 SOP，AI 不再使用它",
		Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone, Handle: disableStoreSkill,
	})
}

// ProposeStoreSkillInput 是提交门店 SOP 技能建议卡的参数。
type ProposeStoreSkillInput struct {
	Slug       string   `json:"slug,omitempty" doc:"技能英文标识（小写字母开头，可含数字和下划线，2-64 位，不能与系统内置技能重名）；新建时不填，由系统生成；修改已生效的 SOP 时填它原来的标识，批准后替代旧版"`
	Title      string   `json:"title" doc:"技能标题，1-80 字，不能含顾客姓名或手机号"`
	Summary    string   `json:"summary" doc:"一句话用途，进 AI 技能目录，1-120 字，不能含顾客姓名或手机号"`
	Runs       []string `json:"runs" doc:"适用的 AI 运行范围：chat、staff、store 至少选一项"`
	Body       string   `json:"body" doc:"门店 SOP 正文，1-1500 字，不能含顾客姓名、别名或手机号"`
	SourceNote string   `json:"source_note,omitempty" doc:"可选来源说明，最多 200 字"`
}

// ListStoreSkillProposalsInput 是查询本店技能建议卡列表的参数。
type ListStoreSkillProposalsInput struct {
	Status string `json:"status,omitempty" enum:"pending,approved,rejected,withdrawn,superseded,disabled" doc:"按状态筛选；不填返回全部状态"`
}

// ProposalList 是门店技能建议卡列表。
type ProposalList struct {
	Proposals []Proposal `json:"proposals"`
}

// ApproveStoreSkillInput 是老板批准一条建议卡的参数。
type ApproveStoreSkillInput struct {
	ID     uuid.UUID `json:"id" format:"uuid" doc:"待审批建议卡的 ID"`
	Reason string    `json:"reason,omitempty" doc:"可选审批备注，最多 200 字"`
}

// RejectStoreSkillInput 是老板驳回一条建议卡的参数。
type RejectStoreSkillInput struct {
	ID     uuid.UUID `json:"id" format:"uuid" doc:"待审批建议卡的 ID"`
	Reason string    `json:"reason" doc:"驳回理由，1-200 字"`
}

// WithdrawStoreSkillInput 是撤回一条待审批建议卡的参数。
type WithdrawStoreSkillInput struct {
	ID uuid.UUID `json:"id" format:"uuid" doc:"待审批建议卡的 ID"`
}

// DisableStoreSkillInput 是老板停用一条已生效 SOP 的参数。
type DisableStoreSkillInput struct {
	ID uuid.UUID `json:"id" format:"uuid" doc:"已生效 SOP 的 ID"`
}

// newSlug 为后台新建的 SOP 生成标识；店里的人不用自己起英文名。
func newSlug() string { return "sop_" + strings.ReplaceAll(uuid.NewString(), "-", "") }

func proposeStoreSkill(ctx context.Context, env ops.Env, in *ProposeStoreSkillInput) (*Proposal, error) {
	slug := in.Slug
	if strings.TrimSpace(slug) == "" {
		slug = newSlug()
	}
	clean, err := normalizeAndValidateDraft(Draft{
		Slug:       slug,
		Title:      in.Title,
		Summary:    in.Summary,
		Runs:       in.Runs,
		Body:       in.Body,
		SourceNote: in.SourceNote,
	})
	if err != nil {
		return nil, err
	}
	if err := checkProposalPII(ctx, env.Q, env.Caller.StoreID, clean.Title, clean.Summary, clean.Body, clean.SourceNote); err != nil {
		return nil, err
	}
	row, err := env.Q.InsertStoreSkillProposal(ctx, dbgen.InsertStoreSkillProposalParams{
		TenantID:   env.Caller.TenantID,
		StoreID:    env.Caller.StoreID,
		Slug:       clean.Slug,
		Title:      clean.Title,
		Summary:    clean.Summary,
		Runs:       clean.Runs,
		Body:       clean.Body,
		SourceKind: SourceManual,
		SourceNote: clean.SourceNote,
		ProposedBy: env.Caller.StaffID,
		Now:        pgTimestamp(env.Now),
	})
	if err != nil {
		return nil, err
	}
	out := proposalFromRow(row, "", "")
	if err := audit.Record(ctx, env, "propose_store_skill", audit.StoreSkillProposalTarget(row.ID), nil, out); err != nil {
		return nil, err
	}
	return &out, nil
}

func listStoreSkillProposals(ctx context.Context, env ops.Env, in *ListStoreSkillProposalsInput) (*ProposalList, error) {
	var status *string
	if in.Status != "" {
		s := in.Status
		status = &s
	}
	rows, err := env.Q.ListStoreSkillProposals(ctx, dbgen.ListStoreSkillProposalsParams{
		StoreID: env.Caller.StoreID,
		Status:  status,
	})
	if err != nil {
		return nil, err
	}
	out := make([]Proposal, 0, len(rows))
	for _, row := range rows {
		out = append(out, proposalFromListRow(row))
	}
	return &ProposalList{Proposals: out}, nil
}

func approveStoreSkill(ctx context.Context, env ops.Env, in *ApproveStoreSkillInput) (*Proposal, error) {
	if !env.Caller.Owner {
		return nil, ops.ErrForbidden
	}
	reason := strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(reason) > maxReviewReasonRunes {
		return nil, ops.Rule("审批备注不能超过 200 字")
	}
	// 先拿门店级排队锁再锁业务行，保证同 slug 覆盖与单店生效上限校验全程串行且无 AB-BA 死锁。
	if err := env.Q.LockStoreSkillApproval(ctx, env.Caller.StoreID); err != nil {
		return nil, err
	}
	row, err := env.Q.GetStoreSkillProposalForUpdate(ctx, dbgen.GetStoreSkillProposalForUpdateParams{
		StoreID: env.Caller.StoreID,
		ID:      in.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.Status != StatusPending {
		return nil, ops.Rule("只有待审批的技能建议卡可以批准")
	}
	if ai.HasBuiltinSkill(row.Slug) {
		return nil, ops.Rule("技能标识与系统内置技能重名，请更换其他标识")
	}
	if hasControlOrNewline(row.Title) || hasControlOrNewline(row.Summary) {
		return nil, ops.Rule("技能标题和简介不能包含换行或控制字符")
	}
	if err := checkProposalPII(ctx, env.Q, env.Caller.StoreID, row.Title, row.Summary, row.Body, row.SourceNote); err != nil {
		return nil, err
	}
	otherApproved, err := env.Q.CountApprovedStoreSkillsExcludingSlug(ctx, dbgen.CountApprovedStoreSkillsExcludingSlugParams{
		StoreID: env.Caller.StoreID,
		Slug:    row.Slug,
	})
	if err != nil {
		return nil, err
	}
	if otherApproved >= MaxApprovedStoreSkills {
		return nil, ops.Rule(fmt.Sprintf("门店生效技能已达上限（最多 %d 条），请先停用不再需要的再新增", MaxApprovedStoreSkills))
	}
	now := pgTimestamp(env.Now)
	if err := env.Q.SupersedeApprovedStoreSkillBySlug(ctx, dbgen.SupersedeApprovedStoreSkillBySlugParams{
		Now:     now,
		StoreID: env.Caller.StoreID,
		Slug:    row.Slug,
	}); err != nil {
		return nil, err
	}
	reviewerID := env.Caller.StaffID
	updated, err := env.Q.ApproveStoreSkillProposal(ctx, dbgen.ApproveStoreSkillProposalParams{
		ReviewedBy:   &reviewerID,
		Now:          now,
		ReviewReason: reason,
		StoreID:      env.Caller.StoreID,
		ID:           in.ID,
	})
	if err != nil {
		return nil, err
	}
	before := proposalFromRow(row, "", "")
	after := proposalFromRow(updated, "", "")
	if err := audit.Record(ctx, env, "approve_store_skill", audit.StoreSkillProposalTarget(updated.ID), before, after); err != nil {
		return nil, err
	}
	return &after, nil
}

func rejectStoreSkill(ctx context.Context, env ops.Env, in *RejectStoreSkillInput) (*Proposal, error) {
	if !env.Caller.Owner {
		return nil, ops.ErrForbidden
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" || utf8.RuneCountInString(reason) > maxReviewReasonRunes {
		return nil, ops.Rule("驳回理由不能为空且不超过 200 字")
	}
	row, err := env.Q.GetStoreSkillProposalForUpdate(ctx, dbgen.GetStoreSkillProposalForUpdateParams{
		StoreID: env.Caller.StoreID,
		ID:      in.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.Status != StatusPending {
		return nil, ops.Rule("只有待审批的技能建议卡可以驳回")
	}
	reviewerID := env.Caller.StaffID
	updated, err := env.Q.RejectStoreSkillProposal(ctx, dbgen.RejectStoreSkillProposalParams{
		ReviewedBy:   &reviewerID,
		Now:          pgTimestamp(env.Now),
		ReviewReason: reason,
		StoreID:      env.Caller.StoreID,
		ID:           in.ID,
	})
	if err != nil {
		return nil, err
	}
	before := proposalFromRow(row, "", "")
	after := proposalFromRow(updated, "", "")
	if err := audit.Record(ctx, env, "reject_store_skill", audit.StoreSkillProposalTarget(updated.ID), before, after); err != nil {
		return nil, err
	}
	return &after, nil
}

func withdrawStoreSkill(ctx context.Context, env ops.Env, in *WithdrawStoreSkillInput) (*Proposal, error) {
	row, err := env.Q.GetStoreSkillProposalForUpdate(ctx, dbgen.GetStoreSkillProposalForUpdateParams{
		StoreID: env.Caller.StoreID,
		ID:      in.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !env.Caller.Owner && row.ProposedBy != env.Caller.StaffID {
		return nil, ops.ErrForbidden
	}
	if row.Status != StatusPending {
		return nil, ops.Rule("只有待审批的技能建议卡可以撤回")
	}
	updated, err := env.Q.WithdrawStoreSkillProposal(ctx, dbgen.WithdrawStoreSkillProposalParams{
		Now:     pgTimestamp(env.Now),
		StoreID: env.Caller.StoreID,
		ID:      in.ID,
	})
	if err != nil {
		return nil, err
	}
	before := proposalFromRow(row, "", "")
	after := proposalFromRow(updated, "", "")
	if err := audit.Record(ctx, env, "withdraw_store_skill", audit.StoreSkillProposalTarget(updated.ID), before, after); err != nil {
		return nil, err
	}
	return &after, nil
}

func disableStoreSkill(ctx context.Context, env ops.Env, in *DisableStoreSkillInput) (*Proposal, error) {
	if !env.Caller.Owner {
		return nil, ops.ErrForbidden
	}
	// 与批准用同一把门店级锁：同标识的新版正在批准时，停用排在它前面或后面，不会停在半路。
	if err := env.Q.LockStoreSkillApproval(ctx, env.Caller.StoreID); err != nil {
		return nil, err
	}
	row, err := env.Q.GetStoreSkillProposalForUpdate(ctx, dbgen.GetStoreSkillProposalForUpdateParams{
		StoreID: env.Caller.StoreID,
		ID:      in.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.Status != StatusApproved {
		return nil, ops.Rule("只有已生效的 SOP 可以停用")
	}
	updated, err := env.Q.DisableStoreSkillProposal(ctx, dbgen.DisableStoreSkillProposalParams{
		Now:     pgTimestamp(env.Now),
		StoreID: env.Caller.StoreID,
		ID:      in.ID,
	})
	if err != nil {
		return nil, err
	}
	before := proposalFromRow(row, "", "")
	after := proposalFromRow(updated, "", "")
	if err := audit.Record(ctx, env, "disable_store_skill", audit.StoreSkillProposalTarget(updated.ID), before, after); err != nil {
		return nil, err
	}
	return &after, nil
}
