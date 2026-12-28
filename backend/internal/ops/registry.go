package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
)

// PathPrefix 是所有业务操作的 HTTP 路径前缀。
const PathPrefix = "/api/ops/"

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

type entry struct {
	name              string
	summary           string
	kind              Kind
	permission        Permission
	alsoRequires      []Permission
	scopedBy          Permission
	draftViewRequires []Permission
	ai                AIMode
	deferred          bool
	compaction        CompactionMeta
	riskTier          RiskTier
	highRisk          bool
	phased            bool
	locking           bool
	self              bool
	// freeText 是返回值里要包「只是数据」标记的自由文本字段（freetext.go）。
	freeText []freeTextField
	// opaque 是返回值里没标 aitext 的 RawMessage、map、interface 字段路径。
	opaque []string
	// call 把 JSON 参数解码为 I 并执行操作，返回 *O。
	call func(ctx context.Context, env Env, args []byte) (any, error)
	// preview 把 JSON 参数解码为 I 并算只读预览；没有声明预览时为空。
	preview func(ctx context.Context, env Env, args []byte) (any, error)
	// lowRisk 是低风险声明（ADR-0014）；不是低风险操作时为空。
	lowRisk *lowRiskEntry
	// replaces 是填槽位的起草工具在员工对话里代替的 AIDraft 操作（Operation.Replaces）。
	replaces []string
}

// Registry 保存所有已声明的操作。
type Registry struct {
	pool          *pgxpool.Pool
	now           func() time.Time
	api           huma.API
	ops           map[string]*entry
	draftCreator  func(context.Context, Env, string, json.RawMessage, string, string) (any, error)
	draftEditor   func(context.Context, Env, uuid.UUID) error
	draftResolved func(context.Context, Env, uuid.UUID, string, string) error
}

// NewRegistry 返回一个空的 Registry。注册的操作会挂到 api 上。
func NewRegistry(pool *pgxpool.Pool, api huma.API, now func() time.Time) *Registry {
	return &Registry{pool: pool, now: now, api: api, ops: map[string]*entry{}}
}

