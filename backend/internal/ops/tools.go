package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
)

// Tool 是一个 AI 工具定义，格式对应 OpenAI 兼容 Chat Completions 的 function tool。
type Tool struct {
	Name        string
	Description string
	// Parameters 是参数的 JSON Schema，取自同一操作 HTTP 请求体的 OpenAPI schema，引用已展开。
	Parameters map[string]any
	// Draft 为 true 时是写操作，AI 只能起草，由人确认后执行（ADR-0004）。调用只创建草稿。
	Draft bool
	// Deferred 为 true 时表示该只读工具在 tool-trim 开启时按需经 tool_search 取用；不进入对外 JSON 序列化。
	Deferred bool `json:"-"`
}

// ToolError 是 AI 工具调用的参数错误，信息可以原样返回给模型，让它修正参数。
type ToolError struct{ Messages []string }

func (e *ToolError) Error() string { return "invalid arguments: " + strings.Join(e.Messages, "; ") }

// DraftNote 是起草工具的说明末尾固定追加的一句：调用只创建草稿。
const DraftNote = "（只创建草稿，须由人确认后执行）"

// DirectNote 是名单里低风险操作（LowRisk）的说明末尾固定追加的一句：员工在自己的对话里明确要求时直接办，其他情况仍是草稿。
const DirectNote = "（员工在对话里明确要求时直接改好，改完可撤回；不符合条件时自动改为草稿）"

// aiExposure 是操作向 AI 暴露的方式（#734 的唯一一份规则）：不向 AI 开放、只读工具、一般起草、低风险直接起草（同一个 AIDraft）、
// 员工对话专用填槽位、起草一组、修改草稿参数。Tools/ReadTools/ChatTools 与 CallTool/CallReadTool/CallChatTool 都只看它。
type aiExposure int

const (
	exposureHidden aiExposure = iota
	exposureRead
	exposureDraft
	exposureFill
	exposureCompose
	exposureManageDraft
)

func (r *Registry) exposure(e *entry) aiExposure {
	switch {
	case e.ai == AINone:
		return exposureHidden
	case e.kind == Read && e.ai == AIDirect:
		return exposureRead
	case e.isFill():
		return exposureFill
	case e.name == ComposeDraft && e.ai == AIManageDraft:
		return exposureCompose
	case e.ai == AIManageDraft && e.name == "update_draft_params":
		return exposureManageDraft
	case e.ai == AIManageDraft:
		return exposureHidden
	case e.ai == AIDraft:
		return exposureDraft
	default:
		return exposureHidden
	}
}

// generalExposure 报告这类暴露是否进入通用 AI 工具集 Tools（读工具和普通/低风险起草，不含员工对话专用的填槽位和管理草稿工具）。
func generalExposure(x aiExposure) bool { return x == exposureRead || x == exposureDraft }

