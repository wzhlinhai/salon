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
			o.Kind, o.AI = ops.Write, ops.AIDraft
			o.LowRisk = completeLowRisk()
			o.LowRisk.Inverse = ""
		}, "low risk needs Inverse, Describe and Undo"},
		"low risk without undo": {func(o *ops.Operation[in, out]) {
			o.Kind, o.AI = ops.Write, ops.AIDraft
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
			o.AI = ops.AIDraft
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
	draft.Name, draft.Kind, draft.AI = "draft_thing", ops.Write, ops.AIDraft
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
	}, out]{Name: "new_thing", Summary: "创建", Kind: ops.Write, Permission: "thing.edit", AI: ops.AIDraft, Handle: func(context.Context, ops.Env, *struct {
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
	ops.Register(r, ops.Operation[in, out]{Name: "new_thing", Summary: "创建", Kind: ops.Write, Permission: "thing.edit", AI: ops.AIDraft, Handle: func(context.Context, ops.Env, *in) (*out, error) {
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
	ops.Register(r, ops.Operation[in, out]{Name: "new_thing", Summary: "创建", Kind: ops.Write, Permission: "thing.edit", AI: ops.AIDraft, Handle: func(context.Context, ops.Env, *in) (*out, error) {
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
	op.AI = ops.AIDraft
	op.Replaces = []string{"open_thing"}
	assertPanics(t, "only fill tools can replace other operations", func() { ops.Register(newRegistry(t), op) })
	op.Name = "fill_thing"
	assertPanics(t, "only fill tools can replace other operations", func() { ops.Register(newRegistry(t), op) })
	// 管草稿的工具（AIManageDraft）不是 fill_ 开头的也不行。
	op.Name = "update_draft_params"
	op.AI = ops.AIManageDraft
	assertPanics(t, "only fill tools can replace other operations", func() { ops.Register(newRegistry(t), op) })
	op.Name = "fill_thing"
	ops.Register(newRegistry(t), op)
}
