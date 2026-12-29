// Package drafts 保存 AI 草稿，由人确认后在同一事务执行目标操作。
package drafts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// Draft 是草稿的当前内容；原始参数始终保留。
type Draft struct {
	ID             uuid.UUID       `json:"id"`
	Initiator      uuid.UUID       `json:"initiator"`
	Operation      string          `json:"operation"`
	Utterance      string          `json:"utterance" aitext:"staff"`
	Params         json.RawMessage `json:"params" aitext:"staff"`
	OriginalParams json.RawMessage `json:"original_params" aitext:"staff"`
	Summary        string          `json:"summary" aitext:"staff"`
	Status         string          `json:"status"`
	Version        int32           `json:"version"`
	BusinessDate   string          `json:"business_date"`
	ExpiresAt      time.Time       `json:"expires_at"`
	CreatedAt      time.Time       `json:"created_at"`
	DecidedAt      *time.Time      `json:"decided_at"`
	DecidedBy      *uuid.UUID      `json:"decided_by"`
	RejectReason   *string         `json:"reject_reason" aitext:"staff"`
	CanConfirm     bool            `json:"can_confirm" doc:"调用者现在能确认这张草稿：待确认且未过期，并且按确认时同一套权限检查能通过"`
	ReminderID     *uuid.UUID      `json:"reminder_id" nullable:"true" doc:"员工收件箱运行因为这条 AI 提醒（话题父条）起草时记下；其余草稿为空"`
	HighRisk       bool            `json:"high_risk" doc:"高风险草稿：目标操作会改变应收或实收金额、卡余额或剩余次数、欠款、员工业绩或提成；草稿组里任一步是就算整组是。确认前用代码预览核对，门店开了双人确认时必须另一人确认"`
	Steps          []DraftStep     `json:"steps,omitempty" doc:"草稿组的各步；只有组合草稿（operation 为 compose_draft）有这个字段，单张草稿省略它"`
	Changes        []string        `json:"changes" enum:"orders,appointments,customers,cards,rotation,attendance,payroll,closing,catalog,staff,settings" doc:"确认后会改动的数据域（工单 #616）：前端确认成功后让订阅这些数据域的页面重新取数；草稿组是各步的并集"`
}

// Event 是一次只追加的草稿变更。
type Event struct {
	ID            uuid.UUID       `json:"id"`
	Kind          string          `json:"kind"`
	BeforeParams  json.RawMessage `json:"before_params" aitext:"staff"`
	BeforeSummary *string         `json:"before_summary" aitext:"staff"`
	AfterParams   json.RawMessage `json:"after_params" aitext:"staff"`
	ActorID       uuid.UUID       `json:"actor_id"`
	At            time.Time       `json:"at"`
}

// Detail 包含草稿、完整变更历史、产生的业务日志标识和只读预览。
type Detail struct {
	Draft
	Events       []Event         `json:"events"`
	AuditLogIDs  []uuid.UUID     `json:"audit_log_ids"`
	Preview      json.RawMessage `json:"preview,omitempty" aitext:"staff"`
	PreviewError string          `json:"preview_error,omitempty"`
}

// DraftView 是草稿的当前状态和只读预览，供 AI 回答和 AI 对话历史共用。
type DraftView struct {
	Draft
	Preview      json.RawMessage `json:"preview,omitempty" aitext:"staff"`
	PreviewError string          `json:"preview_error,omitempty"`
}

// CreateInput 是人工或模型提供的原始起草内容。
type CreateInput struct {
	Operation string         `json:"operation" minLength:"1"`
	Params    map[string]any `json:"params"`
	Utterance string         `json:"utterance"`
	Summary   string         `json:"summary" maxLength:"200" doc:"面向人的草稿摘要"`
}

// IDInput 指定一张草稿。
type IDInput struct {
	ID uuid.UUID `json:"id"`
}

// ConfirmInput 指定要确认的草稿及其查看时的版本。
type ConfirmInput struct {
	ID      uuid.UUID `json:"id"`
	Version int32     `json:"version" minimum:"1"`
}

// UpdateInput 是确认前的人工作业参数和改写后的摘要。
type UpdateInput struct {
	ID      uuid.UUID      `json:"id"`
	Params  map[string]any `json:"params"`
	Summary string         `json:"summary" maxLength:"200" doc:"改写后的面向人的草稿摘要"`
}

// RejectInput 保存拒绝原因。
type RejectInput struct {
	ID     uuid.UUID `json:"id"`
	Reason string    `json:"reason" minLength:"1"`
}

// ListDraftsInput 是 list_drafts 的参数。
type ListDraftsInput struct {
	Status   string     `json:"status,omitempty" enum:"pending,decided" doc:"pending（不填即此）：未过期的待确认草稿，不分页，按创建时刻和 ID 升序；decided：其余全部（已确认、改后确认、已拒绝、已过期，含已到期但还没落库的），最新的在前，每页 50 条"`
	BeforeID *uuid.UUID `json:"before_id,omitempty" doc:"只对 decided 有用：上一页最后一条的 ID，只看比它更早的；不填为最新一页。这一页不满 50 条就是到底了；ID 不存在或不是本店草稿返回空页"`
}