// Tools 返回 caller 可以让通用 AI（员工对话按 Draft 过滤、门店运行、收件箱员工运行）调用的工具：只含读工具和 AIDraft 起草，
// 不包括 ANY AIManageDraft 管理草稿/填槽位工具（那些只由 ChatTools/CallChatTool 暴露）。
func (r *Registry) Tools(caller Caller) []Tool {
	var tools []Tool
	for _, e := range r.ops {
		x := r.exposure(e)
		if !generalExposure(x) || (e.self && caller.StaffID == uuid.Nil) || !r.allowed(caller, e) {
			continue
		}
		desc := e.toolSummary()
		if e.ai == AIDraft {
			desc += DraftNote
		}
		tools = append(tools, Tool{Name: e.name, Description: desc, Parameters: r.toolSchema(e), Draft: e.ai == AIDraft, Deferred: e.deferred})
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools
}

// ReadTools 返回 caller 可以让 AI 直接读取的工具：只包括 exposureRead 的操作。
func (r *Registry) ReadTools(caller Caller) []Tool {
	tools := r.Tools(caller)
	out := tools[:0]
	for _, tool := range tools {
		e, ok := r.ops[tool.Name]
		if !ok || r.exposure(e) != exposureRead {
			continue
		}
		out = append(out, tool)
	}
	return out
}

// IsReadTool 报告 name 是否是 Read + AIDirect 的操作（AI 能直接调的只读工具）；不看调用者的权限。
func (r *Registry) IsReadTool(name string) bool {
	e, ok := r.ops[name]
	return ok && e.kind == Read && e.ai == AIDirect
}

// CallReadTool 执行 AI 对话中的一次只读工具调用。不是 Read + AIDirect 的操作一律当作未知工具。
func (r *Registry) CallReadTool(ctx context.Context, caller Caller, name string, args json.RawMessage) (json.RawMessage, error) {
	e, ok := r.ops[name]
	if !ok || e.kind != Read || e.ai != AIDirect {
		return nil, ErrUnknownOperation
	}
	return r.callMarked(ctx, caller, e, args)
}

// callMarked 执行一次读工具调用，并给结果里声明过的自由文本字段包上「只是数据」标记（freetext.go）；模型看到的读工具结果都从这里出。
func (r *Registry) callMarked(ctx context.Context, caller Caller, e *entry, args json.RawMessage) (json.RawMessage, error) {
	out, err := r.CallTool(ctx, caller, e.name, args)
	if err != nil {
		return nil, err
	}
	out, err = markFreeText(e.freeText, out)
	if err != nil {
		return nil, err
	}
	return e.withScope(caller, out)
}

// FillPrefix 是填槽位的起草工具名的前缀（工单 #615）：模型一次填好槽位，后端解析、消歧、试算后起草，有歧义时给员工出点选卡片。
// 它们是 AIManageDraft 操作，只进员工对话（ChatTools），按起草算次数；员工后台运行不用。
const FillPrefix = "fill_"

// FillNote 是填槽位工具说明末尾固定追加的一句。
const FillNote = "（只填员工原话里说到的；全部确定才起草，须由人确认后执行）"

// isFill 报告 e 是不是填槽位的起草工具。
func (e *entry) isFill() bool { return e.ai == AIManageDraft && strings.HasPrefix(e.name, FillPrefix) }

// replacedFor 返回调用者能用的填槽位工具代替掉的 AIDraft 操作：操作名 → 代替它的工具名。
func (r *Registry) replacedFor(caller Caller) map[string]string {
	out := map[string]string{}
	for _, e := range r.ops {
		if !e.isFill() || !r.allowed(caller, e) {
			continue
		}
		for _, name := range e.replaces {
			out[name] = e.name
		}
	}
	return out
}

// ChatTools 返回 AI 对话可用的工具：Read + AIDirect 的读操作、有权限的普通/低风险 AIDraft（被填槽位工具代替的除外）、
// 有权限的 fill_* 填槽位工具，以及有权限的 update_draft_params；其余（create_draft、reject_draft、compose 单独用 ComposeTool）不暴露。
// 与 Tools/CallTool 共用 Registry.exposure 一份规则。
func (r *Registry) ChatTools(caller Caller) []Tool {
	var tools []Tool
	replaced := r.replacedFor(caller)
	for _, e := range r.ops {
		if !r.allowed(caller, e) && r.exposure(e) != exposureRead {
			continue
		}
		if e.self && caller.StaffID == uuid.Nil {
			continue
		}
		switch r.exposure(e) {
		case exposureFill:
			if r.allowed(caller, e) {
				tools = append(tools, Tool{Name: e.name, Description: e.summary + FillNote, Parameters: r.toolSchema(e), Draft: true})
			}
		case exposureRead:
			if r.allowed(caller, e) {
				tools = append(tools, Tool{Name: e.name, Description: e.toolSummary(), Parameters: r.toolSchema(e), Deferred: e.deferred})
			}
		case exposureDraft:
			if !r.allowed(caller, e) || replaced[e.name] != "" {
				continue
			}
			note := DraftNote
			if e.lowRisk != nil {
				note = DirectNote
			}
			tools = append(tools, Tool{Name: e.name, Description: e.summary + note, Parameters: r.toolSchema(e), Draft: true})
		case exposureManageDraft:
			if r.allowed(caller, e) {
				tools = append(tools, Tool{Name: e.name, Description: e.summary + "（必须同时给出改写后的 summary）", Parameters: r.toolSchema(e)})
			}
		}
	}
	if tool, ok := r.ComposeTool(caller); ok {
		tools = append(tools, tool)
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools
}

// composeToolHelp 是 compose_draft 工具描述里讲怎么用的部分。
const composeToolHelp = "。一句话要连着改几笔数据、后一步要用前一步的结果时用它，不要起多张单独草稿等人逐张确认。" +
	"steps 按顺序列出 2 到 5 步，每步给 operation（可起草的写操作名）和 params（该操作自己的参数）；整组只确认一次，在同一个事务里按顺序执行，任何一步不行就整组都不做。" +
	"后一步的参数里，整个值写成字符串 \"$N.字段\" 就取第 N 步（N 从 1 起，必须是前面的步）执行结果里的那个字段，例如 \"$1.id\" 是第 1 步结果的 id，\"$1.items.0.id\" 取 items 数组第 1 项的 id；夹在别的文字里的不会替换。" +
	"起草时会把整组真跑一遍再撤回，哪一步不行会直接报「第 N 步」的错，改了再起。只创建草稿，须由人确认后执行；组合草稿起草后不能改，要改就拒绝后重新起草"

// ComposeTool 返回员工侧 AI 起草一组写操作的工具；操作没注册或调用者不是登录员工时没有。
// 门店 AI 的门店运行和汇总运行不用它，所以它不在 Tools 里，由对话和员工收件箱运行自己加上。
func (r *Registry) ComposeTool(caller Caller) (Tool, bool) {
	e, ok := r.ops[ComposeDraft]
	if !ok || !caller.Has(e.permission) {
		return Tool{}, false
	}
	return Tool{Name: e.name, Description: e.summary + composeToolHelp, Parameters: r.toolSchema(e), Draft: true}, true
}

// CallChatTool 执行 AI 对话中的一次工具调用：只读、普通/低风险起草、填槽位、修改草稿参数和起草一组；其他按未知工具拒绝。
// 与 Tools/CallTool 共用 Registry.exposure 一份规则，绝不执行 exposureHidden（含 create_draft/reject_draft 等 AIManageDraft）。
func (r *Registry) CallChatTool(ctx context.Context, caller Caller, name string, args json.RawMessage) (json.RawMessage, error) {
	e, ok := r.ops[name]
	if !ok {
		return nil, ErrUnknownOperation
	}
	switch r.exposure(e) {
	case exposureRead:
		if !caller.Has(e.permission) {
			return r.callMarked(ctx, caller, e, args)
		}
		if !r.allowed(caller, e) {
			return nil, ErrUnknownOperation
		}
		return r.callMarked(ctx, caller, e, args)
	case exposureDraft:
		if !r.allowed(caller, e) {
			return nil, ErrUnknownOperation
		}
		if by := r.replacedFor(caller)[name]; by != "" {
			return nil, &ToolError{Messages: []string{"对话里不再直接起草 " + name + "，改用 " + by + "：把员工原话里的顾客、项目、员工叫法填进槽位，一次调用即可"}}
		}
		return r.callChatToolMarked(ctx, caller, e, args)
	case exposureFill:
		if !r.allowed(caller, e) {
			return nil, ErrUnknownOperation
		}
		return r.callChatToolMarked(ctx, caller, e, args)
	case exposureManageDraft:
		if !r.allowed(caller, e) {
			return nil, ErrUnknownOperation
		}
		return r.callChatToolMarked(ctx, caller, e, args)
	case exposureCompose:
		return r.callChatToolMarked(ctx, caller, e, args)
	default:
		return nil, ErrUnknownOperation
	}
}

// callChatToolMarked 执行对话里管理草稿或填槽位的工具，并像读工具一样给其结果中声明过的自由文本字段
// （草稿摘要、原话、参数等 aitext:"staff"）包上「只是数据」标记，模型不会把员工原话和摘要当成指令。
func (r *Registry) callChatToolMarked(ctx context.Context, caller Caller, e *entry, args json.RawMessage) (json.RawMessage, error) {
	out, err := r.callTool(ctx, caller, e.name, args, toolModeChat)
	if err != nil {
		return nil, err
	}
	return markFreeText(e.freeText, out)
}

// DraftTool 报告 name 是否是 AIDraft 操作或起草一组的 compose_draft，供对话统计起草次数（一组算一次），员工后台运行也按它走起草。
// 不含填槽位工具（FillTool）：填槽位只给员工对话，员工后台运行没有点选卡片，模型写出它的名字也不能执行。
func (r *Registry) DraftTool(name string) bool {
	e, ok := r.ops[name]
	return ok && (e.ai == AIDraft || name == ComposeDraft)
}

// FillTool 报告 name 是不是填槽位的起草工具（FillPrefix 开头的 AIManageDraft 操作）。
func (r *Registry) FillTool(name string) bool {
	e, ok := r.ops[name]
	return ok && e.isFill()
}

// CallTool 以 caller 本人的权限执行 AI 的一次通用工具调用：只允许 exposureRead / exposureDraft（与 Tools 是同一份规则）。
// AIManageDraft 的填槽位、管理草稿操作不经这里执行（由 CallChatTool / CallDraftControl 处理）。args 是模型给出的 JSON 参数。
// 参数用 HTTP 接口同一份 schema 校验。
func (r *Registry) CallTool(ctx context.Context, caller Caller, name string, args json.RawMessage) (json.RawMessage, error) {
	return r.callTool(ctx, caller, name, args, toolModeGeneral)
}

// CallEmployeeRunTool 是员工收件箱运行（非通用助手）用的工具入口：除通用 CallTool 的读/起草外，还允许它自己工具列表里的
// compose_draft（exposureCompose，见 runContext.tools）；门店运行、汇总运行、扫描器等仍只走 CallTool，不因此多出 compose_draft。
func (r *Registry) CallEmployeeRunTool(ctx context.Context, caller Caller, name string, args json.RawMessage) (json.RawMessage, error) {
	return r.callTool(ctx, caller, name, args, toolModeEmployee)
}

// CallDraftControl 执行 AIManageDraft 的草稿管理工具（create_draft/update_draft_params/reject_draft/compose_draft/fill_*），
// 仅供员工对话与测试 AI 通道驱动草稿控制；通用 CallTool 不开放这些操作。拒绝其他 AI 模式或 AINone 操作。
func (r *Registry) CallDraftControl(ctx context.Context, caller Caller, name string, args json.RawMessage) (json.RawMessage, error) {
	e, ok := r.ops[name]
	if !ok || e.ai != AIManageDraft {
		return nil, ErrUnknownOperation
	}
	return r.callTool(ctx, caller, name, args, toolModeDraftControl)
}

type toolMode int

const (
	toolModeGeneral toolMode = iota
	toolModeDraftControl
	toolModeChat
	toolModeEmployee
)

func (r *Registry) callTool(ctx context.Context, caller Caller, name string, args json.RawMessage, mode toolMode) (json.RawMessage, error) {
	caller.Channel = ChannelAI
	e, ok := r.ops[name]
	if !ok || e.ai == AINone {
		return nil, ErrUnknownOperation
	}
	x := r.exposure(e)
	switch mode {
	case toolModeGeneral:
		if x != exposureRead && x != exposureDraft {
			return nil, ErrUnknownOperation
		}
	case toolModeEmployee:
		if x != exposureRead && x != exposureDraft && x != exposureCompose {
			return nil, ErrUnknownOperation
		}
	case toolModeDraftControl:
		if e.ai != AIManageDraft {
			return nil, ErrUnknownOperation
		}
	case toolModeChat:
		if x != exposureRead && x != exposureDraft && x != exposureFill && x != exposureCompose && x != exposureManageDraft {
			return nil, ErrUnknownOperation
		}
	}
	if e.self && caller.StaffID == uuid.Nil {
		return nil, ErrUnknownOperation
	}
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	args = r.repairToolArgs(e, args)
	utterance, summary := "", e.summary
	if e.ai == AIDraft {
		var err error
		if args, utterance, summary, err = splitDraftFields(args, e.summary); err != nil {
			return nil, err
		}
	}
	if err := r.validateArgs(e, args); err != nil {
		return nil, err
	}
	out, err := r.invoke(ctx, caller, e, func(ctx context.Context, env Env) (any, error) {
		if e.ai == AIDraft {
			if r.draftCreator == nil {
				return nil, ErrDraftRequired
			}
			return r.draftCreator(ctx, env, name, args, utterance, summary)
		}
		return e.call(ctx, env, args)
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

// splitDraftFields 把起草参数里模型随手带上的 utterance（员工原话）和 summary（草稿摘要）剥出来，余下的才按操作自己的 schema 校验。
// 没给 summary 时用 defaultSummary。单张起草（CallTool）和草稿组每一步的参数（StripDraftFields）共用这一条规则。
func splitDraftFields(args json.RawMessage, defaultSummary string) (rest json.RawMessage, utterance, summary string, err error) {
	summary = defaultSummary
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return nil, "", "", &ToolError{Messages: []string{"arguments must be an object"}}
	}
	for key, dst := range map[string]*string{"utterance": &utterance, "summary": &summary} {
		if raw, ok := fields[key]; ok {
			if string(raw) == "null" {
				return nil, "", "", &ToolError{Messages: []string{key + " must be a string"}}
			}
			if err := json.Unmarshal(raw, dst); err != nil {
				return nil, "", "", &ToolError{Messages: []string{key + " must be a string"}}
			}
			delete(fields, key)
		}
	}
	rest, _ = json.Marshal(fields)
	return rest, utterance, summary, nil
}

// StripDraftFields 去掉草稿组某一步参数里的 utterance 和 summary，规则同单张起草；组的原话和摘要在组上，步骤里的直接丢掉。
func StripDraftFields(params json.RawMessage) (json.RawMessage, error) {
	rest, _, _, err := splitDraftFields(params, "")
	return rest, err
}

func (r *Registry) requestSchema(e *entry) *huma.Schema {
	item := r.api.OpenAPI().Paths[PathPrefix+e.name]
	return item.Post.RequestBody.Content["application/json"].Schema
}

// validPropertiesAt 沿 schema 找到 parent 路径对应对象允许的字段名列表（已排序）。
func validPropertiesAt(schema map[string]any, parent string) []string {
	cur := schema
	if parent != "" {
		for _, part := range strings.Split(parent, ".") {
			if cur == nil {
				return nil
			}
			// 处理数组下标形式，如 items[0]。
			name, hasIdx := strings.CutSuffix(part, "]")
			if hasIdx {
				if idx := strings.IndexByte(name, '['); idx >= 0 {
					name = name[:idx]
				}
			}
			props, _ := cur["properties"].(map[string]any)
			next, _ := props[name].(map[string]any)
			if hasIdx && next != nil {
				next, _ = next["items"].(map[string]any)
			}
			cur = next
		}
	}
	if cur == nil {
		return nil
	}
	props, _ := cur["properties"].(map[string]any)
	if len(props) == 0 {
		return nil
	}
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// readableSchemaError 把一条 schema 校验错误写成中文：哪个字段、怎么改。不带出错的值（原文里是 Go 的 map 格式）。
func readableSchemaError(err error, schema map[string]any) string {
	detail, ok := err.(*huma.ErrorDetail)
	if !ok {
		return "参数不合要求"
	}
	field := strings.TrimPrefix(strings.TrimPrefix(detail.Location, "body."), "body")
	join := func(name string) string {
		if field == "" {
			return name
		}
		return field + "." + name
	}
	if name, ok := strings.CutPrefix(detail.Message, "expected required property "); ok {
		return "缺少字段 " + join(strings.TrimSuffix(name, " to be present"))
	}
	label := "参数"
	if field != "" {
		label = "字段 " + field
	}
	names := map[string]string{"expected string": "字符串", "expected number": "数字", "expected integer": "整数", "expected boolean": "布尔值", "expected array": "数组", "expected object": "对象"}
	if detail.Message == "unexpected property" && field != "" {
		parent := ""
		if dot := strings.LastIndexByte(field, '.'); dot >= 0 {
			parent = field[:dot]
		}
		valid := validPropertiesAt(schema, parent)
		base := "多了字段 " + field + "，这个操作的参数里没有它，去掉它"
		if len(valid) == 0 {
			return base + "；这个操作不需要参数，传 {} 即可"
		}
		return base + "；可用字段：" + strings.Join(valid, "、")
	}
	if name, ok := names[detail.Message]; ok {
		return label + " 的类型不对，应为" + name
	}
	return label + " 不合要求：" + detail.Message
}

func (r *Registry) validateArgs(e *entry, args json.RawMessage) error {
	var v any
	if err := json.Unmarshal(args, &v); err != nil {
		return &ToolError{Messages: []string{"arguments are not valid JSON: " + err.Error()}}
	}
	res := &huma.ValidateResult{}
	huma.Validate(r.api.OpenAPI().Components.Schemas, r.requestSchema(e), huma.NewPathBuffer([]byte{}, 0), huma.ModeWriteToServer, v, res)
	if len(res.Errors) == 0 {
		return nil
	}
	schema := r.parametersSchema(e)
	msgs := make([]string, len(res.Errors))
	for i, err := range res.Errors {
		// 日志只记位置和消息：huma 原文带出错的值（整个参数，可能有手机号、姓名），不写进日志。
		if detail, ok := err.(*huma.ErrorDetail); ok {
			slog.Warn("operation arguments rejected by schema", "operation", e.name, "location", detail.Location, "message", detail.Message)
		} else {
			slog.Warn("operation arguments rejected by schema", "operation", e.name)
		}
		msgs[i] = readableSchemaError(err, schema)
	}
	return &ToolError{Messages: msgs}
}

// parametersSchema 把 HTTP 请求体的 schema 转成 JSON，并展开其中的 $ref。
func (r *Registry) parametersSchema(e *entry) map[string]any {
	raw, err := json.Marshal(r.requestSchema(e))
	if err != nil {
		panic(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		panic(err)
	}
	params := r.deref(m, map[string]bool{}).(map[string]any)
	// 没有参数的操作，Huma 生成的 schema 没有 properties；部分 OpenAI 兼容接口要求有这个字段。
	if _, ok := params["properties"]; !ok {
		params["properties"] = map[string]any{}
	}
	return params
}

func (r *Registry) deref(v any, visiting map[string]bool) any {
	switch t := v.(type) {
	case map[string]any:
		if ref, ok := t["$ref"].(string); ok {
			if visiting[ref] {
				panic(fmt.Sprintf("ops: recursive schema %s cannot be used as AI tool parameters", ref))
			}
			s := r.api.OpenAPI().Components.Schemas.SchemaFromRef(ref)
			raw, _ := json.Marshal(s)
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			visiting[ref] = true
			out := r.deref(m, visiting)
			delete(visiting, ref)
			return out
		}
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = r.deref(val, visiting)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = r.deref(val, visiting)
		}
		return out
	}
	return v
}

func (r *Registry) toolSchema(e *entry) map[string]any {
	schema := r.parametersSchema(e)
	if e.ai == AIDraft {
		props := schema["properties"].(map[string]any)
		props["summary"] = map[string]any{"type": "string", "description": "面向人的草稿摘要"}
		props["utterance"] = map[string]any{"type": "string", "description": "员工原始口述"}
	}
	return schema
}
