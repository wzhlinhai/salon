package ops_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

type in struct{}
type out struct{}

func handle(context.Context, ops.Env, *in) (*out, error) { return &out{}, nil }

func newRegistry(t *testing.T) *ops.Registry {
	_, api := humatest.New(t)
	return ops.NewRegistry(nil, api, time.Now)
}

func valid() ops.Operation[in, out] {
	return ops.Operation[in, out]{
		Name: "do_thing", Summary: "示例", Kind: ops.Read, Permission: "thing.view", AI: ops.AIDirect, Handle: handle,
	}
}

func TestInvalidDeclarationsPanicAtRegistration(t *testing.T) {
	cases := map[string]struct {
		mutate func(*ops.Operation[in, out])
		want   string
	}{
		"name not usable as AI tool name": {func(o *ops.Operation[in, out]) { o.Name = "do.thing" }, "name must match"},
		"missing permission":              {func(o *ops.Operation[in, out]) { o.Permission = "" }, "permission is required"},
		"missing kind":                    {func(o *ops.Operation[in, out]) { o.Kind = 0 }, "kind must be"},
		"missing AI mode":                 {func(o *ops.Operation[in, out]) { o.AI = 0 }, "AI mode is required"},
		"write executed by AI directly":   {func(o *ops.Operation[in, out]) { o.Kind = ops.Write }, "cannot be executed by AI directly"},
		"draft view on non-draft op":      {func(o *ops.Operation[in, out]) { o.DraftViewRequires = []ops.Permission{"other.view"} }, "draft view requirements are only allowed on AIDraft operations"},
		"missing handler":                 {func(o *ops.Operation[in, out]) { o.Handle = nil }, "handler is required"},
		"high risk without preview": {func(o *ops.Operation[in, out]) {
			o.Kind, o.AI, o.HighRisk = ops.Write, ops.AIDraft, true
		}, "high-risk operations must declare a Preview"},
		"high risk on non-draft op": {func(o *ops.Operation[in, out]) {
			o.HighRisk = true
			o.Preview = func(context.Context, ops.Env, *in) (any, error) { return nil, nil }
		}, "high risk is only allowed on AIDraft operations"},
		"preview on non-draft op": {func(o *ops.Operation[in, out]) {
			o.Preview = func(context.Context, ops.Env, *in) (any, error) { return nil, nil }
		}, "preview is only allowed on AIDraft operations"},
		"low risk on non-draft op": {func(o *ops.Operation[in, out]) {
			o.Kind, o.AI = ops.Write, ops.AINone
			o.LowRisk = completeLowRisk()
		}, "low risk is only allowed on AIDraft write operations"},
		"low risk and high risk": {func(o *ops.Operation[in, out]) {
			o.Kind, o.AI, o.HighRisk = ops.Write, ops.AIDraft, true
			o.Preview = func(context.Context, ops.Env, *in) (any, error) { return nil, nil }
			o.LowRisk = completeLowRisk()
		}, "a high-risk operation cannot also be low risk"},
		"low risk without inverse": {func(o *ops.Operation[in, out]) {
			o.Kind, o.AI, o.RiskTier = ops.Write, ops.AIDraft, ops.TierStandard
			o.LowRisk = completeLowRisk()
			o.LowRisk.Inverse = ""
		}, "low risk needs Inverse, Describe and Undo"},
		"low risk without undo": {func(o *ops.Operation[in, out]) {
			o.Kind, o.AI, o.RiskTier = ops.Write, ops.AIDraft, ops.TierStandard
			o.LowRisk = completeLowRisk()
			o.LowRisk.Undo = nil
		}, "low risk needs Inverse, Describe and Undo"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			op := valid()
			c.mutate(&op)
			assertPanics(t, c.want, func() { ops.Register(newRegistry(t), op) })
		})
	}
}

func completeLowRisk() *ops.LowRisk[in, out] {
	return &ops.LowRisk[in, out]{
		Inverse:  "undo_thing",
		Describe: func(context.Context, ops.Env, *in) (string, error) { return "改了", nil },
		State:    func(context.Context, ops.Env, *in, *out, json.RawMessage) (any, error) { return struct{}{}, nil },
		Undo:     func(*in, *out, json.RawMessage) (any, error) { return struct{}{}, nil },
	}
}

type defaultFields struct {
	Kind string `json:"kind,omitempty" default:"service"`
}

