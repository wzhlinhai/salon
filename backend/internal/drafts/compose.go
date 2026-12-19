package drafts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 一组草稿的步数范围；只有 1 步就用单张草稿。
const (
	minComposeSteps = 2
	maxComposeSteps = 5
)

// DraftStep 是草稿组里的一步：操作、参数（含对前面步骤结果的引用）、起草时试跑出的预览，确认后再有执行结果。
type DraftStep struct {
	Seq       int32           `json:"seq" doc:"从 1 起的步号"`
	Operation string          `json:"operation"`
	Title     string          `json:"title" doc:"这个操作的中文名（注册时的说明），查不到时为空"`
	Params    json.RawMessage `json:"params" aitext:"staff" doc:"这一步的参数；值为 \"$N.字段\" 的是对第 N 步执行结果的引用，执行时才换成真实的值"`
	Preview   json.RawMessage `json:"preview" aitext:"staff" doc:"起草时在事务里真跑这一步、再整组回滚得到的执行结果"`
	Result    json.RawMessage `json:"result" aitext:"staff" nullable:"true" doc:"确认后这一步的执行结果；未确认时为空"`
	HighRisk  bool            `json:"high_risk" doc:"这一步是高风险操作；确认时先按当时的数据算代码预览，预览出错整组不执行"`
}

// ComposeStepInput 是模型或人给出的一步。
type ComposeStepInput struct {
	Operation string         `json:"operation" minLength:"1" doc:"可起草的写操作名"`
	Params    map[string]any `json:"params" doc:"该操作自己的参数；整个值写成 \"$N.字段\" 表示取第 N 步执行结果里的字段"`
}

// ComposeInput 是一组草稿的原始起草内容。
type ComposeInput struct {
	Steps     []ComposeStepInput `json:"steps" doc:"按执行顺序列出 2 到 5 步写操作；整组一次确认、同一个事务执行，任一步失败整组回滚"`
	Summary   string             `json:"summary,omitempty" maxLength:"200" doc:"面向人的草稿摘要；不填就按各步操作名生成"`
	Utterance string             `json:"utterance,omitempty" doc:"员工原始口述；没有可以不填"`
}

// StepError 说明草稿组里哪一步出了错：「第 N 步（操作名）原因」；状态码和错误类型保持原错误的。
type StepError struct {
	Seq       int
	Operation string
	// Verb 接在操作名之后：起草试跑为空，确认执行为「没办成」。
	Verb string
	Err  error
}

func (e *StepError) Error() string {
	return fmt.Sprintf("第 %d 步（%s）%s：%s", e.Seq, e.Operation, e.Verb, e.Err.Error())
}

// Unwrap 让状态码按原错误算；原错误若是「保留事务写入」的业务规则，换成不保留的：失败的组一步都不能留下。
func (e *StepError) Unwrap() error {
	var rule *ops.RuleError
	if errors.As(e.Err, &rule) {
		return ops.Rule(rule.Message)
	}
	return e.Err
}

// stepInput 是一步的操作和未替换引用的参数。
type stepInput struct {
	Operation string
	Params    json.RawMessage
	// literal 为真时参数原样使用、不解析 $ 引用：单张草稿的试跑用它，和单张草稿确认时不解析引用保持一致。
	literal bool
}

func inputsOf(rows []dbgen.AiDraftStep) []stepInput {
	out := make([]stepInput, len(rows))
	for i, row := range rows {
		out[i] = stepInput{Operation: row.Operation, Params: row.Params}
	}
	return out
}

// refPattern 匹配整个值就是引用的字符串：$N.路径。
var refPattern = regexp.MustCompile(`^\$(\d+)\.(.+)$`)

// substitute 把 v 里每个整值是引用的字符串换成 resolve 的结果；夹在别的文字里的不动。
func substitute(v any, resolve func(ref string, n int, path string) (any, error)) (any, error) {
	switch t := v.(type) {
	case string:
		m := refPattern.FindStringSubmatch(t)
		if m == nil {
			return t, nil
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, &ops.ToolError{Messages: []string{fmt.Sprintf("引用 %s 的步号不对", t)}}
		}
		return resolve(t, n, m[2])
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			r, err := substitute(item, resolve)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for key, item := range t {
			r, err := substitute(item, resolve)
			if err != nil {
				return nil, err
			}
			out[key] = r
		}
		return out, nil
	}
	return v, nil
}

func decodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// checkRefs 检查第 seq 步（从 1 起）参数里的引用都指向前面的步：步号至少 1 且小于 seq。
func checkRefs(seq int, params json.RawMessage) error {
	v, err := decodeJSON(params)
	if err != nil {
		return &ops.ToolError{Messages: []string{"params must be an object"}}
	}
	_, err = substitute(v, func(ref string, n int, _ string) (any, error) {
		if n < 1 || n >= seq {
			return nil, &ops.ToolError{Messages: []string{fmt.Sprintf("引用 %s 不对：第 %d 步只能引用前面的步（第 1 到 %d 步）", ref, seq, seq-1)}}
		}
		return nil, nil
	})
	return err
}

// lookup 按点分隔的路径取 result 里的值：对象按字段名，数组按从 0 起的序号。取不到或为 null 都算取不到。
func lookup(result any, path string) (any, bool) {
	cur := result
	for _, part := range strings.Split(path, ".") {
		switch t := cur.(type) {
		case map[string]any:
			next, ok := t[part]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			cur = t[i]
		default:
			return nil, false
		}
	}
	return cur, cur != nil
}

// 取不到值时提示里列出的引用路径的上限：层数和条数，免得把大结果整段塞回给模型。
const (
	maxHintDepth = 3
	maxHintPaths = 30
)

// hintKeyPattern 是提示里允许出现的 map 键：字段名形式。键含「.」时 lookup 按点切开解析不了；
// 键是纯数字等以值为键的情形（手机号、姓名当键）会把值带进提示；这样的键连同整棵子树都不列。
var hintKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// refHint 是引用取不到值时接在错误文字后面的提示：第 n 步的结果里能引用的路径（只列路径，不列值，手机号之类不会进提示）。
// 只列叶子值（字符串、数字、布尔），最多 maxHintDepth 层，按路径排序后取前 maxHintPaths 条，超出时末尾写「等」。
// 数组只展开第 0 个元素（路径里写 0），其余元素的形状相同，不重复列。若能找到最接近 missedPath 的路径（如 $1.id → $1.customer.id），附在末尾提示。
// 结果里没有可列的路径时返回空串。
func refHint(n int, missedPath string, result any) string {
	var paths []string
	var walk func(v any, path []string)
	walk = func(v any, path []string) {
		switch t := v.(type) {
		case map[string]any:
			if len(path) >= maxHintDepth {
				return
			}
			for key, item := range t {
				if !hintKeyPattern.MatchString(key) {
					continue
				}
				walk(item, append(path[:len(path):len(path)], key))
			}
		case []any:
			if len(path) >= maxHintDepth || len(t) == 0 {
				return
			}
			walk(t[0], append(path[:len(path):len(path)], "0"))
		case string, bool, json.Number:
			paths = append(paths, fmt.Sprintf("$%d.%s", n, strings.Join(path, ".")))
		}
	}
	walk(result, nil)
	if len(paths) == 0 {
		return ""
	}
	sort.Strings(paths)
	closest := closestRefPath(n, missedPath, paths)
	more := ""
	shown := paths
	if len(shown) > maxHintPaths {
		shown, more = shown[:maxHintPaths], " 等"
	}
	hint := fmt.Sprintf("；第 %d 步的结果里能引用的有：%s%s", n, strings.Join(shown, "、"), more)
	if closest != "" {
		hint += fmt.Sprintf("（最接近的路径可能是 %s）", closest)
	}
	return hint
}

// closestRefPath 在可用路径里找最接近 missedPath 的一条（如 $1.id 匹配 $1.customer.id、$1.statu 匹配 $1.status）。
func closestRefPath(n int, missedPath string, paths []string) string {
	missedPath = strings.TrimSpace(missedPath)
	if missedPath == "" {
		return ""
	}
	prefix := fmt.Sprintf("$%d.", n)
	// 1. 完整后缀段匹配（如 id -> $1.customer.id，items.id -> $1.order.items.id）。
	suffix := "." + missedPath
	best := ""
	for _, p := range paths {
		if strings.HasSuffix(p, suffix) {
			if best == "" || len(p) < len(best) {
				best = p
			}
		}
	}
	if best != "" {
		return best
	}
	// 2. 末段完全一致（如 order.id -> $1.customer.id 或 items.0.id）。
	lastSeg := missedPath
	if dot := strings.LastIndexByte(missedPath, '.'); dot >= 0 {
		lastSeg = missedPath[dot+1:]
	}
	if lastSeg != missedPath && lastSeg != "" {
		lastSuffix := "." + lastSeg
		for _, p := range paths {
			if strings.HasSuffix(p, lastSuffix) {
				if best == "" || len(p) < len(best) {
					best = p
				}
			}
		}
		if best != "" {
			return best
		}
	}
	// 3. 末段编辑距离兜底（最多差 2 个字符且不超过较长串长度的一半，避免短词误配）。
	if len(lastSeg) < 3 {
		return ""
	}
	bestDist := 3
	for _, p := range paths {
		rel := strings.TrimPrefix(p, prefix)
		candLast := rel
		if dot := strings.LastIndexByte(rel, '.'); dot >= 0 {
			candLast = rel[dot+1:]
		}
		if len(candLast) < 3 {
			continue
		}
		d := editDistance(strings.ToLower(lastSeg), strings.ToLower(candLast))
		maxLen := max(len(lastSeg), len(candLast))
		if d > 0 && d <= 2 && d*2 <= maxLen {
			if d < bestDist || (d == bestDist && (best == "" || len(p) < len(best))) {
				bestDist = d
				best = p
			}
		}
	}
	return best
}

