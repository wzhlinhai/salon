// Package ops 是业务操作接口层：所有业务操作的唯一入口（ADR-0001）。
//
// 每个操作用 Operation 声明一次：名称、参数类型、返回类型、所需权限、AI 能否调用。
// Register 从这份声明同时生成 HTTP 接口（含 OpenAPI 文档）和 AI 工具定义。
// HTTP 调用和 AI 调用都经过 Registry.invoke：先检查权限，再在租户事务中执行操作。
package ops

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// Permission 是执行某类操作所需的权限，由角色授予员工。
type Permission string

// Kind 区分读操作和写操作。
type Kind int

const (
	Read Kind = iota + 1
	Write
)

// RiskTier 是普通可起草操作的显式风险档标记。高风险与低风险继续用 HighRisk / LowRisk 声明（互斥）。
type RiskTier string

// TierStandard 是普通档 AIDraft 操作（不是高风险也不是低风险，需要显式声明）。
const TierStandard RiskTier = "standard"

// AIMode 声明 AI 能否调用一个操作、以什么方式调用。
type AIMode int

const (
	// AIDirect：AI 可以直接调用。只允许读操作。
	AIDirect AIMode = iota + 1
	// AIDraft：AI 调用时只能产生草稿，由有权限的人确认后才执行（ADR-0004）。写操作的默认做法。
	AIDraft
	// AINone：不向 AI 开放，例如团购核销（ADR-0004）。
	AINone
	// AIManageDraft 仅修改草稿元数据，不执行业务写入。
	AIManageDraft
)

// Channel 是调用来自哪里。
type Channel int

const (
	ChannelHTTP Channel = iota + 1
	ChannelAI
)

// LoggedIn 表示只要是已登录的在职员工就可以调用，例如查看自己的信息。
const LoggedIn Permission = "logged_in"

// CustomerSelf 表示顾客本人，只能由带 CustomerID 的小程序登录凭证调用。
const CustomerSelf Permission = "customer.self"

// Scope 是权限的数据范围（ADR-0009）。
type Scope string

const (
	// ScopeSelf：只限本人作为负责人或参与员工出现过的单、本人的业绩、本人负责的顾客。
	ScopeSelf Scope = "self"
	// ScopeStore：本门店全部。
	ScopeStore Scope = "store"
)

// Grant 是调用者拥有的一项权限及其限制。
type Grant struct {
	// Scope 为空表示该权限不区分数据范围。
	Scope Scope
	// WindowDays 为 nil 表示不限时间；0 表示只限当天（营业日）；N 表示 N 天内。
	WindowDays *int
}

// Covers 报告 g 是否不窄于 other：数据范围和时间窗口都至少一样宽。
func (g Grant) Covers(other Grant) bool {
	if g.Scope == ScopeSelf && other.Scope == ScopeStore {
		return false
	}
	if g.WindowDays != nil && (other.WindowDays == nil || *other.WindowDays > *g.WindowDays) {
		return false
	}
	return true
}

// Widen 返回 g 与 other 中较宽的限制组合，用于多个角色取并集。
func (g Grant) Widen(other Grant) Grant {
	var out Grant
	switch {
	case g.Scope == ScopeStore || other.Scope == ScopeStore:
		out.Scope = ScopeStore
	case g.Scope == ScopeSelf || other.Scope == ScopeSelf:
		out.Scope = ScopeSelf
	}
	if g.WindowDays != nil && other.WindowDays != nil {
		out.WindowDays = new(max(*g.WindowDays, *other.WindowDays))
	}
	return out
}

// Caller 是发起调用的人。AI 调用使用发起人本人的 Caller，权限与本人一致（ADR-0009）。
type Caller struct {
	TenantID uuid.UUID
	StoreID  uuid.UUID
	StaffID  uuid.UUID
	// CustomerID 是顾客小程序登录的顾客本人；员工调用时为空，StaffID 为零值。
	CustomerID *uuid.UUID
	// LoginID 是顾客登录绑定的 ID，用于凭证版本校验；员工调用时为空。
	LoginID *uuid.UUID
	// Name 和 Roles 只用于面向 AI 的系统提示，不参与权限判断。
	Name  string
	Roles []string
	// Owner：调用者有老板角色。只有老板能授予或去掉老板角色（ADR-0009）。
	Owner       bool
	Permissions map[Permission]Grant
	Channel     Channel
}