type recursiveDefaultInput struct {
	Next   *recursiveDefaultInput `json:"next,omitempty"`
	Fields defaultFields          `json:"fields"`
}

func registerInput[I any](t *testing.T) {
	t.Helper()
	ops.Register(newRegistry(t), ops.Operation[I, out]{
		Name: "do_thing", Summary: "示例", Kind: ops.Read, Permission: "thing.view", AI: ops.AIDirect,
		Handle: func(context.Context, ops.Env, *I) (*out, error) { return &out{}, nil },
	})
}

func TestInputDefaultsPanicAtRegistration(t *testing.T) {
	cases := map[string]struct {
		register func(*testing.T)
		path     string
	}{
		"top level":  {registerInput[defaultFields], "Kind"},
		"embedded":   {registerInput[struct{ defaultFields }], "defaultFields.Kind"},
		"pointer":    {registerInput[struct{ Fields *defaultFields }], "Fields.Kind"},
		"slice":      {registerInput[struct{ Fields []defaultFields }], "Fields[].Kind"},
		"array":      {registerInput[struct{ Fields [2]defaultFields }], "Fields[].Kind"},
		"map values": {registerInput[struct{ Fields map[string]*defaultFields }], "Fields[value].Kind"},
		"recursive":  {registerInput[recursiveDefaultInput], "Fields.Kind"},
		"empty default": {registerInput[struct {
			Kind string `default:""`
		}], "Kind"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			want := `ops: invalid operation "do_thing": field ` + c.path + ": default must be set in the handler because the AI path does not apply huma defaults"
			assertPanics(t, want, func() { c.register(t) })
		})
	}
}

// TestScopedByOnlyOnDirectReadsWithANote 证明 ScopedBy 只能标在 Read + AIDirect 上，且标的权限要有范围说明，否则注册时 panic（#664）。
func TestScopedByOnlyOnDirectReadsWithANote(t *testing.T) {
	cases := map[string]struct {
		mutate func(*ops.Operation[in, out])
		want   string
	}{
		"write": {func(o *ops.Operation[in, out]) {
			o.Kind = ops.Write
			o.AI, o.RiskTier = ops.AIDraft, ops.TierStandard
			o.ScopedBy = "performance.view"
		}, "only AI direct reads can declare"},
		"read not for AI": {func(o *ops.Operation[in, out]) { o.AI = ops.AINone; o.ScopedBy = "performance.view" }, "only AI direct reads can declare"},
		"no scope note":   {func(o *ops.Operation[in, out]) { o.ScopedBy = "thing.view" }, `no scope note for permission "thing.view"`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			op := valid()
			c.mutate(&op)
			assertPanics(t, c.want, func() { ops.Register(newRegistry(t), op) })
		})
	}
	ok := valid()
	ok.ScopedBy = "performance.view"
	ops.Register(newRegistry(t), ok)
}

func TestDuplicateNamePanics(t *testing.T) {
	r := newRegistry(t)
	ops.Register(r, valid())
	assertPanics(t, "duplicate operation", func() { ops.Register(r, valid()) })
}

func TestWriteOperationsMayBeDraftOrHiddenFromAI(t *testing.T) {
	r := newRegistry(t)
	for name, mode := range map[string]ops.AIMode{"draft_write": ops.AIDraft, "hidden_write": ops.AINone} {
		op := valid()
		op.Name, op.Kind, op.AI = name, ops.Write, mode
		if mode == ops.AIDraft {
			op.RiskTier = ops.TierStandard
		}
		ops.Register(r, op)
	}
}

func TestOperationsClosedToAIAreNotTools(t *testing.T) {
	r := newRegistry(t)
	op := valid()
	op.Name, op.Kind, op.AI = "redeem_voucher", ops.Write, ops.AINone
	ops.Register(r, op)

	caller := ops.Caller{Permissions: map[ops.Permission]ops.Grant{"thing.view": {}}}
	if tools := r.Tools(caller); len(tools) != 0 {
		t.Fatalf("tools = %v, want none", tools)
	}
	if _, err := r.CallTool(context.Background(), caller, "redeem_voucher", nil); !errors.Is(err, ops.ErrUnknownOperation) {
		t.Fatalf("CallTool err = %v, want ErrUnknownOperation", err)
	}
	if _, err := r.CallTool(context.Background(), caller, "no_such_tool", nil); !errors.Is(err, ops.ErrUnknownOperation) {
		t.Fatalf("CallTool unknown err = %v, want ErrUnknownOperation", err)
	}
}