// DraftStatusPending 和 DraftStatusDecided 是 list_drafts 的两种取法。
const (
	DraftStatusPending = "pending"
	DraftStatusDecided = "decided"
)

// decidedPageSize 是已处理草稿每页的条数。
const decidedPageSize = 50

// decidedBatch 是已处理草稿每次从库里取的条数；可见性在 Go 里过滤，一批里看不到的多就再取一批。
const decidedBatch = 100

// List 是可见草稿列表：待确认按创建时刻和 ID 升序，已处理最新的在前。
type List struct {
	Drafts []Draft `json:"drafts"`
}

type service struct{ registry *ops.Registry }

// Register 注册草稿操作并接入 AI 写操作的起草路径；确认仅向人开放。
func Register(r *ops.Registry) {
	s := service{registry: r}
	r.SetDraftCreator(s.create)
	r.SetDraftEditor(s.editable)
	ops.Register(r, ops.Operation[ComposeInput, Draft]{Name: ops.ComposeDraft, Summary: "起草一组多步写操作，整组一次确认", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AIManageDraft, Compaction: ops.CompactionMeta{Entity: "draft"}, Handle: s.compose})
	ops.Register(r, ops.Operation[CreateInput, Draft]{Name: "create_draft", Summary: "创建待确认草稿", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AIManageDraft, Compaction: ops.CompactionMeta{Entity: "draft"}, Handle: func(ctx context.Context, env ops.Env, in *CreateInput) (*Draft, error) {
		params, err := json.Marshal(in.Params)
		if err != nil {
			return nil, err
		}
		out, err := s.create(ctx, env, in.Operation, params, in.Utterance, in.Summary)
		if err != nil {
			return nil, err
		}
		return out.(*Draft), nil
	}})
	ops.Register(r, ops.Operation[ListDraftsInput, List]{Name: "list_drafts", Summary: "查看可见草稿：默认只列待确认的（status=pending）；status=decided 列已确认、拒绝、过期的，最新的在前，每页 50 条，用 before_id 翻页", Kind: ops.Read, Permission: ops.LoggedIn, AI: ops.AIDirect, Handle: s.list})
	ops.Register(r, ops.Operation[IDInput, Detail]{Name: "get_draft", Summary: "查看草稿与留痕", Kind: ops.Read, Permission: ops.LoggedIn, AI: ops.AIDirect, Compaction: ops.CompactionMeta{Entity: "draft"}, Handle: s.get})
	ops.Register(r, ops.Operation[UpdateInput, Draft]{Name: "update_draft_params", Summary: "修改待确认草稿参数和摘要", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AIManageDraft, Compaction: ops.CompactionMeta{Entity: "draft", MutatesAmount: []string{"draft_id", "id"}}, Handle: s.update})
	ops.Register(r, ops.Operation[ConfirmInput, Draft]{Name: "confirm_draft", Summary: "由人复检权限并确认执行草稿", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone, Compaction: ops.CompactionMeta{Entity: "draft"}, Handle: s.confirm})
	ops.Register(r, ops.Operation[RejectInput, Draft]{Name: "reject_draft", Summary: "拒绝草稿并保存原因", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AIManageDraft, Compaction: ops.CompactionMeta{Entity: "draft", Invalidates: []string{"draft_id", "id"}}, Handle: s.reject})
}

// draftChanges 是草稿确认后改动的数据域：单张草稿取目标操作登记的，草稿组取各步的并集（按 ops.Domains 的顺序）。
func draftChanges(operation string, steps []dbgen.AiDraftStep) []string {
	if len(steps) == 0 {
		return ops.ChangesOf(operation)
	}
	seen := map[string]bool{}
	for _, step := range steps {
		for _, d := range ops.ChangesOf(step.Operation) {
			seen[d] = true
		}
	}
	out := []string{}
	for _, d := range ops.Domains {
		if seen[d] {
			out = append(out, d)
		}
	}
	return out
}