// FullPhone 是看完整手机号的权限（perm.CustomerFullPhone 是它的别名）。放在这里是因为 Caller.Has 要对它做 AI 通道的特例。
const FullPhone Permission = "customer.full_phone"

// Has 报告调用者是否有权限 p。AI 通道（ChannelAI）上永远没有 FullPhone：发给外部模型的数据里手机号一律打码，
// 不看调用者本人有没有这项权限（工单 #491）；所有按它决定要不要打码的视图因此都不会漏。
func (c Caller) Has(p Permission) bool {
	switch p {
	case FullPhone:
		if c.Channel == ChannelAI {
			return false
		}
	case LoggedIn:
		return c.StaffID != uuid.Nil
	case CustomerSelf:
		return c.CustomerID != nil
	}
	_, ok := c.Permissions[p]
	return ok
}

// Grant 返回调用者在权限 p 上的限制。
func (c Caller) Grant(p Permission) Grant { return c.Permissions[p] }

// ScopeFilter 返回调用者在权限 p 上的数据范围过滤：没有该权限时 ok 为 false；范围是本人时 self 为调用者的员工 ID，否则为 nil。
func (c Caller) ScopeFilter(p Permission) (ok bool, self *uuid.UUID) {
	if !c.Has(p) {
		return false, nil
	}
	if c.Grant(p).Scope == ScopeSelf {
		return true, &c.StaffID
	}
	return true, nil
}

type callerKey struct{}

// WithCaller 返回带有调用者的 context。
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom 取出 context 中的调用者。
func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}

var (
	// ErrUnauthenticated：没有登录或登录信息无效。
	ErrUnauthenticated = errors.New("unauthenticated")
	// ErrForbidden：调用者没有该操作所需的权限。
	ErrForbidden = errors.New("permission denied")
	// ErrDraftRequired：该操作只能通过草稿执行，不能由 AI 直接执行。
	ErrDraftRequired = errors.New("operation requires a draft confirmed by a person")
	// ErrUnknownOperation：没有这个操作，或者它不向当前渠道开放。
	ErrUnknownOperation = errors.New("unknown operation")
	// ErrNotFound：操作的目标不存在（或不属于当前租户）。
	ErrNotFound = errors.New("not found")
)

// RowError 把 pgx.ErrNoRows 转成 ErrNotFound，其余错误（含 nil）原样返回。
func RowError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// RuleError 表示请求违反了业务规则，例如删掉最后一名在职老板。Message 面向人和 AI。
type RuleError struct {
	Message string
	commit  bool
}

func (e *RuleError) Error() string { return e.Message }

// Commits 报告这个错误是否要求保留事务里已写入的内容（CommitRule 产生的）。
func (e *RuleError) Commits() bool { return e.commit }

// Rule 返回一个 RuleError。
func Rule(msg string) error { return &RuleError{Message: msg} }

// CommitRule 返回保留事务写入的业务规则错误。
func CommitRule(msg string) error { return &RuleError{Message: msg, commit: true} }

// Env 是操作执行时可用的环境。普通操作的 Q 已处于租户事务中，分阶段操作使用 Transact。
type Env struct {
	// Now 是本次调用的时刻，整个操作只用这一个。
	Now    time.Time
	Caller Caller
	// Grant 是调用者在该操作所需权限上的限制。有数据范围或时间窗口的操作要按它过滤。
	Grant Grant
	Q     *dbgen.Queries
	// Transact 为分阶段操作开启一个独立租户事务，回调之外不持有事务。
	Transact func(context.Context, func(*dbgen.Queries) error) error

	// DraftID 是本次确认执行关联的草稿。
	DraftID *uuid.UUID

	// afterCommit 收集事务提交后要调用的回调，见 AfterCommit。
	afterCommit *[]func()
}

// AfterCommit 登记一个回调，在本次操作的事务提交成功后按登记顺序调用一次；事务回滚时不调用。
// 用于只有数据已可见才有意义的动作，例如叫醒后台 worker。回调在提交之后执行，不能再改本次事务的数据，也不应出错。
// 普通操作和分阶段操作（Phased，经 Env.Transact）都带它：每次 Transact 提交后按登记顺序调用一次并清空，回滚时不调用也不执行；不经操作层的 Env 没有事务可等，登记会被忽略。
func (e Env) AfterCommit(f func()) {
	if e.afterCommit != nil {
		*e.afterCommit = append(*e.afterCommit, f)
	}
}