func TestReadToolsExcludeWritesAndDrafts(t *testing.T) {
	r := newRegistry(t)
	read := valid()
	read.Name = "read_thing"
	ops.Register(r, read)
	draft := valid()
	draft.Name, draft.Kind, draft.AI, draft.RiskTier = "draft_thing", ops.Write, ops.AIDraft, ops.TierStandard
	ops.Register(r, draft)
	control := valid()
	control.Name, control.Kind, control.AI = "create_draft", ops.Write, ops.AIManageDraft
	ops.Register(r, control)

	caller := ops.Caller{Permissions: map[ops.Permission]ops.Grant{"thing.view": {}}}
	tools := r.ReadTools(caller)
	if len(tools) != 1 || tools[0].Name != "read_thing" {
		t.Fatalf("ReadTools = %v, want only read_thing", tools)
	}
	for _, name := range []string{"draft_thing", "create_draft", "no_such_tool"} {
		if _, err := r.CallReadTool(context.Background(), caller, name, nil); !errors.Is(err, ops.ErrUnknownOperation) {
			t.Fatalf("CallReadTool(%q) err = %v, want ErrUnknownOperation", name, err)
		}
	}
}

func TestReadToolsIncludeEveryDirectRead(t *testing.T) {
	r := newRegistry(t)
	names := []string{"read_thing", "list_drafts", "get_draft", "get_redemption", "get_rotation"}
	for _, name := range names {
		op := valid()
		op.Name = name
		ops.Register(r, op)
	}
	caller := ops.Caller{Permissions: map[ops.Permission]ops.Grant{"thing.view": {}}}
	tools := r.ReadTools(caller)
	if len(tools) != len(names) {
		t.Fatalf("ReadTools = %v, want %d reads", tools, len(names))
	}
	got := map[string]bool{}
	for _, tool := range tools {
		got[tool.Name] = true
	}
	for _, name := range names {
		if !got[name] {
			t.Fatalf("ReadTools missing %s: %v", name, tools)
		}
	}
}

func TestPermissionsListsDeclaredPermissions(t *testing.T) {
	r := newRegistry(t)
	for _, d := range []struct{ name, perm string }{{"b_op", "b.view"}, {"a_op", "a.view"}, {"a_op2", "a.view"}} {
		op := valid()
		op.Name, op.Permission = d.name, ops.Permission(d.perm)
		ops.Register(r, op)
	}
	got := r.Permissions()
	if len(got) != 2 || got[0] != "a.view" || got[1] != "b.view" {
		t.Fatalf("Permissions() = %v, want [a.view b.view]", got)
	}
}

func assertPanics(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if r == nil {
			t.Fatalf("did not panic, want %q", want)
		}
		if msg, _ := r.(string); !strings.Contains(msg, want) {
			t.Fatalf("panic = %v, want it to contain %q", r, want)
		}
	}()
	f()
}

func TestDraftControlModeIsReserved(t *testing.T) {
	op := valid()
	op.AI = ops.AIManageDraft
	assertPanics(t, "draft control mode is reserved", func() { ops.Register(newRegistry(t), op) })
	op.Name = "create_draft"
	assertPanics(t, "draft control mode is reserved", func() { ops.Register(newRegistry(t), op) })
	op.Kind = ops.Write
	ops.Register(newRegistry(t), op)
}

func TestDraftToolSchemaAndValidation(t *testing.T) {
	r := newRegistry(t)
	ops.Register(r, ops.Operation[struct {
		Name string `json:"name" minLength:"1"`
	}, out]{Name: "new_thing", Summary: "创建", Kind: ops.Write, Permission: "thing.edit", AI: ops.AIDraft, RiskTier: ops.TierStandard, Handle: func(context.Context, ops.Env, *struct {
		Name string `json:"name" minLength:"1"`
	}) (*out, error) {
		t.Fatal("business handler called by AI")
		return nil, nil
	}})
	c := ops.Caller{Permissions: map[ops.Permission]ops.Grant{"thing.edit": {}}}
	tools := r.Tools(c)
	if len(tools) != 1 || !tools[0].Draft || !strings.Contains(tools[0].Description, "只创建草稿") {
		t.Fatal(tools)
	}
	props := tools[0].Parameters["properties"].(map[string]any)
	for _, key := range []string{"name", "summary", "utterance"} {
		if props[key] == nil {
			t.Fatal(key, props)
		}
	}
	// 无数据库也必须先返回 schema 错误，不能进入事务。
	_, err := r.CallTool(context.Background(), c, "new_thing", []byte(`{"summary":"草稿"}`))
	if ops.StatusOf(err) != 422 || !strings.Contains(err.Error(), "name") {
		t.Fatal(err)
	}
	_, err = r.CallTool(context.Background(), c, "new_thing", []byte(`{"name":"a","utterance":3}`))
	if ops.StatusOf(err) != 422 || !strings.Contains(err.Error(), "utterance must be a string") {
		t.Fatal(err)
	}
}