func stamp(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

// view 是草稿给调用者看的样子：参数按权限打码，pending 且到期的算 expired，
// can_confirm 按确认时同一套检查算出调用者现在能不能确认；dual 是门店是否开了高风险草稿双人确认，由调用方每次请求读一次。
func (s service) view(env ops.Env, d dbgen.AiDraft, steps []dbgen.AiDraftStep, dual bool) (*Draft, error) {
	out := &Draft{HighRisk: s.highRisk(d.Operation, steps), ID: d.ID, Initiator: d.Initiator, Operation: d.Operation, Utterance: d.Utterance, Params: d.Params, OriginalParams: d.OriginalParams, Summary: d.Summary, Status: d.Status, Version: d.Version, BusinessDate: d.BusinessDate.Time.Format(time.DateOnly), ExpiresAt: d.ExpiresAt.Time, CreatedAt: d.CreatedAt.Time, DecidedBy: d.DecidedBy, RejectReason: d.RejectReason, ReminderID: d.ReminderID, Changes: draftChanges(d.Operation, steps)}
	// 员工原话、摘要和改前摘要是自由文本：没有完整手机号权限的调用者（含 AI 通道，Caller.Has 对 AI 通道永远没有这项权限）只能看到打码后的文字，库里的原值不动（#735）。
	if !env.Caller.Has(perm.CustomerFullPhone) {
		out.Utterance = privacy.MaskPhonesInText(out.Utterance)
		out.Summary = privacy.MaskPhonesInText(out.Summary)
	}
	if out.Status == "pending" && !env.Now.Before(d.ExpiresAt.Time) {
		out.Status = "expired"
	}
	// 确认（confirm）要求可见，再用 PrepareDraft 同一个检查（权限、附加权限、参数）复检；这里只检查、不执行。
	// 草稿组的参数带着引用、做不了 schema 校验，这里只查每一步的权限；参数在确认时换完引用再校验。
	// 门店开了双人确认时，发起人自己的高风险草稿确认不了（见 needsOtherConfirmer），can_confirm 也要是 false。
	permitted := out.Status == "pending" && s.visible(env, d, steps) && !s.needsOtherConfirmer(env.Caller, d, steps, dual)
	if d.Operation == ops.ComposeDraft {
		out.CanConfirm = permitted && s.groupCanConfirm(env.Caller, steps)
	} else {
		out.CanConfirm = permitted && s.registry.CheckDraft(env.Caller, d.Operation, d.Params) == nil
	}
	if d.DecidedAt.Valid {
		out.DecidedAt = &d.DecidedAt.Time
	}
	var err error
	out.Params, err = redact(env, out.Params)
	if err != nil {
		return nil, err
	}
	out.OriginalParams, err = redact(env, out.OriginalParams)
	if err != nil {
		return nil, err
	}
	out.Steps, err = s.stepViews(env, steps)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func redact(env ops.Env, raw json.RawMessage) (json.RawMessage, error) {
	if env.Caller.Has(perm.CustomerFullPhone) {
		return raw, nil
	}
	return audit.MaskPhones(raw)
}

// dualConfirm 读门店现在是否开了高风险草稿双人确认；一次请求读一次，别在循环里每张草稿读。
func dualConfirm(ctx context.Context, env ops.Env) (bool, error) {
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return false, err
	}
	rules, err := settings.Effective(ctx, env.Q, env.Caller.StoreID, day)
	if err != nil {
		return false, err
	}
	return rules.DraftDualConfirm(), nil
}

// needsOtherConfirmer 报告这张草稿是不是得由别人确认、而调用者恰是发起人：门店开了双人确认（dual），
// 草稿是高风险的，发起人是调用者。confirm 拒绝和 view 的 can_confirm 共用这一个判断。
func (s service) needsOtherConfirmer(caller ops.Caller, d dbgen.AiDraft, steps []dbgen.AiDraftStep, dual bool) bool {
	return dual && d.Initiator == caller.StaffID && s.highRisk(d.Operation, steps)
}

// viewOne 读一次双人确认设置再出一张草稿的视图，给单张草稿的路径用。
func (s service) viewOne(ctx context.Context, env ops.Env, d dbgen.AiDraft, steps []dbgen.AiDraftStep) (*Draft, error) {
	dual, err := dualConfirm(ctx, env)
	if err != nil {
		return nil, err
	}
	return s.view(env, d, steps, dual)
}

// ViewsByIDs 按 ID 批量读取调用者现在可见的草稿，附带当前状态和预览。
// 不存在或不可见的草稿直接略去；只对仍为 pending 的草稿生成预览。
func ViewsByIDs(ctx context.Context, registry *ops.Registry, env ops.Env, ids []uuid.UUID) (map[uuid.UUID]DraftView, error) {
	out := map[uuid.UUID]DraftView{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := env.Q.DraftsByIDs(ctx, dbgen.DraftsByIDsParams{StoreID: env.Caller.StoreID, Column2: ids})
	if err != nil {
		return nil, err
	}
	steps, err := loadSteps(ctx, env, rows)
	if err != nil {
		return nil, err
	}
	dual, err := dualConfirm(ctx, env)
	if err != nil {
		return nil, err
	}
	s := service{registry: registry}
	for _, d := range rows {
		if !s.visible(env, d, steps[d.ID]) {
			continue
		}
		item, err := s.view(env, d, steps[d.ID], dual)
		if err != nil {
			return nil, err
		}
		v := DraftView{Draft: *item}
		// 草稿组不另算预览，用各步自己的 preview。
		if item.Status == "pending" && d.Operation != ops.ComposeDraft {
			v.Preview, err = PreviewDraft(ctx, registry, env, d.Operation, d.Params)
			if err != nil {
				if ops.StatusOf(err) >= 500 {
					return nil, err
				}
				v.PreviewError = err.Error()
			}
		}
		out[item.ID] = v
	}
	return out, nil
}

// PendingByReminders 一次查询取调用者现在能在待确认里看到并处理的草稿，按提醒（话题父条）编号分组：
// 只含 pending 且未过期、按草稿可见规则本人看得到的；过期、已决定和别人看不到的都不在里面。
func PendingByReminders(ctx context.Context, registry *ops.Registry, env ops.Env, reminderIDs []uuid.UUID) (map[uuid.UUID][]Draft, error) {
	out := map[uuid.UUID][]Draft{}
	if len(reminderIDs) == 0 {
		return out, nil
	}
	rows, err := env.Q.ListDraftsByReminders(ctx, dbgen.ListDraftsByRemindersParams{StoreID: env.Caller.StoreID, ReminderIds: reminderIDs})
	if err != nil {
		return nil, err
	}
	steps, err := loadSteps(ctx, env, rows)
	if err != nil {
		return nil, err
	}
	dual, err := dualConfirm(ctx, env)
	if err != nil {
		return nil, err
	}
	s := service{registry: registry}
	for _, d := range rows {
		if d.ReminderID == nil || !s.visible(env, d, steps[d.ID]) {
			continue
		}
		item, err := s.view(env, d, steps[d.ID], dual)
		if err != nil {
			return nil, err
		}
		if item.Status != "pending" {
			continue
		}
		out[*d.ReminderID] = append(out[*d.ReminderID], *item)
	}
	return out, nil
}

// PreviewDraft 生成草稿预览并按调用者权限打码；没有预览时返回 nil。
func PreviewDraft(ctx context.Context, registry *ops.Registry, env ops.Env, operation string, params json.RawMessage) (json.RawMessage, error) {
	preview, err := registry.PreviewDraft(ctx, env, operation, params)
	if err != nil {
		return nil, err
	}
	return redact(env, preview)
}

func (s service) create(ctx context.Context, env ops.Env, name string, params json.RawMessage, utterance, summary string) (any, error) {
	if err := s.registry.CheckDraft(env.Caller, name, params); err != nil {
		return nil, err
	}
	if err := checkSummaryLen(summary); err != nil {
		return nil, err
	}
	runID, digest := runIdempotency(ctx, name, params)
	// #727 重放幂等：同一运行、同一操作、同一参数摘要已有草稿时直接返回已有草稿（不再试跑、不再新建；重放的工具结果与原来一致）。
	// 有运行编号时先取该（运行,操作,摘要）的事务咨询锁：并发重放排队，后到者在本事务里重新查能看到先提交的那张；
	// 唯一索引仍兜底（如果出现冲突会回滚并返回错误，但不会出现事务内被中止后再查库的 25P02）。
	if runID != nil {
		if err := env.Q.LockDraftReplay(ctx, draftReplayLockKey(env, runID, name, digest)); err != nil {
			return nil, err
		}
	}
	if existing, ok, err := s.findRunDraft(ctx, env, runID, name, digest); err != nil {
		return nil, err
	} else if ok {
		return s.viewOne(ctx, env, existing, nil)
	}
	if err := s.trialSingle(ctx, env, name, params); err != nil {
		return nil, err
	}
	d, err := s.createRow(ctx, env, name, params, utterance, summary, runID, digest)
	if err != nil {
		return nil, err
	}
	return s.viewOne(ctx, env, d, nil)
}

// runIdempotency 返回当前工具调用所属运行编号和（操作,参数）摘要；没有运行编号（HTTP/测试/评测）时为 nil，不做去重。
func runIdempotency(ctx context.Context, operation string, params json.RawMessage) (*uuid.UUID, *string) {
	id := aidirect.RunIDFromContext(ctx)
	if id == uuid.Nil {
		return nil, nil
	}
	buf := make([]byte, 0, len(operation)+1+len(params))
	buf = append(buf, operation...)
	buf = append(buf, '\n')
	buf = append(buf, params...)
	sum := sha256.Sum256(buf)
	digest := hex.EncodeToString(sum[:])
	return &id, &digest
}

// draftReplayLockKey 是起草重放咨询锁的键（#727）：同门店、运行、操作、参数摘要的事务互斥。
func draftReplayLockKey(env ops.Env, runID *uuid.UUID, operation string, digest *string) string {
	return fmt.Sprintf("draft-run:%s:%s:%s:%s", env.Caller.StoreID, runID.String(), operation, *digest)
}

// findRunDraft 查同一运行、操作、参数摘要的已有草稿（#727 重放）；包含该草稿的步骤（草稿组）。
func (s service) findRunDraft(ctx context.Context, env ops.Env, runID *uuid.UUID, operation string, digest *string) (dbgen.AiDraft, bool, error) {
	if runID == nil || digest == nil {
		return dbgen.AiDraft{}, false, nil
	}
	row, err := env.Q.GetAIDraftByRun(ctx, dbgen.GetAIDraftByRunParams{StoreID: env.Caller.StoreID, RunID: runID, Operation: operation, InputDigest: digest})
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.AiDraft{}, false, nil
	}
	if err != nil {
		return dbgen.AiDraft{}, false, err
	}
	return row, true, nil
}

// businessDay 取当前营业日和它的草稿过期时刻。
func businessDay(ctx context.Context, env ops.Env) (time.Time, time.Time, error) {
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	deadline, err := settings.BusinessDayDeadline(ctx, env.Q, env.Caller.StoreID, day)
	return day, deadline, err
}

// maxSummaryRunes 是草稿摘要最多的字符数，创建和修改共用。
const maxSummaryRunes = 200

func checkSummaryLen(summary string) error {
	if utf8.RuneCountInString(summary) > maxSummaryRunes {
		return &ops.ToolError{Messages: []string{fmt.Sprintf("草稿摘要最多 %d 字", maxSummaryRunes)}}
	}
	return nil
}

func checkUpdatedSummary(summary string) (string, error) {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return "", &ops.ToolError{Messages: []string{"草稿摘要不能为空"}}
	}
	if err := checkSummaryLen(summary); err != nil {
		return "", err
	}
	return summary, nil
}