// Operation 声明一个业务操作。I 是参数，O 是返回值，二者都是普通的 JSON 结构体，
// 字段上的 doc、minLength 等标签同时用于 HTTP 校验和 AI 工具定义。
type Operation[I, O any] struct {
	// Name 是操作名，也是 HTTP 路径的最后一段和 AI 工具名。只用小写字母、数字和下划线。
	Name string
	// Phased 在事务外执行 Handle，由 Env.Transact 包住各个数据库阶段。
	Phased bool
	// Locking 表示 Read 操作为了报价一致会取行锁；它仍不写表，但不能在只读事务里执行。
	Locking bool
	// Self 表示操作只查调用者本人；没有员工身份的调用者（例如门店 AI 的门店运行）不可用。
	Self bool
	// Summary 是面向人和 AI 的一句话说明。
	Summary    string
	Kind       Kind
	Permission Permission
	// AlsoRequires 是除 Permission 之外还必须同时拥有的权限。
	AlsoRequires []Permission
	// ScopedBy 声明这个读操作的结果按哪项权限的数据范围收窄（本人或全店）；只有 Read + AIDirect 能标。
	// 调用者在该权限上是本人范围时，AI 看到的结果顶层带 scope 和 scope_note（scope.go），避免模型把本人的数据当成全店。
	ScopedBy Permission
	// DraftViewRequires 是非发起人查看这项操作的草稿还需要的权限，用于参数带着执行本身不要求查看的资料的操作。
	DraftViewRequires []Permission
	AI                AIMode
	// Deferred 声明该只读操作在 tool-trim 开启时移至按需取用列表（经 tool_search 获取定义后再调用），
	// 避免不常用的管理配置与历史明细查询占满默认工具上下文；只有 Read + AIDirect 允许声明，否则注册时 panic。
	Deferred bool
	// Compaction 声明该操作在上下文压缩句柄保真时的语义元数据（实体种类、作废参数键、改金额参数键、合并淘汰键），
	// 避免 ai 包反向硬编码业务操作名；非零值且实体种类非法时注册直接 panic。
	Compaction CompactionMeta
	// RiskTier 是 AIDraft 操作必须显式声明的风险档（#734）：普通档写 TierStandard；高风险写 HighRisk: true（同时要有 Preview）；
	// 低风险写 LowRisk。三种必须恰好一种，没声明时注册 panic，避免新操作漏标后被当成普通档放行在无预览、无双人确认的路径上。
	RiskTier RiskTier
	// HighRisk 标出改变应收或实收金额、卡余额或剩余次数、欠款、员工业绩或提成的操作（ADR-0013 第三层）。
	// 只有 AIDraft 操作能标；标了就必须同时声明 Preview，缺了注册时 panic。
	// 门店开了 draft_dual_confirm 时，高风险草稿（含草稿组里有高风险步的整组）必须由另一人确认。
	HighRisk bool
	// Preview 由代码按参数和当前数据算出这张草稿执行后的样子，严格只读，不加锁；规则不符返回 *RuleError（变成 preview_error）。
	// 返回值按 JSON 给人看，高风险操作的预览必须含 title 和 rows（用 NewPreview 生成）。
	// 高风险草稿确认前、草稿组每个高风险步执行前都会先算一遍：预览失败就不执行，草稿保持待确认。
	Preview func(ctx context.Context, env Env, in *I) (any, error)
	// LowRisk 标出员工在自己的对话里让 AI 直接执行的低风险操作（ADR-0014）；不标就一律起草。
	// 只有 AIDraft 操作能标，不能同时标 HighRisk；必须声明反向操作和还原办法。
	LowRisk *LowRisk[I, O]
	// Replaces 只给填槽位的起草工具（FillPrefix 开头的 AIManageDraft 操作，工单 #615）：员工对话里由它代替这些 AIDraft 操作，
	// 调用者能用它时，这些操作不进对话工具、tool_search 也取不到，模型直接调会被拒绝；草稿组的步骤、人工页面和员工后台运行照常用它们。
	Replaces []string
	Handle   func(ctx context.Context, env Env, in *I) (*O, error)
}