// 单张起草的 schema 错误同样给读得懂的中文：字段名和改法，不带出错的值（Go 的 map 格式，#564）。
func TestDraftToolSchemaErrorsAreReadable(t *testing.T) {
	r := newRegistry(t)
	type in struct {
		Name string `json:"name" minLength:"1"`
		Qty  int    `json:"qty,omitempty"`
	}
	ops.Register(r, ops.Operation[in, out]{Name: "new_thing", Summary: "创建", Kind: ops.Write, Permission: "thing.edit", AI: ops.AIDraft, RiskTier: ops.TierStandard, Handle: func(context.Context, ops.Env, *in) (*out, error) {
		t.Fatal("business handler called by AI")
		return nil, nil
	}})
	c := ops.Caller{Permissions: map[ops.Permission]ops.Grant{"thing.edit": {}}}
	for _, tc := range []struct{ args, want string }{
		{`{"name":"a","nickname":"x"}`, "多了字段 nickname，这个操作的参数里没有它，去掉它；可用字段：name、qty"},
		{`{"summary":"草稿"}`, "缺少字段 name"},
		{`{"name":"a","qty":"三"}`, "字段 qty 的类型不对，应为整数"},
	} {
		_, err := r.CallTool(context.Background(), c, "new_thing", []byte(tc.args))
		if ops.StatusOf(err) != 422 || err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "map[") {
			t.Fatalf("%s: %v", tc.args, err)
		}
	}
	// 无参数操作传了多余字段时，提示直接传 {}。
	type emptyIn struct{}
	ops.Register(r, ops.Operation[emptyIn, out]{Name: "empty_thing", Summary: "空参", Kind: ops.Read, Permission: "thing.edit", AI: ops.AIDirect, Handle: func(context.Context, ops.Env, *emptyIn) (*out, error) { return &out{}, nil }})
	_, err := r.CallTool(context.Background(), c, "empty_thing", []byte(`{"foo":1}`))
	if ops.StatusOf(err) != 422 || err == nil || !strings.Contains(err.Error(), "这个操作不需要参数，传 {} 即可") {
		t.Fatalf("empty_thing: %v", err)
	}
}

// 校验失败时，返回文字和日志都不带参数里的值（手机号等）。
func TestDraftToolSchemaErrorsDoNotLeakValues(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)
	r := newRegistry(t)
	type in struct {
		Name string `json:"name" minLength:"1"`
	}
	ops.Register(r, ops.Operation[in, out]{Name: "new_thing", Summary: "创建", Kind: ops.Write, Permission: "thing.edit", AI: ops.AIDraft, RiskTier: ops.TierStandard, Handle: func(context.Context, ops.Env, *in) (*out, error) {
		return nil, nil
	}})
	c := ops.Caller{Permissions: map[ops.Permission]ops.Grant{"thing.edit": {}}}
	_, err := r.CallTool(context.Background(), c, "new_thing", []byte(`{"name":"a","phone":"13812345678"}`))
	if err == nil || strings.Contains(err.Error(), "13812345678") {
		t.Fatalf("error leaks the value: %v", err)
	}
	if !strings.Contains(logs.String(), "operation arguments rejected by schema") || strings.Contains(logs.String(), "13812345678") {
		t.Fatalf("log: %s", logs.String())
	}
}

