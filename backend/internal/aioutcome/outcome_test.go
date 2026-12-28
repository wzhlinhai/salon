package aioutcome_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/aioutcome"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

type fakeDirect struct {
	handles map[string]bool
	res     aidirect.Result
	err     error
	calls   []aidirect.Call
}

func (f *fakeDirect) Handles(name string) bool { return f.handles[name] }

func (f *fakeDirect) Execute(_ context.Context, _ ops.Caller, call aidirect.Call) (aidirect.Result, error) {
	f.calls = append(f.calls, call)
	return f.res, f.err
}

func TestResolveTargetTable(t *testing.T) {
	actionID := uuid.New()
	draftID := uuid.New()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, settings.Location)

	cases := []struct {
		name           string
		target         aioutcome.Target
		staffWords     []string
		direct         aioutcome.DirectExecutor
		wantKind       aioutcome.Kind
		wantDirectCall bool
		wantDraftCall  bool
		wantUtterance  string
		wantNoteSubstr string
		wantStatusJSON string
		wantErr        bool
	}{
		{
			name:       "低风险直办成功",
			target:     aioutcome.Target{Operation: "rest_staff", Params: json.RawMessage(`{"minutes":20}`), Summary: "小王休息20分钟", Utterance: "小王休息20分钟"},
			staffWords: []string{"小王休息20分钟"},
			direct: &fakeDirect{
				handles: map[string]bool{"rest_staff": true},
				res: aidirect.Result{
					Executed: true,
					Result:   json.RawMessage(`{"executed":true}`),
					Action:   &aidirect.ActionView{ID: actionID, Operation: "rest_staff", Summary: "已改：小王休息20分钟", Undoable: true},
				},
			},
			wantKind:       aioutcome.KindExecuted,
			wantDirectCall: true,
			wantDraftCall:  false,
			wantStatusJSON: `"status":"direct"`,
		},
		{
			name:       "直办失败退回起草并保留员工原话",
			target:     aioutcome.Target{Operation: "rest_staff", Params: json.RawMessage(`{"minutes":20}`), Summary: "小王休息20分钟", Utterance: "小王要不要休息20分钟"},
			staffWords: []string{"小王要不要休息20分钟"},
			direct: &fakeDirect{
				handles: map[string]bool{"rest_staff": true},
				res:     aidirect.Result{Executed: false, Note: "不能直接办，已改为起草：这是在问话"},
			},
			wantKind:       aioutcome.KindDrafted,
			wantDirectCall: true,
			wantDraftCall:  true,
			wantUtterance:  "小王要不要休息20分钟",
			wantNoteSubstr: "这是在问话",
			wantStatusJSON: `"status":"drafted"`,
		},
		{
			name:           "高风险或非直办操作只起草不调直办",
			target:         aioutcome.Target{Operation: "open_order", Params: json.RawMessage(`{}`), Summary: "开单：王姐", Utterance: "给王姐开单"},
			staffWords:     []string{"给王姐开单"},
			direct:         &fakeDirect{handles: map[string]bool{"rest_staff": true}},
			wantKind:       aioutcome.KindDrafted,
			wantDirectCall: false,
			wantDraftCall:  true,
			wantUtterance:  "给王姐开单",
			wantStatusJSON: `"status":"drafted"`,
		},
		{
			name:           "无直办执行器时直接起草",
			target:         aioutcome.Target{Operation: "rest_staff", Params: json.RawMessage(`{"minutes":20}`), Summary: "小王休息20分钟", Utterance: "小王休息20分钟"},
			staffWords:     []string{"小王休息20分钟"},
			direct:         nil,
			wantKind:       aioutcome.KindDrafted,
			wantDirectCall: false,
			wantDraftCall:  true,
			wantUtterance:  "小王休息20分钟",
			wantStatusJSON: `"status":"drafted"`,
		},
		{
			name:       "门店关闭直办开关退回起草",
			target:     aioutcome.Target{Operation: "rest_staff", Params: json.RawMessage(`{"minutes":20}`), Summary: "小王休息20分钟", Utterance: "小王休息20分钟"},
			staffWords: []string{"小王休息20分钟"},
			direct: &fakeDirect{
				handles: map[string]bool{"rest_staff": true},
				res:     aidirect.Result{Executed: false, Note: "店里把这项操作设成了需要人确认，已改为起草"},
			},
			wantKind:       aioutcome.KindDrafted,
			wantDirectCall: true,
			wantDraftCall:  true,
			wantUtterance:  "小王休息20分钟",
			wantNoteSubstr: "需要人确认",
			wantStatusJSON: `"status":"drafted"`,
		},
		{
			name:   "直办返回业务规则错误时透传",
			target: aioutcome.Target{Operation: "rest_staff", Params: json.RawMessage(`{"minutes":20}`)},
			direct: &fakeDirect{
				handles: map[string]bool{"rest_staff": true},
				err:     errors.New("员工不在轮牌里"),
			},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var draftCalled bool
			var gotDraftTarget aioutcome.Target
			resolver := aioutcome.Resolver{
				Direct: tc.direct,
				CreateDraft: func(_ context.Context, _ ops.Caller, _ time.Time, target aioutcome.Target) (*drafts.Draft, error) {
					draftCalled = true
					gotDraftTarget = target
					return &drafts.Draft{ID: draftID, Operation: target.Operation, Summary: target.Summary}, nil
				},
			}
			got, err := resolver.ResolveTarget(context.Background(), ops.Caller{}, now, tc.target, tc.staffWords)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Kind != tc.wantKind {
				t.Fatalf("kind = %q, want %q", got.Kind, tc.wantKind)
			}
			if fd, ok := tc.direct.(*fakeDirect); ok {
				if (len(fd.calls) > 0) != tc.wantDirectCall {
					t.Fatalf("direct called = %v, want %v", len(fd.calls) > 0, tc.wantDirectCall)
				}
			}
			if draftCalled != tc.wantDraftCall {
				t.Fatalf("draft called = %v, want %v", draftCalled, tc.wantDraftCall)
			}
			if tc.wantDraftCall && gotDraftTarget.Utterance != tc.wantUtterance {
				t.Fatalf("draft utterance = %q, want %q", gotDraftTarget.Utterance, tc.wantUtterance)
			}
			if tc.wantNoteSubstr != "" && !strings.Contains(got.Note, tc.wantNoteSubstr) {
				t.Fatalf("note = %q, want substring %q", got.Note, tc.wantNoteSubstr)
			}
			if tc.wantStatusJSON != "" && !strings.Contains(string(got.Result), tc.wantStatusJSON) {
				t.Fatalf("result = %s, want substring %s", got.Result, tc.wantStatusJSON)
			}
			if tc.wantKind == aioutcome.KindExecuted && (got.Action == nil || got.Action.ID != actionID) {
				t.Fatalf("executed outcome missing action: %+v", got.Action)
			}
			if tc.wantKind == aioutcome.KindDrafted && (got.Draft == nil || got.Draft.ID != draftID) {
				t.Fatalf("drafted outcome missing draft: %+v", got.Draft)
			}
		})
	}
}