func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, curr[j-1]+1, prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[len(rb)]
}

// resolveParams 在执行第 seq 步（从 1 起）前，把参数里的引用换成前面各步执行结果里的值；换完的参数才做 schema 校验。
func resolveParams(seq int, params json.RawMessage, results []any) (json.RawMessage, error) {
	v, err := decodeJSON(params)
	if err != nil {
		return nil, &ops.ToolError{Messages: []string{"params must be an object"}}
	}
	out, err := substitute(v, func(ref string, n int, path string) (any, error) {
		if n < 1 || n > len(results) || n >= seq {
			return nil, &ops.ToolError{Messages: []string{fmt.Sprintf("引用 %s 不对：第 %d 步只能引用前面的步", ref, seq)}}
		}
		value, ok := lookup(results[n-1], path)
		if !ok {
			return nil, &ops.ToolError{Messages: []string{fmt.Sprintf("引用 %s 在第 %d 步的结果里取不到值%s", ref, n, refHint(n, path, results[n-1]))}}
		}
		return value, nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

// runSteps 在 env 的事务里以 env.Caller 的身份按顺序执行每一步：先把参数里的引用换成前面各步的真实结果，
// 再走 PrepareDraft 同一套复检（权限、附加权限、参数 schema）和原 Handle。返回每一步的执行结果；
// 任一步失败返回 StepError，由调用者的事务回滚整组。起草试跑（verb 为空）和确认执行（verb 为「没办成」）共用它。
func (s service) runSteps(ctx context.Context, env ops.Env, steps []stepInput, verb string) ([]json.RawMessage, error) {
	raws := make([]json.RawMessage, 0, len(steps))
	decoded := make([]any, 0, len(steps))
	for i, step := range steps {
		seq := i + 1
		fail := func(err error) error { return &StepError{Seq: seq, Operation: step.Operation, Verb: verb, Err: err} }
		params := step.Params
		if !step.literal {
			var err error
			if params, err = resolveParams(seq, step.Params, decoded); err != nil {
				return nil, fail(err)
			}
		}
		execute, err := s.registry.PrepareDraft(env.Caller, step.Operation, params)
		if err != nil {
			return nil, fail(err)
		}
		// 高风险步先算代码预览：前面各步已在本事务里写入，预览看到的是这一步执行前的真实数据；出错就整组不执行。
		if err := s.requirePreview(ctx, env, step.Operation, params); err != nil {
			return nil, fail(err)
		}
		out, err := execute(ctx, env)
		if err != nil {
			return nil, fail(err)
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		value, err := decodeJSON(raw)
		if err != nil {
			return nil, err
		}
		raws = append(raws, raw)
		decoded = append(decoded, value)
	}
	return raws, nil
}

// checkCompose 在起草前检查一组草稿的输入：步数、每步是可起草的操作且调用者有它的全部权限、引用只指向前面的步、摘要。
// 参数的 schema 在引用换成真实结果之后才能校验，放在试跑里。
func (s service) checkCompose(c ops.Caller, in *ComposeInput) ([]stepInput, string, error) {
	if len(in.Steps) < minComposeSteps || len(in.Steps) > maxComposeSteps {
		return nil, "", &ops.ToolError{Messages: []string{fmt.Sprintf("草稿组最少 %d 步、最多 %d 步；只有 1 步就直接起草那一个操作", minComposeSteps, maxComposeSteps)}}
	}
	steps := make([]stepInput, len(in.Steps))
	for i, step := range in.Steps {
		seq := i + 1
		if err := s.registry.CheckDraftOperation(c, step.Operation); err != nil {
			if errors.Is(err, ops.ErrUnknownOperation) {
				return nil, "", &ops.ToolError{Messages: []string{fmt.Sprintf("第 %d 步（%s）不是可起草的写操作，不能放进草稿组", seq, step.Operation)}}
			}
			return nil, "", &StepError{Seq: seq, Operation: step.Operation, Err: err}
		}
		params := step.Params
		if params == nil {
			params = map[string]any{}
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, "", err
		}
		// 步骤参数里的 utterance、summary 和单张起草同一规则：剥掉；组的原话和摘要在组上。
		if raw, err = ops.StripDraftFields(raw); err != nil {
			return nil, "", &StepError{Seq: seq, Operation: step.Operation, Err: err}
		}
		if err := checkRefs(seq, raw); err != nil {
			return nil, "", &StepError{Seq: seq, Operation: step.Operation, Err: err}
		}
		steps[i] = stepInput{Operation: step.Operation, Params: raw}
	}
	if strings.TrimSpace(in.Summary) == "" {
		names := make([]string, len(steps))
		for i, step := range steps {
			names[i] = step.Operation
		}
		return steps, "草稿组：" + strings.Join(names, " → "), nil
	}
	summary, err := checkUpdatedSummary(in.Summary)
	if err != nil {
		return nil, "", err
	}
	return steps, summary, nil
}

// compose 起草一组草稿：先在单独的事务里按顺序真跑每一步（试跑），事务一律回滚，每一步的执行结果存为该步的预览；
// 任一步失败就报「第 N 步（操作名）：原错误」、不建草稿。试跑成功才在本次事务里落库。
func (s service) compose(ctx context.Context, env ops.Env, in *ComposeInput) (*Draft, error) {
	steps, summary, err := s.checkCompose(env.Caller, in)
	if err != nil {
		return nil, err
	}
	stepsJSON, err := json.Marshal(steps)
	if err != nil {
		return nil, err
	}
	runID, digest := runIdempotency(ctx, ops.ComposeDraft, stepsJSON)
	// #727：同一运行已经起草过同一组步骤（操作+参数摘要）直接返回已有草稿，不再试跑/新建；并发重放同键先取事务咨询锁排队。
	if runID != nil {
		if err := env.Q.LockDraftReplay(ctx, draftReplayLockKey(env, runID, ops.ComposeDraft, digest)); err != nil {
			return nil, err
		}
	}
	if existing, ok, err := s.findRunDraft(ctx, env, runID, ops.ComposeDraft, digest); err != nil {
		return nil, err
	} else if ok {
		rows, err := stepsOf(ctx, env, existing)
		if err != nil {
			return nil, err
		}
		return s.viewOne(ctx, env, existing, rows)
	}
	var previews []json.RawMessage
	err = s.registry.RunRolledBack(ctx, env.Caller, env.Now, func(ctx context.Context, trial ops.Env) error {
		var err error
		previews, err = s.runSteps(ctx, trial, steps, "")
		return err
	})
	if err != nil {
		return nil, err
	}
	d, err := s.createRow(ctx, env, ops.ComposeDraft, json.RawMessage(`{}`), in.Utterance, summary, runID, digest)
	if err != nil {
		return nil, err
	}
	rows := make([]dbgen.AiDraftStep, len(steps))
	for i, step := range steps {
		arg := dbgen.CreateDraftStepParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, DraftID: d.ID, Seq: int32(i + 1), Operation: step.Operation, Params: step.Params, Preview: previews[i]}
		if err := env.Q.CreateDraftStep(ctx, arg); err != nil {
			return nil, err
		}
		rows[i] = dbgen.AiDraftStep{TenantID: arg.TenantID, StoreID: arg.StoreID, DraftID: arg.DraftID, Seq: arg.Seq, Operation: arg.Operation, Params: arg.Params, Preview: arg.Preview}
	}
	return s.viewOne(ctx, env, d, rows)
}

// trialFailed 是单张草稿起草或修改时试跑没通过的错误文字开头。
const trialFailed = "试跑没通过："

// trialNotFoundHint 接在「找不到」之后：AI 常把还没建的对象（新顾客）当成已存在的编号起草。
const trialNotFoundHint = "。如果要用到的对象还没建（比如新顾客），用 compose_draft 把新建和后续操作放进一组，后一步引用前一步的结果"

// trialSingle 在起草或修改单张草稿时试跑它：和草稿组的试跑共用 RunRolledBack 和 runSteps（一步），
// 单独事务里真跑、一律回滚，不留下任何数据。业务规则、找不到、无权和参数错误都拒绝；单张草稿的参数从不解析 $ 引用（确认时也不解析），错误前加「试跑没通过：」并保持原错误的状态码；
// 找不到再补一句改用草稿组的提示。内部错误原样返回。试跑以起草人身份、按人工通道（ChannelHTTP）跑，不拒绝人工确认能通过的操作。
func (s service) trialSingle(ctx context.Context, env ops.Env, operation string, params json.RawMessage) error {
	// 试跑只返回错误、不把数据交给模型，所以按人工确认的通道（HTTP）跑。#503 之后授予店长不再看通道，
	// 目前两种通道在试跑里行为相同；这里仍按人工通道跑，免得以后有操作按通道拒绝时试跑和确认不一致。
	caller := env.Caller
	caller.Channel = ops.ChannelHTTP
	err := s.registry.RunRolledBack(ctx, caller, env.Now, func(ctx context.Context, trial ops.Env) error {
		_, err := s.runSteps(ctx, trial, []stepInput{{Operation: operation, Params: params, literal: true}}, "")
		return err
	})
	if err == nil {
		return nil
	}
	var step *StepError
	if errors.As(err, &step) {
		err = step.Err
	}
	var rule *ops.RuleError
	var tool *ops.ToolError
	switch {
	case errors.As(err, &rule):
		return ops.Rule(trialFailed + rule.Message)
	case errors.As(err, &tool):
		msgs := append([]string{}, tool.Messages...)
		if len(msgs) > 0 {
			msgs[0] = trialFailed + msgs[0]
		}
		return &ops.ToolError{Messages: msgs}
	case errors.Is(err, ops.ErrNotFound):
		return fmt.Errorf("%s%w%s", trialFailed, err, trialNotFoundHint)
	case errors.Is(err, ops.ErrForbidden):
		return fmt.Errorf("%s%w", trialFailed, err)
	}
	return err
}

// groupVisible 报告非发起人能否看到一组草稿：每一步的操作都要满足草稿可见条件；没有步骤的组谁也看不到。
func (s service) groupVisible(c ops.Caller, steps []dbgen.AiDraftStep) bool {
	if len(steps) == 0 {
		return false
	}
	for _, step := range steps {
		if ok, err := s.registry.DraftVisible(c, step.Operation); err != nil || !ok {
			return false
		}
	}
	return true
}

// groupCanConfirm 报告调用者对每一步的操作都有权限。存的参数带着引用，做不了 schema 校验，所以这里只查权限；参数在确认时换完引用再校验。
func (s service) groupCanConfirm(c ops.Caller, steps []dbgen.AiDraftStep) bool {
	if len(steps) == 0 {
		return false
	}
	for _, step := range steps {
		if s.registry.CheckDraftOperation(c, step.Operation) != nil {
			return false
		}
	}
	return true
}

// loadSteps 一次查询取这批草稿里组合草稿的全部步骤，按草稿分组；没有组合草稿时不查。
func loadSteps(ctx context.Context, env ops.Env, rows []dbgen.AiDraft) (map[uuid.UUID][]dbgen.AiDraftStep, error) {
	var ids []uuid.UUID
	for _, d := range rows {
		if d.Operation == ops.ComposeDraft {
			ids = append(ids, d.ID)
		}
	}
	out := map[uuid.UUID][]dbgen.AiDraftStep{}
	if len(ids) == 0 {
		return out, nil
	}
	steps, err := env.Q.ListDraftSteps(ctx, dbgen.ListDraftStepsParams{StoreID: env.Caller.StoreID, DraftIds: ids})
	if err != nil {
		return nil, err
	}
	for _, step := range steps {
		out[step.DraftID] = append(out[step.DraftID], step)
	}
	return out, nil
}

// stepsOf 取一张草稿的步骤；单张草稿没有。
func stepsOf(ctx context.Context, env ops.Env, d dbgen.AiDraft) ([]dbgen.AiDraftStep, error) {
	if d.Operation != ops.ComposeDraft {
		return nil, nil
	}
	m, err := loadSteps(ctx, env, []dbgen.AiDraft{d})
	return m[d.ID], err
}

// stepViews 是步骤给调用者看的样子：参数、预览、结果都按权限打码。
func (s service) stepViews(env ops.Env, steps []dbgen.AiDraftStep) ([]DraftStep, error) {
	if len(steps) == 0 {
		return nil, nil
	}
	out := make([]DraftStep, len(steps))
	for i, step := range steps {
		v := DraftStep{Seq: step.Seq, Operation: step.Operation, Title: s.registry.OperationSummary(step.Operation), HighRisk: s.registry.HighRisk(step.Operation)}
		var err error
		if v.Params, err = redact(env, step.Params); err != nil {
			return nil, err
		}
		if v.Preview, err = redact(env, step.Preview); err != nil {
			return nil, err
		}
		if v.Result, err = redact(env, step.Result); err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// confirmSteps 在确认事务里按顺序执行每一步，并把每步的执行结果写回该步。
func (s service) confirmSteps(ctx context.Context, env ops.Env, d dbgen.AiDraft, steps []dbgen.AiDraftStep) error {
	results, err := s.runSteps(ctx, env, inputsOf(steps), "没办成")
	if err != nil {
		return err
	}
	for i, step := range steps {
		if err := env.Q.SetDraftStepResult(ctx, dbgen.SetDraftStepResultParams{StoreID: env.Caller.StoreID, DraftID: d.ID, Seq: step.Seq, Result: results[i]}); err != nil {
			return err
		}
	}
	return nil
}

// createRow 写草稿主行和「created」事件；单张和组合共用。
func (s service) createRow(ctx context.Context, env ops.Env, operation string, params json.RawMessage, utterance, summary string, runID *uuid.UUID, digest *string) (dbgen.AiDraft, error) {
	if err := s.expireDue(ctx, env); err != nil {
		return dbgen.AiDraft{}, err
	}
	day, deadline, err := businessDay(ctx, env)
	if err != nil {
		return dbgen.AiDraft{}, err
	}
	d, err := env.Q.CreateDraft(ctx, dbgen.CreateDraftParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, Initiator: env.Caller.StaffID, Operation: operation, Utterance: utterance, Params: params, Summary: summary, BusinessDate: pgtype.Date{Time: day, Valid: true}, ExpiresAt: stamp(deadline), CreatedAt: stamp(env.Now), RunID: runID, InputDigest: digest})
	if err != nil {
		return d, err
	}
	return d, event(ctx, env, d, "created", nil, nil)
}

// ResultFacts 是一步执行结果里给对话回传的事实：结果编号和状态。
type ResultFacts struct {
	IDs      []string
	Statuses []string
}

// FactsOf 从执行结果 JSON 里取编号和状态：顶层的 id、status，列表结果 items 里每项的，以及顶层每个子对象（如 customer）里的。
func FactsOf(raw []byte) ResultFacts {
	var facts ResultFacts
	var top map[string]any
	if json.Unmarshal(raw, &top) != nil {
		return facts
	}
	add := func(m map[string]any) {
		if id, ok := m["id"].(string); ok && id != "" && !containsString(facts.IDs, id) {
			facts.IDs = append(facts.IDs, id)
		}
		if st, ok := m["status"].(string); ok && st != "" && !containsString(facts.Statuses, st) {
			facts.Statuses = append(facts.Statuses, st)
		}
	}
	add(top)
	if items, ok := top["items"].([]any); ok {
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				add(m)
			}
		}
	}
	keys := make([]string, 0, len(top))
	for key := range top {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if m, ok := top[key].(map[string]any); ok {
			add(m)
		}
	}
	return facts
}

func containsString(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// StepFacts 是草稿确认后某一步（单张草稿算第 1 步）的操作名和结果事实。
type StepFacts struct {
	Seq       int
	Operation string
	Facts     ResultFacts
}

// ResultSteps 读一张已确认草稿每一步的操作名和结果事实：组合草稿按步，单张草稿按本行的结果；没有存结果的步事实为空。
func ResultSteps(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, d dbgen.AiDraft) ([]StepFacts, error) {
	if d.Operation != ops.ComposeDraft {
		return []StepFacts{{Seq: 1, Operation: d.Operation, Facts: FactsOf(d.Result)}}, nil
	}
	rows, err := q.ListDraftSteps(ctx, dbgen.ListDraftStepsParams{StoreID: storeID, DraftIds: []uuid.UUID{d.ID}})
	if err != nil {
		return nil, err
	}
	out := make([]StepFacts, len(rows))
	for i, row := range rows {
		out[i] = StepFacts{Seq: int(row.Seq), Operation: row.Operation, Facts: FactsOf(row.Result)}
	}
	return out, nil
}