func TestChatToolsExcludeNonChatOperations(t *testing.T) {
	r := newRegistry(t)
	for _, spec := range []struct {
		name string
		kind ops.Kind
		ai   ops.AIMode
	}{
		{"read_thing", ops.Read, ops.AIDirect},
		{"draft_thing", ops.Write, ops.AIDraft},
		{"hidden_thing", ops.Write, ops.AINone},
		{"create_draft", ops.Write, ops.AIManageDraft},
		{"update_draft_params", ops.Write, ops.AIManageDraft},
		{"reject_draft", ops.Write, ops.AIManageDraft},
		{"confirm_draft", ops.Write, ops.AINone},
	} {
		op := valid()
		op.Name, op.Kind, op.AI = spec.name, spec.kind, spec.ai
		if spec.ai == ops.AIDraft {
			op.RiskTier = ops.TierStandard
		}
		ops.Register(r, op)
	}
	caller := ops.Caller{Permissions: map[ops.Permission]ops.Grant{"thing.view": {}}}
	got := map[string]bool{}
	for _, tool := range r.ChatTools(caller) {
		got[tool.Name] = true
	}
	want := map[string]bool{"read_thing": true, "draft_thing": true, "update_draft_params": true}
	if len(got) != len(want) {
		t.Fatalf("ChatTools = %v, want %v", got, want)
	}
	for name := range want {
		if !got[name] {
			t.Fatalf("ChatTools missing %s: %v", name, got)
		}
	}
	for _, name := range []string{"hidden_thing", "create_draft", "reject_draft", "confirm_draft", "no_such_tool"} {
		if _, err := r.CallChatTool(context.Background(), caller, name, nil); !errors.Is(err, ops.ErrUnknownOperation) {
			t.Fatalf("CallChatTool(%q) err = %v, want ErrUnknownOperation", name, err)
		}
	}
	without := ops.Caller{Permissions: map[ops.Permission]ops.Grant{}}
	for _, tool := range r.ChatTools(without) {
		if tool.Name == "draft_thing" {
			t.Fatal("draft tool offered without permission")
		}
	}
	if _, err := r.CallChatTool(context.Background(), without, "draft_thing", nil); !errors.Is(err, ops.ErrUnknownOperation) {
		t.Fatalf("unpermitted draft err = %v, want ErrUnknownOperation", err)
	}
}

func TestPermissionsIncludesAlsoRequires(t *testing.T) {
	r := newRegistry(t)
	op := valid()
	op.Name, op.Permission, op.AlsoRequires = "multi_permission", "a.view", []ops.Permission{"b.edit"}
	ops.Register(r, op)
	got := r.Permissions()
	if len(got) != 2 || got[0] != "a.view" || got[1] != "b.edit" {
		t.Fatalf("Permissions() = %v, want [a.view b.edit]", got)
	}
}

// 只有填槽位的起草工具（fill_ 开头的 AIManageDraft）能声明代替别的操作（#615）。
func TestOnlyFillToolsReplaceOperations(t *testing.T) {
	op := valid()
	op.Kind = ops.Write
	op.AI, op.RiskTier = ops.AIDraft, ops.TierStandard
	op.Replaces = []string{"open_thing"}
	assertPanics(t, "only fill tools can replace other operations", func() { ops.Register(newRegistry(t), op) })
	op.Name = "fill_thing"
	assertPanics(t, "only fill tools can replace other operations", func() { ops.Register(newRegistry(t), op) })
	// 管草稿的工具（AIManageDraft）不是 fill_ 开头的也不行。
	op.Name = "update_draft_params"
	op.AI, op.RiskTier = ops.AIManageDraft, ""
	assertPanics(t, "only fill tools can replace other operations", func() { ops.Register(newRegistry(t), op) })
	op.Name = "fill_thing"
	ops.Register(newRegistry(t), op)
}

