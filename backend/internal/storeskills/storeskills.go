// Package storeskills 管理门店自定义 SOP 技能建议卡与老板审批生效队列。
//
// 任何员工或 AI 提议的门店 SOP 都先以 pending 进入建议卡队列，绝不直接生效；
// 只有老板显式批准（approved）后才进入本店生效技能集，且严格拦截手机号、尾号与顾客姓名/别名。
package storeskills

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
)

// 技能建议卡状态与来源枚举。
const (
	// StatusPending 表示待老板审批，尚未生效。
	StatusPending = "pending"
	// StatusApproved 表示已由老板批准并生效。
	StatusApproved = "approved"
	// StatusRejected 表示已被老板驳回，永不生效。
	StatusRejected = "rejected"
	// StatusWithdrawn 表示已被提议人或老板撤回，永不生效。
	StatusWithdrawn = "withdrawn"
	// StatusSuperseded 表示曾生效，但已被同标识的新批准版本替代。
	StatusSuperseded = "superseded"
	// StatusDisabled 表示曾生效，但已被老板停用。
	StatusDisabled = "disabled"

	// SourceManual 表示员工在后台手动提交的建议卡。
	SourceManual = "manual"
	// SourceAIProposal 表示 AI 在对话中主动沉淀提交的建议卡（同样必须经老板批准）。
	SourceAIProposal = "ai_proposal"
	// MaxApprovedStoreSkills 是单店同时生效的自定义 SOP 技能上限（同 slug 升级替换不计新增），防止系统提示词目录无上限膨胀。
	MaxApprovedStoreSkills = 30
)

const (
	maxTitleRunes        = 80
	maxSummaryRunes      = 120
	maxSourceNoteRunes   = 200
	maxReviewReasonRunes = 200
)

var (
	slugPattern       = regexp.MustCompile(`^[a-z][a-z0-9_]{1,63}$`)
	canonicalRunOrder = []string{ai.RunKindChat, ai.RunKindStaff, ai.RunKindStore}
)

// Draft 是一张门店 SOP 技能建议卡的草稿内容。
type Draft struct {
	Slug       string
	Title      string
	Summary    string
	Runs       []string
	Body       string
	SourceNote string
}