func event(ctx context.Context, env ops.Env, d dbgen.AiDraft, kind string, before []byte, beforeSummary *string) error {
	return eventBy(ctx, env, d, kind, before, beforeSummary, env.Caller.StaffID)
}

func eventBy(ctx context.Context, env ops.Env, d dbgen.AiDraft, kind string, before []byte, beforeSummary *string, actor uuid.UUID) error {
	return env.Q.AddDraftEvent(ctx, dbgen.AddDraftEventParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, DraftID: d.ID, Kind: kind, BeforeParams: before, BeforeSummary: beforeSummary, AfterParams: d.Params, ActorID: actor, At: stamp(env.Now)})
}

func save(ctx context.Context, env ops.Env, d dbgen.AiDraft) (dbgen.AiDraft, error) {
	return env.Q.SaveDraft(ctx, dbgen.SaveDraftParams{StoreID: env.Caller.StoreID, ID: d.ID, Params: d.Params, Summary: d.Summary, Status: d.Status, DecidedAt: d.DecidedAt, DecidedBy: d.DecidedBy, RejectReason: d.RejectReason, RejectByAi: d.RejectByAi})
}

func (s service) visible(env ops.Env, d dbgen.AiDraft, steps []dbgen.AiDraftStep) bool {
	if d.Initiator == env.Caller.StaffID {
		return true
	}
	if d.Operation == ops.ComposeDraft {
		return s.groupVisible(env.Caller, steps)
	}
	ok, err := s.registry.DraftVisible(env.Caller, d.Operation)
	return err == nil && ok
}

