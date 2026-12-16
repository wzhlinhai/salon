package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func chatWithUsageBody(t *testing.T, body string) ai.Message {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "k", Model: "deepseek-flash"})
	message, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return message
}

func completion(usage string) string {
	if usage != "" {
		usage = `,"usage":` + usage
	}
	return `{"id":"c","object":"chat.completion","created":1,"model":"deepseek-flash","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"好"}}]` + usage + `}`
}

func tokens(t *testing.T, usage *ai.Usage) [3]int64 {
	t.Helper()
	if usage == nil || usage.InputTokens == nil || usage.CachedInputTokens == nil || usage.OutputTokens == nil {
		t.Fatalf("usage = %+v", usage)
	}
	return [3]int64{*usage.InputTokens, *usage.CachedInputTokens, *usage.OutputTokens}
}

func TestOpenAIUsageCachedTokensDetails(t *testing.T) {
	message := chatWithUsageBody(t, completion(`{"prompt_tokens":120,"completion_tokens":30,"total_tokens":150,"prompt_tokens_details":{"cached_tokens":100}}`))
	if got := tokens(t, message.Usage); got != [3]int64{120, 100, 30} {
		t.Fatalf("usage = %v", got)
	}
}

func TestOpenAIUsageDeepSeekCacheHitTokens(t *testing.T) {
	message := chatWithUsageBody(t, completion(`{"prompt_tokens":200,"completion_tokens":20,"total_tokens":220,"prompt_cache_hit_tokens":150,"prompt_cache_miss_tokens":50}`))
	if got := tokens(t, message.Usage); got != [3]int64{200, 150, 20} {
		t.Fatalf("usage = %v", got)
	}
	// 两种字段同时出现时以标准的 cached_tokens 为准。
	message = chatWithUsageBody(t, completion(`{"prompt_tokens":200,"completion_tokens":20,"prompt_cache_hit_tokens":150,"prompt_tokens_details":{"cached_tokens":10}}`))
	if got := tokens(t, message.Usage); got != [3]int64{200, 10, 20} {
		t.Fatalf("usage = %v", got)
	}
}

func TestOpenAIUsageMissingIsUnknownNotError(t *testing.T) {
	if message := chatWithUsageBody(t, completion("")); message.Usage != nil || message.Content != "好" {
		t.Fatalf("message = %+v", message)
	}
	message := chatWithUsageBody(t, completion(`{"prompt_tokens":5,"completion_tokens":1}`))
	if message.Usage == nil || message.Usage.InputTokens == nil || message.Usage.CachedInputTokens != nil {
		t.Fatalf("a provider without cache fields must leave cached unknown, got %+v", message.Usage)
	}
}

func TestMessageUsageIsNeverPersistedOrSent(t *testing.T) {
	in, out := int64(10), int64(2)
	raw, err := json.Marshal(ai.Message{Role: ai.RoleAssistant, Content: "好", Usage: &ai.Usage{InputTokens: &in, OutputTokens: &out}})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["usage"]; ok || len(fields) != 2 {
		t.Fatalf("message JSON = %s", raw)
	}
}