// Proposal 是返回给后台和调用方的技能建议卡视图。
type Proposal struct {
	ID           uuid.UUID  `json:"id"`
	Slug         string     `json:"slug"`
	Title        string     `json:"title"`
	Summary      string     `json:"summary"`
	Runs         []string   `json:"runs"`
	Body         string     `json:"body"`
	SourceKind   string     `json:"source_kind" enum:"manual,ai_proposal"`
	SourceNote   string     `json:"source_note"`
	Status       string     `json:"status" enum:"pending,approved,rejected,withdrawn,superseded,disabled"`
	ProposedBy   uuid.UUID  `json:"proposed_by"`
	ProposerName string     `json:"proposer_name,omitempty"`
	ProposedAt   time.Time  `json:"proposed_at"`
	ReviewedBy   *uuid.UUID `json:"reviewed_by,omitempty"`
	ReviewerName string     `json:"reviewer_name,omitempty"`
	ReviewedAt   *time.Time `json:"reviewed_at,omitempty"`
	ReviewReason string     `json:"review_reason"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// ProposeFromAI 由 AI 对话工具提交一张门店 SOP 建议卡：强制走完整校验与隐私拦截，且只落为 pending，绝不自动生效。
func ProposeFromAI(ctx context.Context, q *dbgen.Queries, now time.Time, tenantID, storeID, staffID uuid.UUID, draft Draft) (Proposal, error) {
	clean, err := normalizeAndValidateDraft(draft)
	if err != nil {
		return Proposal{}, err
	}
	if err := checkProposalPII(ctx, q, storeID, clean.Title, clean.Summary, clean.Body, clean.SourceNote); err != nil {
		return Proposal{}, err
	}
	row, err := q.InsertStoreSkillProposal(ctx, dbgen.InsertStoreSkillProposalParams{
		TenantID:   tenantID,
		StoreID:    storeID,
		Slug:       clean.Slug,
		Title:      clean.Title,
		Summary:    clean.Summary,
		Runs:       clean.Runs,
		Body:       clean.Body,
		SourceKind: SourceAIProposal,
		SourceNote: clean.SourceNote,
		ProposedBy: staffID,
		Now:        pgTimestamp(now),
	})
	if err != nil {
		return Proposal{}, err
	}
	out := proposalFromRow(row, "", "")
	auditEnv := ops.Env{Q: q, Now: now, Caller: ops.Caller{TenantID: tenantID, StoreID: storeID, StaffID: staffID}}
	if err := audit.Record(ctx, auditEnv, "propose_store_skill", audit.StoreSkillProposalTarget(row.ID), nil, out); err != nil {
		return Proposal{}, err
	}
	return out, nil
}

// LoadApproved 返回本店已由老板批准生效（approved）的门店 SOP 技能列表，供 AI 提示与 load_skill 使用。
// 待审批、已驳回、已撤回、已替代、已停用的建议卡不返回；与系统内置技能重名的也会跳过以防覆盖内置规则。
func LoadApproved(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID) ([]ai.Skill, error) {
	rows, err := q.ListApprovedStoreSkills(ctx, storeID)
	if err != nil {
		return nil, err
	}
	out := make([]ai.Skill, 0, len(rows))
	for _, row := range rows {
		if ai.HasBuiltinSkill(row.Slug) {
			continue
		}
		out = append(out, ai.Skill{
			Name:    row.Slug,
			Summary: row.Summary,
			Runs:    slices.Clone(row.Runs),
			Body:    row.Body,
		})
	}
	return out, nil
}

// normalizeAndValidateDraft 清洗并校验建议卡字段，禁止覆盖内置技能或越界。
func normalizeAndValidateDraft(d Draft) (Draft, error) {
	slug := strings.TrimSpace(d.Slug)
	if !slugPattern.MatchString(slug) {
		return Draft{}, ops.Rule("技能标识须以小写字母开头，只含小写字母、数字和下划线，长度 2 到 64 位")
	}
	if ai.HasBuiltinSkill(slug) {
		return Draft{}, ops.Rule("技能标识与系统内置技能重名，请更换其他标识")
	}
	title := strings.TrimSpace(d.Title)
	if title == "" || utf8.RuneCountInString(title) > maxTitleRunes {
		return Draft{}, ops.Rule("技能标题不能为空且不超过 80 字")
	}
	if hasControlOrNewline(title) {
		return Draft{}, ops.Rule("技能标题不能包含换行或控制字符")
	}
	summary := strings.TrimSpace(d.Summary)
	if summary == "" || utf8.RuneCountInString(summary) > maxSummaryRunes {
		return Draft{}, ops.Rule("技能简介不能为空且不超过 120 字")
	}
	if hasControlOrNewline(summary) {
		return Draft{}, ops.Rule("技能简介不能包含换行或控制字符")
	}
	runs, err := normalizeRuns(d.Runs)
	if err != nil {
		return Draft{}, err
	}
	body := strings.TrimSpace(d.Body)
	if body == "" || utf8.RuneCountInString(body) > ai.MaxSkillRunes {
		return Draft{}, ops.Rule("技能正文不能为空且不超过 1500 字")
	}
	sourceNote := strings.TrimSpace(d.SourceNote)
	if utf8.RuneCountInString(sourceNote) > maxSourceNoteRunes {
		return Draft{}, ops.Rule("来源说明不能超过 200 字")
	}
	return Draft{
		Slug:       slug,
		Title:      title,
		Summary:    summary,
		Runs:       runs,
		Body:       body,
		SourceNote: sourceNote,
	}, nil
}

func normalizeRuns(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, ops.Rule("适用运行范围至少选一项，且只能是 chat、staff、store")
	}
	seen := make(map[string]bool, len(raw))
	for _, r := range raw {
		v := strings.TrimSpace(r)
		if !slices.Contains(canonicalRunOrder, v) {
			return nil, ops.Rule("适用运行范围至少选一项，且只能是 chat、staff、store")
		}
		seen[v] = true
	}
	out := make([]string, 0, len(seen))
	for _, r := range canonicalRunOrder {
		if seen[r] {
			out = append(out, r)
		}
	}
	return out, nil
}

func hasControlOrNewline(s string) bool {
	for _, r := range s {
		if r == '\n' || r == '\r' || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// checkProposalPII 严格拦截建议卡所有文本字段中的手机号、打码手机号/尾号以及本店顾客姓名与别名（本店员工姓名/别名允许出现）。
func checkProposalPII(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, fields ...string) error {
	combined := strings.Join(fields, "\n")
	if strings.TrimSpace(combined) == "" {
		return nil
	}
	for _, text := range fields {
		if text == "" {
			continue
		}
		if privacy.ContainsPhone(text) {
			return ops.Rule("技能建议不能包含手机号")
		}
		if privacy.ContainsMaskedPhone(text) {
			return ops.Rule("技能建议不能包含打码手机号或手机尾号")
		}
	}
	staffSet, err := ai.LoadStaffNameSet(ctx, q, storeID)
	if err != nil {
		return err
	}
	have := map[uuid.UUID]bool{}
	found, err := ai.FindCustomersMentionedInText(ctx, q, storeID, combined, staffSet, have)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return nil
	}
	names, err := ai.LoadCustomerNamesByIDs(ctx, q, storeID, found)
	if err != nil {
		return err
	}
	aliases, err := ai.LoadCustomerAliasesByIDs(ctx, q, storeID, found, staffSet)
	if err != nil {
		return err
	}
	for _, id := range found {
		if name := strings.TrimSpace(names[id]); name != "" && !staffSet[strings.ToLower(name)] && ai.NameInText(combined, name) {
			return ops.Rule("技能建议不能包含顾客姓名或别名，请改写为通用做法")
		}
		for _, alias := range aliases[id] {
			if ai.NameInText(combined, alias) {
				return ops.Rule("技能建议不能包含顾客姓名或别名，请改写为通用做法")
			}
		}
	}
	return nil
}

func pgTimestamp(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

func proposalFromRow(row dbgen.StoreSkillProposal, proposerName, reviewerName string) Proposal {
	var reviewedAt *time.Time
	if row.ReviewedAt.Valid {
		t := row.ReviewedAt.Time
		reviewedAt = &t
	}
	runs := slices.Clone(row.Runs)
	if runs == nil {
		runs = []string{}
	}
	return Proposal{
		ID:           row.ID,
		Slug:         row.Slug,
		Title:        row.Title,
		Summary:      row.Summary,
		Runs:         runs,
		Body:         row.Body,
		SourceKind:   row.SourceKind,
		SourceNote:   row.SourceNote,
		Status:       row.Status,
		ProposedBy:   row.ProposedBy,
		ProposerName: proposerName,
		ProposedAt:   row.ProposedAt.Time,
		ReviewedBy:   row.ReviewedBy,
		ReviewerName: reviewerName,
		ReviewedAt:   reviewedAt,
		ReviewReason: row.ReviewReason,
		UpdatedAt:    row.UpdatedAt.Time,
	}
}

func proposalFromListRow(row dbgen.ListStoreSkillProposalsRow) Proposal {
	return proposalFromRow(dbgen.StoreSkillProposal{
		ID:           row.ID,
		TenantID:     row.TenantID,
		StoreID:      row.StoreID,
		Slug:         row.Slug,
		Title:        row.Title,
		Summary:      row.Summary,
		Runs:         row.Runs,
		Body:         row.Body,
		SourceKind:   row.SourceKind,
		SourceNote:   row.SourceNote,
		Status:       row.Status,
		ProposedBy:   row.ProposedBy,
		ProposedAt:   row.ProposedAt,
		ReviewedBy:   row.ReviewedBy,
		ReviewedAt:   row.ReviewedAt,
		ReviewReason: row.ReviewReason,
		UpdatedAt:    row.UpdatedAt,
	}, row.ProposerName, row.ReviewerName)
}