// CompactionMeta 声明操作在上下文压缩句柄保真时的语义角色，不进入对外 HTTP/OpenAPI JSON。
type CompactionMeta struct {
	// Entity 是该操作关联的主要业务实体种类（见 validCompactionEntities）。
	Entity string
	// Invalidates 声明操作成功后会被作废/取消/拒绝/退卡/撤回的句柄参数键列表。
	Invalidates []string
	// MutatesAmount 声明操作成功后会改变金额的句柄参数键列表（结果未返回新金额时清空旧缓存金额）。
	MutatesAmount []string
	// MergeKeepKeys 声明合并类操作中保留目标句柄的参数键列表（保留目标若有缓存金额会被清空待结果刷新）。
	MergeKeepKeys []string
	// MergeDropKeys 声明合并类操作中被并入淘汰句柄的参数键列表（对应句柄标记为失效）。
	MergeDropKeys []string
}

// Empty 报告该操作是否未声明任何压缩句柄保真元数据。
func (m CompactionMeta) Empty() bool {
	return m.Entity == "" && len(m.Invalidates) == 0 && len(m.MutatesAmount) == 0 && len(m.MergeKeepKeys) == 0 && len(m.MergeDropKeys) == 0
}

func (m CompactionMeta) clone() CompactionMeta {
	return CompactionMeta{
		Entity:        m.Entity,
		Invalidates:   append([]string(nil), m.Invalidates...),
		MutatesAmount: append([]string(nil), m.MutatesAmount...),
		MergeKeepKeys: append([]string(nil), m.MergeKeepKeys...),
		MergeDropKeys: append([]string(nil), m.MergeDropKeys...),
	}
}

// ErrNotRevertible 由 LowRisk.Capture 返回：这一次撤回不了（例如没有满足反向操作的前提），或要店员先确认（例如加班预约），不直接执行、改为起草。
// 带原因的写法见 NotRevertible。
var ErrNotRevertible = errors.New("not revertible")

// NotRevertible 返回一个 ErrNotRevertible，reason 告诉模型和员工为什么这次改成起草。
func NotRevertible(reason string) error { return &notRevertible{reason: reason} }

type notRevertible struct{ reason string }

func (e *notRevertible) Error() string        { return e.reason }
func (e *notRevertible) Is(target error) bool { return target == ErrNotRevertible }

// LowRisk 声明一个低风险操作怎么描述、怎么还原：执行时存下还原要用的原值，撤回时用反向操作还原。
type LowRisk[I, O any] struct {
	// Inverse 是反向操作的名字，必须是已注册的写操作；撤回就是用撤回人自己的权限去调它。
	Inverse string
	// Describe 在执行前严格只读地用一句中文说清这次要改什么（例如「小王休息 20 分钟」），用名字不用编号、不含手机号；
	// 分类器据它核对对象，对话里「已改：…」也用它。
	Describe func(ctx context.Context, env Env, in *I) (string, error)
	// Capture 在执行的同一个事务里、执行前读出撤回要用的原值；这次撤不回就返回 NotRevertible(原因)，改为起草。可为空（不需要原值）。
	Capture func(ctx context.Context, env Env, in *I) (json.RawMessage, error)
	// Undo 由参数、执行结果和 Capture 存下的原值算出反向操作的参数（JSON 对象）。
	Undo func(in *I, out *O, before json.RawMessage) (any, error)
	// State 读出对象现在的状态指纹（JSON 对象，只放能说明「后来有没有被别人动过」的值，例如最新一条轮牌事件的编号、预约现在的人和时间）。
	// 执行完马上算一次存下；撤回前再算一次，不一致说明执行之后又被改过，撤回会盖掉别人的改动，所以拒绝。before 是 Capture 存下的原值。
	State func(ctx context.Context, env Env, in *I, out *O, before json.RawMessage) (any, error)
	// Lapsed 可为空：撤回前指纹不一致（或一致）时先问它，执行的效果是不是已经自己失效了（例如休息到点自然结束）。
	// 返回 true 时撤回按成功处理：标已撤回、不再调反向操作、审计写明已自然失效。after 是执行完存下的指纹。
	Lapsed func(ctx context.Context, env Env, in *I, out *O, before, after json.RawMessage) (bool, error)
}