// lock 在锁内重读并持久化过期；不可见目标不泄露内容。
func (s service) lock(ctx context.Context, env ops.Env, id uuid.UUID, requireVisible bool) (dbgen.AiDraft, []dbgen.AiDraftStep, error) {
	d, err := env.Q.LockDraft(ctx, dbgen.LockDraftParams{StoreID: env.Caller.StoreID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return d, nil, ops.ErrNotFound
	}
	if err != nil {
		return d, nil, err
	}
	steps, err := stepsOf(ctx, env, d)
	if err != nil {
		return d, nil, err
	}
	if requireVisible && !s.visible(env, d, steps) {
		return d, nil, ops.ErrNotFound
	}
	d, err = s.persistExpiry(ctx, env, d)
	return d, steps, err
}

func (s service) persistExpiry(ctx context.Context, env ops.Env, d dbgen.AiDraft) (dbgen.AiDraft, error) {
	if d.Status == "pending" && !env.Now.Before(d.ExpiresAt.Time) {
		return s.markExpired(ctx, env, d)
	}
	return d, nil
}

func pending(d dbgen.AiDraft) error {
	if d.Status == "expired" {
		return ops.CommitRule("草稿已过期，请重新起草")
	}
	if d.Status != "pending" {
		return ops.Rule("草稿不是待确认状态")
	}
	return nil
}

func (s service) list(ctx context.Context, env ops.Env, in *ListDraftsInput) (*List, error) {
	dual, err := dualConfirm(ctx, env)
	if err != nil {
		return nil, err
	}
	// status 的取值由参数 schema 限定为 pending、decided，不填按 pending。
	if in.Status == DraftStatusDecided {
		return s.listDecided(ctx, env, in.BeforeID, dual)
	}
	rows, err := env.Q.ListPendingDrafts(ctx, dbgen.ListPendingDraftsParams{StoreID: env.Caller.StoreID, Now: stamp(env.Now)})
	if err != nil {
		return nil, err
	}
	return s.visibleViews(ctx, env, rows, dual, -1)
}

// listDecided 取一页已处理的草稿，最新的在前：一页凑满 decidedPageSize 条调用者看得到的，库里取出的批里看不到的跳过、接着往前取；
// 不满一页就是到底了。
func (s service) listDecided(ctx context.Context, env ops.Env, before *uuid.UUID, dual bool) (*List, error) {
	out := &List{Drafts: []Draft{}}
	for len(out.Drafts) < decidedPageSize {
		rows, err := env.Q.ListDecidedDrafts(ctx, dbgen.ListDecidedDraftsParams{StoreID: env.Caller.StoreID, Now: stamp(env.Now), BeforeID: before, RowLimit: decidedBatch})
		if err != nil {
			return nil, err
		}
		page, err := s.visibleViews(ctx, env, rows, dual, decidedPageSize-len(out.Drafts))
		if err != nil {
			return nil, err
		}
		out.Drafts = append(out.Drafts, page.Drafts...)
		if len(rows) < decidedBatch {
			break
		}
		// 凑满时停在最后一条可见的上，下一页从它之后开始。
		if len(out.Drafts) >= decidedPageSize {
			break
		}
		before = &rows[len(rows)-1].ID
	}
	return out, nil
}

// visibleViews 把一批草稿里调用者看得到的出成视图，最多 limit 条（负数不限）。
func (s service) visibleViews(ctx context.Context, env ops.Env, rows []dbgen.AiDraft, dual bool, limit int) (*List, error) {
	steps, err := loadSteps(ctx, env, rows)
	if err != nil {
		return nil, err
	}
	out := &List{Drafts: []Draft{}}
	for _, d := range rows {
		if limit >= 0 && len(out.Drafts) >= limit {
			break
		}
		if !s.visible(env, d, steps[d.ID]) {
			continue
		}
		item, err := s.view(env, d, steps[d.ID], dual)
		if err != nil {
			return nil, err
		}
		out.Drafts = append(out.Drafts, *item)
	}
	return out, nil
}

func (s service) get(ctx context.Context, env ops.Env, in *IDInput) (*Detail, error) {
	d, err := env.Q.GetDraft(ctx, dbgen.GetDraftParams{StoreID: env.Caller.StoreID, ID: in.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	steps, err := stepsOf(ctx, env, d)
	if err != nil {
		return nil, err
	}
	if !s.visible(env, d, steps) {
		return nil, ops.ErrNotFound
	}
	rows, err := env.Q.DraftEvents(ctx, dbgen.DraftEventsParams{StoreID: env.Caller.StoreID, DraftID: d.ID})
	if err != nil {
		return nil, err
	}
	ids, err := env.Q.DraftAuditIDs(ctx, dbgen.DraftAuditIDsParams{StoreID: env.Caller.StoreID, DraftID: &d.ID})
	if err != nil {
		return nil, err
	}
	item, err := s.viewOne(ctx, env, d, steps)
	if err != nil {
		return nil, err
	}
	out := &Detail{Draft: *item, Events: []Event{}, AuditLogIDs: append([]uuid.UUID{}, ids...)}
	if d.Operation != ops.ComposeDraft {
		out.Preview, err = PreviewDraft(ctx, s.registry, env, d.Operation, d.Params)
		if err != nil {
			if ops.StatusOf(err) >= 500 {
				return nil, err
			}
			out.PreviewError = err.Error()
		}
	}
	for _, e := range rows {
		e.BeforeParams, err = redact(env, e.BeforeParams)
		if err != nil {
			return nil, err
		}
		e.AfterParams, err = redact(env, e.AfterParams)
		if err != nil {
			return nil, err
		}
		var beforeSummary *string
		if e.BeforeSummary != nil {
			if env.Caller.Has(perm.CustomerFullPhone) {
				beforeSummary = e.BeforeSummary
			} else {
				masked := privacy.MaskPhonesInText(*e.BeforeSummary)
				beforeSummary = &masked
			}
		}
		out.Events = append(out.Events, Event{ID: e.ID, Kind: e.Kind, BeforeParams: e.BeforeParams, BeforeSummary: beforeSummary, AfterParams: e.AfterParams, ActorID: e.ActorID, At: e.At.Time})
	}
	return out, nil
}

// editable 在锁内按修改的可见性和状态规则加载草稿；错误与 update_draft_params 相同。
func (s service) editable(ctx context.Context, env ops.Env, id uuid.UUID) error {
	d, _, err := s.lock(ctx, env, id, true)
	if err != nil {
		return err
	}
	if err := pending(d); err != nil {
		return err
	}
	if d.Operation == ops.ComposeDraft {
		return ops.Rule(composeNotEditable)
	}
	return nil
}

// composeNotEditable 是草稿组被要求修改时的提示：步骤带着引用，不能只改某一步。
const composeNotEditable = "组合草稿不能改，请拒绝后重新起草"

func (s service) update(ctx context.Context, env ops.Env, in *UpdateInput) (*Draft, error) {
	d, _, err := s.lock(ctx, env, in.ID, true)
	if err != nil {
		return nil, err
	}
	if err := pending(d); err != nil {
		return nil, err
	}
	if d.Operation == ops.ComposeDraft {
		return nil, ops.Rule(composeNotEditable)
	}
	summary, err := checkUpdatedSummary(in.Summary)
	if err != nil {
		return nil, err
	}
	if !env.Caller.Has(perm.CustomerFullPhone) {
		masked, err := restoreMaskedPhones(d.Params, in.Params)
		if err != nil {
			return nil, err
		}
		if masked {
			return nil, ops.Rule("手机号不完整，请填写完整号码或保持原样")
		}
	}
	params, err := json.Marshal(in.Params)
	if err != nil {
		return nil, err
	}
	// 发起人可能已失去权限，仍可整理参数；执行权限在确认时复检。
	if err := s.registry.ValidateDraftParams(d.Operation, params); err != nil {
		return nil, err
	}
	// 改完的参数也要试跑一遍；编辑人没有执行权限时（发起人可能已失权）只整理参数，不试跑，执行权限在确认时复检。
	if s.registry.CheckDraftOperation(env.Caller, d.Operation) == nil {
		if err := s.trialSingle(ctx, env, d.Operation, params); err != nil {
			return nil, err
		}
	}
	before := d.Params
	beforeSummary := d.Summary
	d.Params = params
	d.Summary = summary
	d, err = save(ctx, env, d)
	if err != nil {
		return nil, err
	}
	if err := event(ctx, env, d, "modified", before, &beforeSummary); err != nil {
		return nil, err
	}
	return s.viewOne(ctx, env, d, nil)
}

// restoreMaskedPhones 把新参数里原样回传的打码手机号换回已存储的完整号码，
// 并报告是否仍有无法还原的打码手机号。
func restoreMaskedPhones(stored json.RawMessage, current any) (bool, error) {
	var previous any
	if len(stored) > 0 {
		if err := json.Unmarshal(stored, &previous); err != nil {
			return false, err
		}
	}
	var walk func(stored, current any) bool
	walk = func(stored, current any) bool {
		masked := false
		switch v := current.(type) {
		case map[string]any:
			old, _ := stored.(map[string]any)
			for key, child := range v {
				if text, ok := child.(string); ok && privacy.PhoneKey(key) {
					if original, ok := old[key].(string); ok && text == privacy.MaskPhone(original) {
						v[key] = original
					} else if strings.Contains(text, "*") {
						masked = true
					}
					continue
				}
				if walk(old[key], child) {
					masked = true
				}
			}
		case []any:
			old, _ := stored.([]any)
			for i, child := range v {
				var before any
				if i < len(old) {
					before = old[i]
				}
				if walk(before, child) {
					masked = true
				}
			}
		}
		return masked
	}
	return walk(previous, current), nil
}

// highRisk 报告草稿是不是高风险：单张看目标操作的声明，草稿组任一步是，整组就是。
func (s service) highRisk(operation string, steps []dbgen.AiDraftStep) bool {
	if operation != ops.ComposeDraft {
		return s.registry.HighRisk(operation)
	}
	for _, step := range steps {
		if s.registry.HighRisk(step.Operation) {
			return true
		}
	}
	return false
}

// requirePreview 在执行高风险操作之前先算它的代码预览：预览出错（业务规则不符或内部错误）就不执行，错误原样回给确认人，事务回滚、草稿保持待确认。
// 非高风险操作没有这道关。预览是只读的，和执行用同一个事务，所以草稿组里后一步的预览看得到前一步已写入的数据。
func (s service) requirePreview(ctx context.Context, env ops.Env, operation string, params json.RawMessage) error {
	if !s.registry.HighRisk(operation) {
		return nil
	}
	if _, err := s.registry.PreviewDraft(ctx, env, operation, params); err != nil {
		var rule *ops.RuleError
		if errors.As(err, &rule) {
			return ops.Rule("预览没通过：" + rule.Message)
		}
		return err
	}
	return nil
}

// decidedBy 报告草稿是不是已由 staffID 以 status 里的某个状态定下来的。
func decidedBy(d dbgen.AiDraft, staffID uuid.UUID, statuses ...string) bool {
	if d.DecidedBy == nil || *d.DecidedBy != staffID {
		return false
	}
	for _, status := range statuses {
		if d.Status == status {
			return true
		}
	}
	return false
}

// settled 是确认、拒绝遇到不在待确认的草稿时的错误，说清现在的状态；已确认、已拒绝的带上决定人的姓名（查不到就不带，不带手机号）。
func (s service) settled(ctx context.Context, env ops.Env, d dbgen.AiDraft) error {
	var verb string
	switch d.Status {
	case "pending":
		return nil
	case "expired":
		return ops.CommitRule("草稿已过期，请重新起草")
	case "confirmed", "confirmed_modified":
		verb = "确认"
	case "rejected":
		verb = "拒绝"
	default:
		return ops.Rule("草稿不是待确认状态")
	}
	name := ""
	if d.DecidedBy != nil {
		rows, err := env.Q.StaffNames(ctx, dbgen.StaffNamesParams{StoreID: env.Caller.StoreID, Ids: []uuid.UUID{*d.DecidedBy}})
		if err != nil {
			return err
		}
		if len(rows) == 1 {
			name = rows[0].Name
		}
	}
	if name == "" {
		return ops.Rule("这张草稿已" + verb)
	}
	return ops.Rule("这张草稿已由" + name + verb)
}

// confirm 确认草稿。同一人用确认时的那一版重复确认已由他确认的草稿是同一个回复的重放：直接返回当前草稿，
// 不再执行、不写事件、不送回 AI。判定在锁内，并发的两次确认第二次等第一次提交后走这条路。
func (s service) confirm(ctx context.Context, env ops.Env, in *ConfirmInput) (*Draft, error) {
	d, steps, err := s.lock(ctx, env, in.ID, true)
	if err != nil {
		return nil, err
	}
	// 确认保存时版本加一，所以重放带的版本（确认时看到的那一版）比现在的小一。
	if decidedBy(d, env.Caller.StaffID, "confirmed", "confirmed_modified") && d.Version == in.Version+1 {
		return s.viewOne(ctx, env, d, steps)
	}
	if err := s.settled(ctx, env, d); err != nil {
		return nil, err
	}
	if d.Version != in.Version {
		return nil, ops.Rule("草稿已被修改，请重新查看后确认")
	}
	compose := d.Operation == ops.ComposeDraft
	var execute func(context.Context, ops.Env) (any, error)
	if !compose {
		execute, err = s.registry.PrepareDraft(env.Caller, d.Operation, d.Params)
		if err != nil {
			return nil, err
		}
	}
	dual, err := dualConfirm(ctx, env)
	if err != nil {
		return nil, err
	}
	if s.needsOtherConfirmer(env.Caller, d, steps, dual) {
		return nil, ops.Rule("高风险草稿必须由另一人确认")
	}
	env.DraftID = &d.ID
	if compose {
		// 逐步执行：每步确认人身份复检权限，引用换成本次前步的结果；任一步失败整个确认事务回滚。
		if err := s.confirmSteps(ctx, env, d, steps); err != nil {
			return nil, err
		}
	} else {
		if err := s.requirePreview(ctx, env, d.Operation, d.Params); err != nil {
			return nil, err
		}
		result, err := execute(ctx, env)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		if err := env.Q.SetDraftResult(ctx, dbgen.SetDraftResultParams{StoreID: env.Caller.StoreID, ID: d.ID, Result: raw}); err != nil {
			return nil, err
		}
	}
	events, err := env.Q.DraftEvents(ctx, dbgen.DraftEventsParams{StoreID: env.Caller.StoreID, DraftID: d.ID})
	if err != nil {
		return nil, err
	}
	d.Status = "confirmed"
	for _, e := range events {
		if e.Kind == "modified" {
			d.Status = "confirmed_modified"
			break
		}
	}
	d.DecidedAt = stamp(env.Now)
	d.DecidedBy = &env.Caller.StaffID
	d, err = save(ctx, env, d)
	if err != nil {
		return nil, err
	}
	if err := event(ctx, env, d, "confirmed", d.Params, &d.Summary); err != nil {
		return nil, err
	}
	if err := s.registry.DraftResolved(ctx, env, d.ID, "confirmed", ""); err != nil {
		return nil, err
	}
	if compose {
		steps, err = stepsOf(ctx, env, d)
		if err != nil {
			return nil, err
		}
	}
	return s.viewOne(ctx, env, d, steps)
}

// reject 拒绝草稿。同一人重复拒绝已由他拒绝的草稿是重放：返回当前草稿（原因保持第一次的），不写事件、不送回 AI。
func (s service) reject(ctx context.Context, env ops.Env, in *RejectInput) (*Draft, error) {
	d, steps, err := s.lock(ctx, env, in.ID, true)
	if err != nil {
		return nil, err
	}
	if decidedBy(d, env.Caller.StaffID, "rejected") {
		return s.viewOne(ctx, env, d, steps)
	}
	if err := s.settled(ctx, env, d); err != nil {
		return nil, err
	}
	d.Status = "rejected"
	d.DecidedAt = stamp(env.Now)
	d.DecidedBy = &env.Caller.StaffID
	d.RejectReason = &in.Reason
	// reject_draft 对 AI 开放：AI 写的原因记下是 AI 写的，记忆提取不当员工的话（工单 #546）。
	d.RejectByAi = env.Caller.Channel == ops.ChannelAI
	d, err = save(ctx, env, d)
	if err != nil {
		return nil, err
	}
	if err := event(ctx, env, d, "rejected", d.Params, &d.Summary); err != nil {
		return nil, err
	}
	if err := s.registry.DraftResolved(ctx, env, d.ID, "rejected", in.Reason); err != nil {
		return nil, err
	}
	return s.viewOne(ctx, env, d, steps)
}

// Create 起草一张单张草稿，和 AI 起草工具走同一条路（参数校验、试跑、落库）；供填槽位的起草工具（internal/slotfill，工单 #615）组好参数后调用。
// env 是调用方操作自己的事务。
func Create(ctx context.Context, registry *ops.Registry, env ops.Env, operation string, params json.RawMessage, utterance, summary string) (*Draft, error) {
	out, err := service{registry: registry}.create(ctx, env, operation, params, utterance, summary)
	if err != nil {
		return nil, err
	}
	return out.(*Draft), nil
}

// Compose 起草一组草稿，和 compose_draft 走同一条路；供填槽位的起草工具调用（新顾客先建档再开单）。
func Compose(ctx context.Context, registry *ops.Registry, env ops.Env, in *ComposeInput) (*Draft, error) {
	return service{registry: registry}.compose(ctx, env, in)
}
