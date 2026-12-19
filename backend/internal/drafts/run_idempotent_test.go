package drafts_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// #727 复现/回归：员工对话一轮里起草提交后、回答提交前崩溃，重放同一事件（同一运行编号、同一操作、同一参数摘要）
// 不再新建第二张草稿，直接返回已有草稿（同 id/version/created_at）；不同运行编号、不同参数仍正常新建。
func TestDraftReplayByRunAndParamsIsIdempotent(t *testing.T) {
	s := optest.OpenShop(t)
	caller := s.MustCaller(s.Owner)
	run := uuid.New()
	createArgs := func(name string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"operation": "create_customer", "params": map[string]any{"name": name}, "summary": "新建顾客", "utterance": "帮我建顾客"})
		return raw
	}
	callCreate := func(ctx context.Context, raw json.RawMessage) map[string]any {
		t.Helper()
		out, err := s.Registry.CallDraftControl(ctx, caller, "create_draft", raw)
		if err != nil {
			t.Fatalf("create_draft: %v", err)
		}
		var body map[string]any
		if err := json.Unmarshal(out, &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	ctx := aidirect.WithRunID(context.Background(), run)
	before := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", "")
	first := callCreate(ctx, createArgs("重放客"))
	again := callCreate(ctx, createArgs("重放客"))
	if first["id"] != again["id"] || first["version"] != again["version"] || first["created_at"] != again["created_at"] {
		t.Fatalf("replay must return same draft: first=%v again=%v", first, again)
	}
	if got := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); got != before+1 {
		t.Fatalf("drafts = %d, want %d after replay", got, before+1)
	}
	// 同一运行但不同参数：不是重放，新建第二张。
	otherParams := callCreate(ctx, createArgs("另一客"))
	if otherParams["id"] == first["id"] || dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", "") != before+2 {
		t.Fatalf("different params same run must create a new draft: %v", otherParams)
	}
	// 不同运行编号、同操作同参数：新建第三张。
	otherRun := callCreate(aidirect.WithRunID(context.Background(), uuid.New()), createArgs("重放客"))
	if otherRun["id"] == first["id"] || otherRun["id"] == otherParams["id"] || dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", "") != before+3 {
		t.Fatalf("different run must create a new draft: %v", otherRun)
	}
	// 没有运行编号（HTTP/评测）：不按参数去重（HTTP 测试的 create_draft 每次新建是既有契约）。
	plain1 := callCreate(context.Background(), createArgs("重放客"))
	plain2 := callCreate(context.Background(), createArgs("重放客"))
	if plain1["id"] == plain2["id"] || dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", "") != before+5 {
		t.Fatalf("no run id must not dedupe: %v %v", plain1, plain2)
	}
}

// #727：compose_draft 同样按运行编号+操作+步骤参数摘要幂等；重放返回同一组草稿与步骤，不重复试跑/新建。
func TestComposeReplayByRunAndStepsIsIdempotent(t *testing.T) {
	s := optest.OpenShop(t)
	caller := s.MustCaller(s.Owner)
	run := uuid.New()
	raw, _ := json.Marshal(map[string]any{
		"steps": []any{
			map[string]any{"operation": "create_customer", "params": map[string]any{"name": "甲"}},
			map[string]any{"operation": "create_customer", "params": map[string]any{"name": "乙"}},
		},
		"summary": "建两位顾客",
	})
	callCompose := func(ctx context.Context) map[string]any {
		t.Helper()
		out, err := s.Registry.CallChatTool(ctx, caller, ops.ComposeDraft, raw)
		if err != nil {
			t.Fatalf("compose_draft: %v", err)
		}
		var body map[string]any
		if err := json.Unmarshal(out, &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	before := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", "")
	first := callCompose(aidirect.WithRunID(context.Background(), run))
	again := callCompose(aidirect.WithRunID(context.Background(), run))
	if first["id"] != again["id"] || first["version"] != again["version"] || !reflect.DeepEqual(first["steps"], again["steps"]) || first["summary"] != again["summary"] {
		t.Fatalf("compose replay mismatch: first=%v again=%v", first, again)
	}
	if got := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); got != before+1 {
		t.Fatalf("compose drafts = %d, want %d after replay", got, before+1)
	}
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_draft_steps", ""); n != 2 {
		t.Fatalf("steps = %d, want 2 after replay", n)
	}
	// 不同运行步骤：新建。
	otherRun := callCompose(aidirect.WithRunID(context.Background(), uuid.New()))
	if otherRun["id"] == first["id"] || dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", "") != before+2 {
		t.Fatalf("different run compose must create new: %v", otherRun)
	}
}

// #727 并发重放：同一运行同操作同参数同时到达两条调用（丢租约旧 worker 与新 worker 重叠），只会建一张草稿，两次得到同一张。
func TestDraftConcurrentReplayCreatesOne(t *testing.T) {
	s := optest.OpenShop(t)
	caller := s.MustCaller(s.Owner)
	raw, _ := json.Marshal(map[string]any{"operation": "create_customer", "params": map[string]any{"name": "并发客"}, "summary": "新建顾客", "utterance": "帮我建顾客"})
	ctx := aidirect.WithRunID(context.Background(), uuid.New())
	before := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", "")
	type outcome struct {
		body map[string]any
		err  error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			out, err := s.Registry.CallDraftControl(ctx, caller, "create_draft", raw)
			if err != nil {
				results <- outcome{err: err}
				return
			}
			var body map[string]any
			if err := json.Unmarshal(out, &body); err != nil {
				results <- outcome{err: err}
				return
			}
			results <- outcome{body: body}
		}()
	}
	close(start)
	var got []outcome
	for range 2 {
		got = append(got, <-results)
	}
	if got[0].err != nil || got[1].err != nil {
		t.Fatalf("concurrent replay errors: %v / %v", got[0].err, got[1].err)
	}
	if got[0].body["id"] != got[1].body["id"] {
		t.Fatalf("concurrent replay got different ids: %v / %v", got[0].body["id"], got[1].body["id"])
	}
	if n := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); n != before+1 {
		t.Fatalf("drafts after concurrent replay = %d, want %d", n, before+1)
	}
}