// Register 声明一个操作，并生成它的 HTTP 接口。声明不合规时 panic，在启动时暴露错误。
func Register[I, O any](r *Registry, op Operation[I, O]) {
	if err := validate(op.Name, op.Kind, op.Permission, op.AI, op.DraftViewRequires, op.Handle != nil); err != nil {
		panic(fmt.Sprintf("ops: invalid operation %q: %v", op.Name, err))
	}
	if err := validateRisk(op.AI, op.HighRisk, op.Preview != nil); err != nil {
		panic(fmt.Sprintf("ops: invalid operation %q: %v", op.Name, err))
	}
	if err := validateLowRisk(op.Name, op.Kind, op.AI, op.HighRisk, op.LowRisk != nil && op.LowRisk.Inverse != "" && op.LowRisk.Describe != nil && op.LowRisk.Undo != nil && op.LowRisk.State != nil); op.LowRisk != nil && err != nil {
		panic(fmt.Sprintf("ops: invalid operation %q: %v", op.Name, err))
	}
	if err := validateRiskTier(op.AI, op.HighRisk, op.LowRisk != nil, op.RiskTier); err != nil {
		panic(fmt.Sprintf("ops: invalid operation %q: %v", op.Name, err))
	}
	if op.LowRisk != nil && (op.Phased || op.Locking) {
		panic(fmt.Sprintf("ops: invalid operation %q: low-risk operations cannot be phased", op.Name))
	}
	if op.ScopedBy != "" && (op.Kind != Read || op.AI != AIDirect) {
		panic(fmt.Sprintf("ops: invalid operation %q: only AI direct reads can declare the permission scope that narrows their result", op.Name))
	}
	if _, ok := scopeNotes[op.ScopedBy]; op.ScopedBy != "" && !ok {
		panic(fmt.Sprintf("ops: invalid operation %q: no scope note for permission %q (add it to scopeNotes)", op.Name, op.ScopedBy))
	}
	if op.Self && op.Kind != Read {
		panic(fmt.Sprintf("ops: invalid operation %q: self operations must be reads", op.Name))
	}
	if op.Deferred && (op.Kind != Read || op.AI != AIDirect) {
		panic(fmt.Sprintf("ops: invalid operation %q: only AI direct reads can be marked Deferred", op.Name))
	}
	if err := validateCompactionMeta(op.Compaction); err != nil {
		panic(fmt.Sprintf("ops: invalid operation %q: %v", op.Name, err))
	}
	if err := validateInputDefaults(reflect.TypeFor[I]()); err != nil {
		panic(fmt.Sprintf("ops: invalid operation %q: %v", op.Name, err))
	}
	if op.AI == AIDraft {
		if err := validateInputPhones(reflect.TypeFor[I]()); err != nil {
			panic(fmt.Sprintf("ops: invalid operation %q: %v", op.Name, err))
		}
	}
	if len(op.Replaces) > 0 && (op.AI != AIManageDraft || !strings.HasPrefix(op.Name, FillPrefix)) {
		panic(fmt.Sprintf("ops: invalid operation %q: only fill tools can replace other operations", op.Name))
	}
	if _, dup := r.ops[op.Name]; dup {
		panic(fmt.Sprintf("ops: duplicate operation %q", op.Name))
	}
	freeText, opaque, err := freeTextFields(reflect.TypeFor[O]())
	if err != nil {
		panic(fmt.Sprintf("ops: invalid operation %q: %v", op.Name, err))
	}
	e := &entry{
		freeText:          freeText,
		opaque:            opaque,
		name:              op.Name,
		summary:           op.Summary,
		kind:              op.Kind,
		permission:        op.Permission,
		alsoRequires:      append([]Permission{}, op.AlsoRequires...),
		scopedBy:          op.ScopedBy,
		draftViewRequires: append([]Permission{}, op.DraftViewRequires...),
		ai:                op.AI,
		deferred:          op.Deferred,
		compaction:        op.Compaction.clone(),
		riskTier:          op.RiskTier,
		highRisk:          op.HighRisk,
		phased:            op.Phased,
		locking:           op.Locking,
		self:              op.Self,
		replaces:          append([]string{}, op.Replaces...),
		call: func(ctx context.Context, env Env, args []byte) (any, error) {
			in, err := decodeArgs[I](op.Name, args)
			if err != nil {
				return nil, err
			}
			return op.Handle(ctx, env, in)
		},
	}
	if op.Preview != nil {
		e.preview = func(ctx context.Context, env Env, args []byte) (any, error) {
			in, err := decodeArgs[I](op.Name, args)
			if err != nil {
				return nil, err
			}
			return op.Preview(ctx, env, in)
		}
	}
	if lr := op.LowRisk; lr != nil {
		e.lowRisk = newLowRiskEntry(op.Name, lr)
	}
	r.ops[op.Name] = e

	huma.Register(r.api, huma.Operation{
		OperationID: op.Name,
		Method:      http.MethodPost,
		Path:        PathPrefix + op.Name,
		Summary:     op.Summary,
		Extensions: map[string]any{
			"x-permission": string(op.Permission),
			"x-ai":         aiModeName(op.AI),
		},
	}, func(ctx context.Context, req *struct{ Body I }) (*struct{ Body *O }, error) {
		caller, ok := CallerFrom(ctx)
		if !ok {
			return nil, httpError(ErrUnauthenticated)
		}
		caller.Channel = ChannelHTTP
		out, err := r.invoke(ctx, caller, e, func(ctx context.Context, env Env) (any, error) {
			return op.Handle(ctx, env, &req.Body)
		})
		if err != nil {
			return nil, httpError(err)
		}
		return &struct{ Body *O }{Body: out.(*O)}, nil
	})
}

// decodeArgs 把 JSON 参数解码为 I；类型对不上是调用方的错，不是服务器的。
func decodeArgs[I any](name string, args []byte) (*I, error) {
	in := new(I)
	if err := json.Unmarshal(args, in); err != nil {
		// 参数的类型对不上（例如草稿组里引用换进来的值不是 uuid）：原文是 Go 内部字样，只进日志，不给模型和用户看。
		slog.Warn("operation arguments do not fit", "operation", name, "err", err)
		msg := "参数格式不对"
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) && typeErr.Field != "" {
			msg += "：字段 " + typeErr.Field + " 的类型不对"
		}
		return nil, &ToolError{Messages: []string{msg}}
	}
	return in, nil
}

// CompactionRules 返回全部已注册操作声明的上下文压缩句柄保真元数据副本，供 ai 压缩器按操作名查询。
func (r *Registry) CompactionRules() map[string]CompactionMeta {
	if r == nil {
		return nil
	}
	out := make(map[string]CompactionMeta)
	for name, e := range r.ops {
		if !e.compaction.Empty() {
			out[name] = e.compaction.clone()
		}
	}
	return out
}

var validCompactionEntities = map[string]bool{
	"order":       true,
	"appointment": true,
	"draft":       true,
	"card":        true,
	"aftersale":   true,
	"debt":        true,
	"red_packet":  true,
	"collection":  true,
	"action":      true,
	"customer":    true,
}

func validateCompactionMeta(m CompactionMeta) error {
	if m.Empty() {
		return nil
	}
	if !validCompactionEntities[m.Entity] {
		return fmt.Errorf("unknown compaction entity %q", m.Entity)
	}
	return nil
}