func TestResolveTargetStoreSwitchOffWithRealExecutor(t *testing.T) {
	// 用真实的 aidirect.Executor + DefaultRules 验证不在直办名单里的操作（AIDirect 返回 false）直接退回起草。
	reg := ops.NewRegistry(nil, nil, time.Now)
	rules := settings.DefaultRules()
	exec := &aidirect.Executor{Registry: reg, Rules: rules}
	if rules.AIDirect("open_order") {
		t.Fatal("default rules unexpectedly enabled ai_direct for open_order")
	}
	res, err := exec.Execute(context.Background(), ops.Caller{}, aidirect.Call{
		Name:       "open_order",
		Arguments:  json.RawMessage(`{}`),
		StaffWords: []string{"给王姐开单"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Executed || !strings.Contains(res.Note, "需要人确认") {
		t.Fatalf("expected fallback note when switch off, got %+v", res)
	}
}

func TestResolveDirectFallback(t *testing.T) {
	draftID := uuid.New()
	direct := &fakeDirect{
		handles: map[string]bool{"rest_staff": true},
		res:     aidirect.Result{Executed: false, Note: "不能直接办，已改为起草：这是在问话"},
	}
	resolver := aioutcome.Resolver{
		Direct: direct,
		FallbackCall: func(_ context.Context, _ ops.Caller, name string, _ json.RawMessage) (json.RawMessage, error) {
			return json.Marshal(drafts.Draft{ID: draftID, Operation: name})
		},
	}
	got, err := resolver.ResolveDirect(context.Background(), ops.Caller{}, "rest_staff", json.RawMessage(`{"minutes":20}`), []string{"小王要不要休息"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Kind != aioutcome.KindDrafted || got.Draft == nil || got.Draft.ID != draftID {
		t.Fatalf("got = %+v", got)
	}
	if !strings.Contains(string(got.Result), `"note":"不能直接办，已改为起草：这是在问话"`) {
		t.Fatalf("result missing note: %s", got.Result)
	}
}

func TestDecodeFillResultTable(t *testing.T) {
	draftID := uuid.New()
	draftJSON, _ := json.Marshal(drafts.Draft{ID: draftID, Operation: "open_order"})

	t.Run("缺项", func(t *testing.T) {
		raw := json.RawMessage(`{"status":"missing","fields":["customer","items"],"ask":"哪位顾客、做什么项目？"}`)
		got, ok := aioutcome.DecodeFillResult(raw, "c1")
		if !ok || got.Kind != aioutcome.KindMissing || len(got.Fields) != 2 || got.Ask != "哪位顾客、做什么项目？" {
			t.Fatalf("got = %+v, ok = %v", got, ok)
		}
	})

	t.Run("要点选", func(t *testing.T) {
		raw := json.RawMessage(`{"status":"choose","fields":["customer"],"note":"请点选","choices":{"op":"fill_order","fields":[{"path":"customer","text":"王姐","candidates":[{"id":"1","label":"王姐"}]}],"payload":{"customer":{"text":"王姐"}}}}`)
		got, ok := aioutcome.DecodeFillResult(raw, "call_42")
		if !ok || got.Kind != aioutcome.KindChoose {
			t.Fatalf("got = %+v, ok = %v", got, ok)
		}
		if strings.Contains(string(got.Result), `"choices"`) {
			t.Fatalf("model result must strip choices: %s", got.Result)
		}
		if got.Choices == nil || got.Choices.ToolCallID != "call_42" || len(got.Choices.Payload) == 0 {
			t.Fatalf("stored card = %+v", got.Choices)
		}
		if got.Card == nil || got.Card.ToolCallID != "call_42" {
			t.Fatalf("public card = %+v", got.Card)
		}
	})

	t.Run("冲突", func(t *testing.T) {
		raw := json.RawMessage(`{"status":"conflict","fields":["starts_at","staff"],"detail":"阿峰 15:00 已有预约","ask":"阿峰 15:00 已有预约，换个时间还是换人？"}`)
		got, ok := aioutcome.DecodeFillResult(raw, "c3")
		if !ok || got.Kind != aioutcome.KindConflict || got.Detail != "阿峰 15:00 已有预约" || len(got.Fields) != 2 {
			t.Fatalf("got = %+v, ok = %v", got, ok)
		}
	})

	t.Run("已起草", func(t *testing.T) {
		raw := json.RawMessage(`{"status":"drafted","draft":` + string(draftJSON) + `}`)
		got, ok := aioutcome.DecodeFillResult(raw, "c4")
		if !ok || got.Kind != aioutcome.KindDrafted || got.Draft == nil || got.Draft.ID != draftID {
			t.Fatalf("got = %+v, ok = %v", got, ok)
		}
	})

	t.Run("待直办目标", func(t *testing.T) {
		raw := json.RawMessage(`{"status":"direct","direct_target":{"operation":"rest_staff","params":{"minutes":20},"summary":"小王休息","utterance":"小王休息20分钟"}}`)
		got, ok := aioutcome.DecodeFillResult(raw, "c5")
		if !ok || got.Kind != aioutcome.KindDirect || got.Target.Operation != "rest_staff" || got.Target.Utterance != "小王休息20分钟" {
			t.Fatalf("got = %+v, ok = %v", got, ok)
		}
	})
}

func TestChatDirectContextFlag(t *testing.T) {
	if aioutcome.IsChatDirect(context.Background()) {
		t.Fatal("default context must not allow chat direct")
	}
	if !aioutcome.IsChatDirect(aioutcome.WithChatDirect(context.Background())) {
		t.Fatal("WithChatDirect context must allow chat direct")
	}
}

func TestExtractDraft(t *testing.T) {
	id := uuid.New()
	top, _ := json.Marshal(drafts.Draft{ID: id, Operation: "open_order"})
	if d, ok := aioutcome.ExtractDraft(top); !ok || d.ID != id {
		t.Fatalf("top-level ExtractDraft = %+v, %v", d, ok)
	}
	wrapped := json.RawMessage(`{"status":"drafted","draft":` + string(top) + `}`)
	if d, ok := aioutcome.ExtractDraft(wrapped); !ok || d.ID != id {
		t.Fatalf("wrapped ExtractDraft = %+v, %v", d, ok)
	}
	if _, ok := aioutcome.ExtractDraft(json.RawMessage(`{"status":"missing"}`)); ok {
		t.Fatal("missing status must not extract a draft")
	}
}