// 每个 AIDraft 操作必须显式声明恰好一种风险档（#734）：没声明、两种同时写、普通档写错值、非 AIDraft 声明普通档都注册失败。
func TestAIDraftRiskTierMustBeExplicit(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ops.Operation[in, out])
		want   string
	}{
		{"draft_without_tier", func(o *ops.Operation[in, out]) { o.Kind, o.AI = ops.Write, ops.AIDraft }, "every AIDraft operation must declare a risk tier"},
		{"unknown_tier", func(o *ops.Operation[in, out]) { o.Kind, o.AI, o.RiskTier = ops.Write, ops.AIDraft, "gold" }, "unknown risk tier"},
		{"standard_and_high", func(o *ops.Operation[in, out]) {
			o.Kind, o.AI, o.HighRisk, o.RiskTier = ops.Write, ops.AIDraft, true, ops.TierStandard
			o.Preview = func(context.Context, ops.Env, *in) (any, error) { return nil, nil }
		}, "exactly one risk tier"},
		{"standard_and_low", func(o *ops.Operation[in, out]) {
			o.Kind, o.AI, o.RiskTier = ops.Write, ops.AIDraft, ops.TierStandard
			o.LowRisk = completeLowRisk()
		}, "exactly one risk tier"},
		{"standard_on_non_draft", func(o *ops.Operation[in, out]) { o.RiskTier = ops.TierStandard }, "risk tier is only allowed on AIDraft operations"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op := valid()
			tc.mutate(&op)
			assertPanics(t, tc.want, func() { ops.Register(newRegistry(t), op) })
		})
	}
	// 三个合法档位各自能注册。
	for _, mutate := range map[string]func(*ops.Operation[in, out]){
		"standard": func(o *ops.Operation[in, out]) { o.Kind, o.AI, o.RiskTier = ops.Write, ops.AIDraft, ops.TierStandard },
		"high": func(o *ops.Operation[in, out]) {
			o.Kind, o.AI, o.HighRisk = ops.Write, ops.AIDraft, true
			o.Preview = func(context.Context, ops.Env, *in) (any, error) { return nil, nil }
		},
		"low": func(o *ops.Operation[in, out]) { o.Kind, o.AI = ops.Write, ops.AIDraft; o.LowRisk = completeLowRisk() },
	} {
		op := valid()
		mutate(&op)
		ops.Register(newRegistry(t), op)
	}
}