// validateRiskTier 校验 AIDraft 操作的风险档恰好显式声明一种：高风险（HighRisk）、低风险（LowRisk）或普通档（TierStandard）。
func validateRiskTier(ai AIMode, highRisk, lowRisk bool, tier RiskTier) error {
	if ai != AIDraft {
		if highRisk || lowRisk || tier != "" {
			return errors.New("risk tier is only allowed on AIDraft operations")
		}
		return nil
	}
	declared := 0
	if highRisk {
		declared++
	}
	if lowRisk {
		declared++
	}
	if tier == TierStandard {
		declared++
	} else if tier != "" {
		return fmt.Errorf("unknown risk tier %q (use HighRisk, LowRisk, or RiskTier: ops.TierStandard)", tier)
	}
	if declared == 0 {
		return errors.New("every AIDraft operation must declare a risk tier (HighRisk, LowRisk, or RiskTier: ops.TierStandard)")
	}
	if declared > 1 {
		return errors.New("an operation must declare exactly one risk tier")
	}
	return nil
}

// validateRisk 检查高风险标记和预览的搭配：高风险只能在 AIDraft 操作上，且必须有预览（ADR-0013 第三层）；预览也只给 AIDraft 操作。
func validateRisk(ai AIMode, highRisk, hasPreview bool) error {
	switch {
	case highRisk && ai != AIDraft:
		return errors.New("high risk is only allowed on AIDraft operations")
	case highRisk && !hasPreview:
		return errors.New("high-risk operations must declare a Preview (ADR-0013)")
	case hasPreview && ai != AIDraft:
		return errors.New("preview is only allowed on AIDraft operations")
	}
	return nil
}

func validate(name string, kind Kind, perm Permission, ai AIMode, draftView []Permission, hasHandler bool) error {
	switch {
	case !namePattern.MatchString(name):
		return errors.New("name must match " + namePattern.String())
	case kind != Read && kind != Write:
		return errors.New("kind must be Read or Write")
	case perm == "":
		return errors.New("permission is required")
	case ai != AIDirect && ai != AIDraft && ai != AINone && ai != AIManageDraft:
		return errors.New("AI mode is required")
	case kind == Write && ai == AIDirect:
		return errors.New("write operations cannot be executed by AI directly; use AIDraft or AINone (ADR-0004)")
	case ai == AIManageDraft && (kind != Write || (name != "create_draft" && name != "update_draft_params" && name != "reject_draft" && name != ComposeDraft && !strings.HasPrefix(name, FillPrefix))):
		return errors.New("draft control mode is reserved for draft metadata operations and fill tools")
	case len(draftView) > 0 && ai != AIDraft:
		return errors.New("draft view requirements are only allowed on AIDraft operations")
	case !hasHandler:
		return errors.New("handler is required")
	}
	return nil
}