func TestChatRecordedRecordsSuccessAndFailure(t *testing.T) {
	in := int64(7)
	var calls []ai.ModelCall
	record := func(_ context.Context, call ai.ModelCall) { calls = append(calls, call) }
	meta := ai.ModelCall{TenantID: uuid.New(), StoreID: uuid.New(), RunKind: ai.RunKindStore}
	good := &aitest.Model{Handler: func(context.Context, int, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{Role: ai.RoleAssistant, Content: "好", Usage: &ai.Usage{InputTokens: &in}}, nil
	}}
	if _, err := ai.ChatRecorded(context.Background(), good, nil, nil, meta, record); err != nil {
		t.Fatal(err)
	}
	bad := &aitest.Model{Handler: func(context.Context, int, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{}, &ai.ModelError{Status: 429}
	}}
	if _, err := ai.ChatRecorded(context.Background(), bad, nil, nil, meta, record); err == nil {
		t.Fatal("model error must still be returned")
	}
	if len(calls) != 2 || !calls[0].OK || calls[0].Usage == nil || *calls[0].Usage.InputTokens != 7 || calls[0].RunKind != ai.RunKindStore || calls[0].Model != ai.UnknownModelName {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[1].OK || calls[1].Error != "model_http_429" || calls[1].Usage != nil {
		t.Fatalf("failed call = %+v", calls[1])
	}
	if got := ai.CallErrorText(errors.New("顾客 13800000000 的消息")); got != "error" {
		t.Fatalf("error text must not carry the message, got %q", got)
	}
}

func TestChatRecordedBoundsStuckRecording(t *testing.T) {
	defer ai.SetRecordTimeout(50 * time.Millisecond)()
	stuck := func(ctx context.Context, _ ai.ModelCall) { <-ctx.Done() }
	model := &aitest.Model{Handler: func(context.Context, int, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{Role: ai.RoleAssistant, Content: "好"}, nil
	}}
	// 调用方的上下文已取消，记账仍只受自己的期限约束。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	var message ai.Message
	var err error
	go func() {
		message, err = ai.ChatRecorded(ctx, model, nil, nil, ai.ModelCall{}, stuck)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("ChatRecorded must return once the recording deadline passes")
	}
	if err != nil || message.Content != "好" {
		t.Fatalf("business result must be unchanged: %+v %v", message, err)
	}
}

type modelCallRow struct {
	Model, RunKind string
	OK             bool
	Error          *string
	Input, Output  *int64
	InboxID        *uuid.UUID
}

func modelCallRows(t *testing.T, s *optest.Shop) []modelCallRow {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	rows, err := tx.Query(context.Background(), `SELECT model, run_kind, ok, error, input_tokens, output_tokens, inbox_id FROM ai_model_calls ORDER BY called_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	var out []modelCallRow
	for rows.Next() {
		var r modelCallRow
		if err := rows.Scan(&r.Model, &r.RunKind, &r.OK, &r.Error, &r.Input, &r.Output, &r.InboxID); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	rows.Close()
	dbtest.Rollback(t, tx)
	return out
}

func TestChatWritesModelCallRows(t *testing.T) {
	s := optest.OpenShop(t)
	in, out := int64(40), int64(4)
	s.SetAIModel(&aitest.Model{Handler: func(context.Context, int, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{Role: ai.RoleAssistant, Content: "好", Usage: &ai.Usage{InputTokens: &in, OutputTokens: &out}}, nil
	}})
	if r := chatCall(t, s, s.Owner, []map[string]any{user("你好")}); r.Status != http.StatusOK {
		t.Fatalf("chat = %d %v", r.Status, r.Body)
	}
	rows := modelCallRows(t, s)
	if len(rows) != 1 || rows[0].RunKind != "chat" || !rows[0].OK || rows[0].Error != nil || rows[0].InboxID != nil ||
		rows[0].Input == nil || *rows[0].Input != 40 || *rows[0].Output != 4 {
		t.Fatalf("rows = %+v", rows)
	}

	s.SetAIModel(&aitest.Model{Handler: func(context.Context, int, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{}, errors.New("boom 13800000000")
	}})
	if _, err := askChat(t, s, s.Owner, nil, "你好"); err == nil {
		t.Fatal("failing model must fail the chat")
	}
	rows = modelCallRows(t, s)
	if len(rows) != 2 || rows[1].OK || rows[1].Error == nil || *rows[1].Error != "error" || rows[1].Input != nil || rows[1].RunKind != "chat" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestChatSurvivesRecordingFailure(t *testing.T) {
	s := optest.OpenShop(t)
	s.SetAIModel(&aitest.Model{Handler: func(context.Context, int, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{Role: ai.RoleAssistant, Content: "好"}, nil
	}})
	if _, err := s.Pool.Exec(context.Background(), `DROP TABLE ai_model_calls`); err != nil {
		t.Fatal(err)
	}
	if r := chatCall(t, s, s.Owner, []map[string]any{user("你好")}); r.Status != http.StatusOK {
		t.Fatalf("chat must succeed when the usage row cannot be written: %d %v", r.Status, r.Body)
	}
}