// 可暴露规则只有一份：AIManageDraft 的 create_draft/reject_draft 不在 Tools()，也不被 CallTool 执行；通用 Tools 里的每个工具都能被 CallTool 调用
// 或被权限明确拒绝；ChatTools 里的起草类落入 CallChatTool 的允许范围（排除只给员工对话的 fill/update/compose 在 Tools 里不出现）。
func TestToolsAndChatToolsShareOneExposureRule(t *testing.T) {
	r := newRegistry(t)
	ops.Register(r, ops.Operation[in, out]{Name: "read_thing", Summary: "读", Kind: ops.Read, Permission: "thing.view", AI: ops.AIDirect, Handle: handle})
	ops.Register(r, ops.Operation[in, out]{Name: "draft_thing", Summary: "起草", Kind: ops.Write, Permission: "thing.edit", AI: ops.AIDraft, RiskTier: ops.TierStandard, Handle: handle})
	ops.Register(r, ops.Operation[in, out]{Name: "hidden_thing", Summary: "隐藏", Kind: ops.Write, Permission: "thing.edit", AI: ops.AINone, Handle: handle})
	ops.Register(r, ops.Operation[in, out]{Name: "create_draft", Summary: "建草稿", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AIManageDraft, Handle: handle})
	ops.Register(r, ops.Operation[in, out]{Name: "reject_draft", Summary: "拒绝草稿", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AIManageDraft, Handle: handle})
	ops.Register(r, ops.Operation[in, out]{Name: "update_draft_params", Summary: "改草稿", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AIManageDraft, Handle: handle})
	ops.Register(r, ops.Operation[in, out]{Name: "fill_order", Summary: "填槽位", Kind: ops.Write, Permission: "thing.edit", AI: ops.AIManageDraft, Replaces: []string{"draft_thing"}, Handle: handle})
	ops.Register(r, ops.Operation[in, out]{Name: "compose_draft", Summary: "一组草稿", Kind: ops.Write, Permission: "thing.edit", AI: ops.AIManageDraft, Handle: handle})
	caller := ops.Caller{StaffID: uuid.New(), Permissions: map[ops.Permission]ops.Grant{"thing.view": {}, "thing.edit": {}, ops.LoggedIn: {}}}
	// 通用工具名单：只有读和普通起草；AIManageDraft 一个都不进。
	got := map[string]bool{}
	for _, tool := range r.Tools(caller) {
		got[tool.Name] = true
	}
	if !got["read_thing"] || !got["draft_thing"] || got["create_draft"] || got["reject_draft"] || got["update_draft_params"] || got["fill_order"] || got["hidden_thing"] {
		t.Fatalf("Tools = %v", got)
	}
	// 通用工具名单排除了 AIManageDraft 管理草稿/填槽位工具；工具清单外的它们不能经通用 Tools() 暴露，只能走员工对话的 ChatTools/CallChatTool。
	for _, name := range []string{"create_draft", "reject_draft", "update_draft_params", "fill_order"} {
		if got[name] {
			t.Fatalf("Tools unexpectedly exposes manage-draft tool %s", name)
		}
	}
	for _, name := range []string{"hidden_thing", "create_draft", "reject_draft", "update_draft_params", "fill_order", "compose_draft"} {
		if _, err := r.CallTool(context.Background(), caller, name, []byte(`{}`)); !errors.Is(err, ops.ErrUnknownOperation) {
			t.Fatalf("CallTool(%s) err = %v, want ErrUnknownOperation (not general-exposure)", name, err)
		}
	}
	if got := map[string]bool{}; len(r.Tools(caller)) != 2 || got["compose_draft"] {
		for _, tool := range r.Tools(caller) {
			got[tool.Name] = true
		}
		if got["compose_draft"] {
			t.Fatalf("Tools unexpectedly exposes compose_draft to general callers")
		}
	}
	// 员工收件箱运行专用入口（CallEmployeeRunTool）只比通用入口多 compose_draft；hidden/AINone 和 create_draft 仍拒绝。
	// 不带数据库时 compose_draft 会进入执行阶段（不是 ErrUnknownOperation），因此这里仅断言形状：不认识的仍 unknown。
	for _, name := range []string{"hidden_thing", "create_draft", "reject_draft"} {
		if _, err := r.CallEmployeeRunTool(context.Background(), caller, name, []byte(`{}`)); !errors.Is(err, ops.ErrUnknownOperation) {
			t.Fatalf("CallEmployeeRunTool(%s) err = %v, want ErrUnknownOperation", name, err)
		}
	}
	// 遍历 Tools()：每个工具走它预期的入口必须能进到执行阶段，不能是未知工具。
	for _, tool := range r.Tools(caller) {
		var err error
		if tool.Draft {
			_, err = r.CallTool(context.Background(), caller, tool.Name, []byte(`{}`))
		} else {
			_, err = r.CallReadTool(context.Background(), caller, tool.Name, []byte(`{}`))
		}
		if errors.Is(err, ops.ErrUnknownOperation) {
			t.Fatalf("Tools listed %s but its expected entry rejected it", tool.Name)
		}
	}
	// 遍历 ChatTools()：对话工具经 CallChatTool 都必须被接受或进入参数/业务阶段，不能是未知工具。
	for _, tool := range r.ChatTools(caller) {
		if _, err := r.CallChatTool(context.Background(), caller, tool.Name, []byte(`{}`)); errors.Is(err, ops.ErrUnknownOperation) {
			t.Fatalf("ChatTools listed %s but CallChatTool rejected it as unknown", tool.Name)
		}
	}
	if _, err := r.CallTool(context.Background(), caller, "read_thing", []byte(`{}`)); err != nil && !errors.Is(err, ops.ErrDraftRequired) {
		// 无数据库时读会失败；只要不是 UnknownOperation 即说明放行到 true 执行阶段。
		if errors.Is(err, ops.ErrUnknownOperation) {
			t.Fatalf("CallTool(read_thing) unexpectedly unknown: %v", err)
		}
	}
	// 对话工具名单（有权限时）：read + draft 被 fill_order 替代不出现；fill_order、update_draft_params 出现；create_draft/reject_draft 不出现。
	chat := map[string]bool{}
	for _, tool := range r.ChatTools(caller) {
		chat[tool.Name] = true
	}
	if !chat["read_thing"] || !chat["fill_order"] || !chat["update_draft_params"] || chat["create_draft"] || chat["reject_draft"] || chat["hidden_thing"] {
		t.Fatalf("ChatTools = %v", chat)
	}
	// 对话里的 create_draft/reject_draft 仍然被拒绝（既有 #615 保护不变）。
	// 对话里手写的 create_draft/reject_draft 仍然被拒绝（既有 #615 保护不变）。
	for _, name := range []string{"create_draft", "reject_draft"} {
		if _, err := r.CallChatTool(context.Background(), caller, name, nil); !errors.Is(err, ops.ErrUnknownOperation) {
			t.Fatalf("CallChatTool(%s) err = %v, want ErrUnknownOperation", name, err)
		}
	}
}