// validateInputDefaults 拒绝只在 HTTP 路径生效的 huma 默认值。
func validateInputDefaults(input reflect.Type) error {
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type, string) error
	walk = func(t reflect.Type, path string) error {
		if seen[t] {
			return nil
		}
		seen[t] = true
		switch t.Kind() {
		case reflect.Pointer:
			return walk(t.Elem(), path)
		case reflect.Slice, reflect.Array:
			return walk(t.Elem(), path+"[]")
		case reflect.Map:
			return walk(t.Elem(), path+"[value]")
		case reflect.Struct:
			for i := 0; i < t.NumField(); i++ {
				field := t.Field(i)
				fieldPath := field.Name
				if path != "" {
					fieldPath = path + "." + field.Name
				}
				if _, ok := field.Tag.Lookup("default"); ok {
					return fmt.Errorf("field %s: default must be set in the handler because the AI path does not apply huma defaults", fieldPath)
				}
				if err := walk(field.Type, fieldPath); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(input, "")
}

// validateInputPhones 拒绝 AIDraft 输入里读取时无法打码的手机号键名。
func validateInputPhones(input reflect.Type) error {
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type) error
	walk = func(t reflect.Type) error {
		if seen[t] {
			return nil
		}
		seen[t] = true
		switch t.Kind() {
		case reflect.Pointer:
			return walk(t.Elem())
		case reflect.Slice, reflect.Array:
			return walk(t.Elem())
		case reflect.Map:
			return walk(t.Elem())
		case reflect.Struct:
			for i := 0; i < t.NumField(); i++ {
				field := t.Field(i)
				serialised, err := privacy.PhoneField(t, field)
				if err != nil {
					return err
				}
				if !serialised {
					continue
				}
				if err := walk(field.Type); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(input)
}

// invoke 是所有调用的共同路径：渠道、权限检查后按操作声明提供租户事务。
func (r *Registry) invoke(ctx context.Context, caller Caller, e *entry, run func(context.Context, Env) (any, error)) (any, error) {
	if e.self && caller.StaffID == uuid.Nil {
		return nil, ErrUnknownOperation
	}
	if caller.Channel == ChannelAI && e.ai == AINone {
		return nil, ErrUnknownOperation
	}
	if err := checkOperationPermission(caller, e); err != nil {
		return nil, err
	}
	now := r.now()
	if e.phased {
		var pending []func()
		transact := func(ctx context.Context, fn func(*dbgen.Queries) error) error {
			err := db.InTenant(ctx, r.pool, caller.TenantID, fn)
			if err == nil {
				for _, f := range pending {
					f()
				}
			}
			pending = pending[:0]
			return err
		}
		if e.kind == Read && e.ai == AIDirect && !e.locking {
			transact = func(ctx context.Context, fn func(*dbgen.Queries) error) error {
				err := db.InTenantReadOnly(ctx, r.pool, caller.TenantID, fn)
				if err == nil {
					for _, f := range pending {
						f()
					}
				}
				pending = pending[:0]
				return err
			}
		}
		return run(ctx, Env{Now: now, Caller: caller, Grant: caller.Grant(e.permission), Transact: transact, afterCommit: &pending})
	}
	var out any
	var committedRule error
	inTenant := db.InTenant
	if e.kind == Read && !e.locking {
		inTenant = db.InTenantReadOnly
	}
	var after []func()
	err := inTenant(ctx, r.pool, caller.TenantID, func(q *dbgen.Queries) error {
		var err error
		after = after[:0]
		out, err = run(ctx, Env{Now: now, Caller: caller, Grant: caller.Grant(e.permission), Q: q, afterCommit: &after})
		var rule *RuleError
		if errors.As(err, &rule) && rule.commit {
			committedRule = err
			return nil
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, f := range after {
		f()
	}
	return out, committedRule
}

// Permissions 返回所有已声明操作用到的权限，按名称排序。供角色设置使用。
func (r *Registry) Permissions() []Permission {
	seen := map[Permission]bool{}
	var out []Permission
	for _, e := range r.ops {
		for _, p := range append([]Permission{e.permission}, e.alsoRequires...) {
			if p != LoggedIn && p != CustomerSelf && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// OperationInfo 描述一个已注册操作的权限和调用方式，供权限审查使用。
type OperationInfo struct {
	Name       string
	Kind       Kind
	Permission Permission
	// AlsoRequires 和 ScopedBy 是操作声明的同名字段，供清单测试核对按范围收窄的读工具有没有声明。
	AlsoRequires []Permission
	ScopedBy     Permission
	AI           AIMode
	RiskTier     RiskTier
	HighRisk     bool
	HasPreview   bool
	// LowRisk 和 Inverse 是低风险声明：能让员工自己的对话里 AI 直接执行，撤回时调 Inverse。
	LowRisk bool
	Inverse string
}

// Operations 返回全部已注册操作，按名称排序。
func (r *Registry) Operations() []OperationInfo {
	out := make([]OperationInfo, 0, len(r.ops))
	for _, e := range r.ops {
		out = append(out, OperationInfo{Name: e.name, Kind: e.kind, Permission: e.permission, AlsoRequires: slices.Clone(e.alsoRequires), ScopedBy: e.scopedBy, AI: e.ai, RiskTier: e.riskTier, HighRisk: e.highRisk, HasPreview: e.preview != nil, LowRisk: e.lowRisk != nil, Inverse: e.lowRisk.inverseName()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Authorize 只检查调用者是否有权调用某个已注册操作，不执行操作；供权限审查使用。
func (r *Registry) Authorize(caller Caller, name string) error {
	e, ok := r.ops[name]
	if !ok {
		return ErrUnknownOperation
	}
	return checkOperationPermission(caller, e)
}

// StatusOf 把操作返回的错误对应到 HTTP 状态码。HTTP 接口按它返回；AI 路径的测试也按它比较两条路径的结果。
func StatusOf(err error) int {
	var toolErr *ToolError
	var rule *RuleError
	switch {
	case errors.As(err, &toolErr):
		return http.StatusUnprocessableEntity
	case errors.As(err, &rule), errors.Is(err, ErrDraftRequired):
		return http.StatusConflict
	case errors.Is(err, ErrUnauthenticated):
		return http.StatusUnauthorized
	case errors.Is(err, ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrUnknownOperation):
		return http.StatusNotFound
	}
	return http.StatusInternalServerError
}

func httpError(err error) error {
	var v huma.StatusError
	if errors.As(err, &v) {
		return v
	}
	status := StatusOf(err)
	if status == http.StatusInternalServerError {
		slog.Error("operation failed", "err", err)
		return huma.Error500InternalServerError("internal error")
	}
	return huma.NewError(status, err.Error())
}

func aiModeName(m AIMode) string {
	switch m {
	case AIDirect:
		return "direct"
	case AIDraft:
		return "draft"
	case AIManageDraft:
		return "draft_control"
	}
	return "none"
}
