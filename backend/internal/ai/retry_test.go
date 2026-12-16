package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// stepModel 按调用顺序给出预设的回答或错误，用完后返回错误。
type stepModel struct {
	steps []func() (ai.Message, error)
	calls [][]ai.Message
}

func (m *stepModel) Chat(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	m.calls = append(m.calls, append([]ai.Message(nil), messages...))
	if len(m.calls) > len(m.steps) {
		return ai.Message{}, errors.New("unexpected model call")
	}
	return m.steps[len(m.calls)-1]()
}

func reply(message ai.Message) func() (ai.Message, error) {
	return func() (ai.Message, error) { return message, nil }
}

func failWith(err error) func() (ai.Message, error) {
	return func() (ai.Message, error) { return ai.Message{}, err }
}

// repeat 返回 n 个同样的步骤。
func repeat(n int, step func() (ai.Message, error)) []func() (ai.Message, error) {
	steps := make([]func() (ai.Message, error), n)
	for i := range steps {
		steps[i] = step
	}
	return steps
}

// retryLoop 组一个不真等的循环：等待只记下时长。
func retryLoop(model ai.Model, record ai.CallRecorder, waits *[]time.Duration) *ai.Loop {
	return &ai.Loop{
		Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "s"}, Record: record,
		Sleep: func(_ context.Context, d time.Duration) error {
			*waits = append(*waits, d)
			return nil
		},
		Execute: func(context.Context, ai.ToolCall) (json.RawMessage, error) { return json.RawMessage(`"ok"`), nil },
	}
}

var question = []ai.Message{{Role: ai.RoleUser, Content: "问"}}

func TestLoopRetriesRateLimitAndRecordsEveryAttempt(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){
		failWith(&ai.ModelError{Status: 429}),
		reply(ai.Message{ToolCalls: []ai.ToolCall{{ID: "1", Name: "a", Arguments: "{}"}}}),
		reply(ai.Message{Content: "好了"}),
	}}
	var records []ai.ModelCall
	var waits []time.Duration
	loop := retryLoop(model, func(_ context.Context, call ai.ModelCall) { records = append(records, call) }, &waits)
	executed := 0
	loop.Execute = func(context.Context, ai.ToolCall) (json.RawMessage, error) {
		executed++
		return json.RawMessage(`"ok"`), nil
	}
	history, err := loop.Run(context.Background(), question)
	if err != nil {
		t.Fatal(err)
	}
	if executed != 1 || len(waits) != 1 || history[len(history)-1].Content != "好了" {
		t.Fatalf("executed = %d, waits = %v, history = %+v", executed, waits, history)
	}
	if len(records) != 3 || records[0].OK || records[0].Error != "model_http_429" || !records[1].OK || !records[2].OK {
		t.Fatalf("records = %+v, want the failed attempt and both successes", records)
	}
}

func TestLoopRetryWaitFollowsRetryAfterCappedAtThirtySeconds(t *testing.T) {
	for _, tc := range []struct{ retryAfter, want time.Duration }{
		{7 * time.Second, 7 * time.Second},
		{120 * time.Second, ai.MaxRetryAfter},
	} {
		model := &stepModel{steps: []func() (ai.Message, error){
			failWith(&ai.ModelError{Status: 429, RetryAfter: tc.retryAfter}), reply(ai.Message{Content: "好"}),
		}}
		var waits []time.Duration
		if _, err := retryLoop(model, nil, &waits).Run(context.Background(), question); err != nil {
			t.Fatal(err)
		}
		if len(waits) != 1 || waits[0] != tc.want {
			t.Fatalf("Retry-After %v: waits = %v, want [%v]", tc.retryAfter, waits, tc.want)
		}
	}
}

func TestLoopGivesUpAfterThreeRetriesWithBackoff(t *testing.T) {
	for range 20 {
		model := &stepModel{steps: repeat(5, failWith(&ai.ModelError{Status: 503}))}
		var records []ai.ModelCall
		var waits []time.Duration
		loop := retryLoop(model, func(_ context.Context, call ai.ModelCall) { records = append(records, call) }, &waits)
		_, err := loop.Run(context.Background(), question)
		var modelErr *ai.ModelError
		if !errors.As(err, &modelErr) || modelErr.Status != 503 {
			t.Fatalf("err = %v, want the last ModelError 503", err)
		}
		if len(model.calls) != 4 || len(records) != 4 || len(waits) != 3 {
			t.Fatalf("calls = %d, records = %d, waits = %v, want 4, 4 and three waits", len(model.calls), len(records), waits)
		}
		for i, base := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
			if waits[i] < base || waits[i] > base+base/5 {
				t.Fatalf("wait %d = %v, want %v plus at most 20%% jitter", i, waits[i], base)
			}
		}
	}
}

func TestLoopDoesNotWaitPastTheContextDeadline(t *testing.T) {
	model := &stepModel{steps: repeat(2, failWith(&ai.ModelError{Status: 429, RetryAfter: 2 * time.Second}))}
	var waits []time.Duration
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := retryLoop(model, nil, &waits).Run(ctx, question)
	var modelErr *ai.ModelError
	if !errors.As(err, &modelErr) || modelErr.Status != 429 || len(model.calls) != 1 || len(waits) != 0 {
		t.Fatalf("err = %v, calls = %d, waits = %v, want the first error without waiting", err, len(model.calls), waits)
	}
}

func TestLoopRetriesOnlyTransientErrors(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		calls int
	}{
		{"rate limited", &ai.ModelError{Status: 429}, 4},
		{"server error", &ai.ModelError{Status: 500}, 4},
		{"last 5xx", &ai.ModelError{Status: 599}, 4},
		{"connection error", &ai.ModelError{Err: errors.New("connection reset")}, 4},
		{"bad request", &ai.ModelError{Status: 400}, 1},
		{"not found", &ai.ModelError{Status: 404}, 1},
		{"last status below 429", &ai.ModelError{Status: 428}, 1},
		{"status below 5xx", &ai.ModelError{Status: 499}, 1},
		{"above 5xx", &ai.ModelError{Status: 600}, 1},
		{"canceled", &ai.ModelError{Err: context.Canceled}, 1},
		{"deadline", &ai.ModelError{Err: context.DeadlineExceeded}, 1},
		{"timeout", &ai.ModelError{Err: ai.ErrTimeout}, 1},
		{"malformed", &ai.ModelError{Err: ai.ErrMalformedResponse}, 4},
		{"not configured", &ai.ModelError{Err: ai.ErrNotConfigured}, 1},
		{"not a model error", errors.New("boom"), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model := &stepModel{steps: repeat(4, failWith(tc.err))}
			var waits []time.Duration
			if _, err := retryLoop(model, nil, &waits).Run(context.Background(), question); err == nil {
				t.Fatal("want an error")
			}
			if len(model.calls) != tc.calls {
				t.Fatalf("model calls = %d, want %d", len(model.calls), tc.calls)
			}
		})
	}
}

func TestLoopDoesNotRetryAfterContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	model := &stepModel{steps: []func() (ai.Message, error){func() (ai.Message, error) {
		cancel()
		return ai.Message{}, &ai.ModelError{Status: 503}
	}}}
	var waits []time.Duration
	if _, err := retryLoop(model, nil, &waits).Run(ctx, question); err == nil || len(model.calls) != 1 {
		t.Fatalf("err = %v, calls = %d, want one call", err, len(model.calls))
	}
}

func TestOpenAIModelErrorCarriesRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   time.Duration
	}{{"7", 7 * time.Second}, {"soon", 0}, {"-3", 0}, {"", 0}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if tc.header != "" {
				w.Header().Set("Retry-After", tc.header)
			}
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key"})
		_, err := model.Chat(context.Background(), question, nil)
		server.Close()
		var modelErr *ai.ModelError
		if !errors.As(err, &modelErr) || modelErr.Status != http.StatusTooManyRequests || modelErr.RetryAfter != tc.want {
			t.Fatalf("Retry-After %q: err = %+v, want status 429 and wait %v", tc.header, modelErr, tc.want)
		}
	}
}

func TestOpenAIMarksLengthFinishAsTruncated(t *testing.T) {
	for _, tc := range []struct {
		finish    string
		arguments string
		truncated bool
	}{{"length", "{", true}, {"stop", "{}", false}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"finish_reason":"` + tc.finish +
				`","message":{"role":"assistant","content":"半截","tool_calls":[{"id":"c1","type":"function","function":{"name":"a","arguments":` + strconv.Quote(tc.arguments) + `}}]}}]}`))
		}))
		model := ai.NewOpenAIModel(ai.OpenAIConfig{BaseURL: server.URL, APIKey: "test-key"})
		message, err := model.Chat(context.Background(), question, nil)
		server.Close()
		if tc.truncated && err != nil {
			t.Fatalf("a truncated call must not be a malformed response: %v", err)
		}
		if message.Truncated != tc.truncated {
			t.Fatalf("finish_reason %q: Truncated = %v", tc.finish, message.Truncated)
		}
	}
}

func TestLoopContinuesATruncatedReplyIntoOneMessage(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){
		reply(ai.Message{Content: "前半", Truncated: true}), reply(ai.Message{Content: "后半"}),
	}}
	var waits []time.Duration
	history, err := retryLoop(model, nil, &waits).Run(context.Background(), question)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[1].Role != ai.RoleAssistant || history[1].Content != "前半后半" {
		t.Fatalf("history = %+v, want the question and one merged assistant message", history)
	}
	asked := model.calls[1]
	if len(asked) != 4 || asked[2].Role != ai.RoleAssistant || asked[2].Content != "前半" || asked[3].Role != ai.RoleUser || asked[3].Content != ai.ContinueNotice {
		t.Fatalf("continuation request = %+v", asked)
	}
}

func TestLoopStopsContinuingAfterTwoRounds(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){
		reply(ai.Message{Content: "一", Truncated: true}), reply(ai.Message{Content: "二", Truncated: true}),
		reply(ai.Message{Content: "三", Truncated: true}), reply(ai.Message{Content: "不该来"}),
	}}
	var waits []time.Duration
	history, err := retryLoop(model, nil, &waits).Run(context.Background(), question)
	if err != nil {
		t.Fatal(err)
	}
	if len(model.calls) != 1+ai.MaxContinuations || history[len(history)-1].Content != "一二三" {
		t.Fatalf("calls = %d, history = %+v, want two continuations then the truncated text as is", len(model.calls), history)
	}
}

func TestLoopSkipsTruncatedToolCallsAndAnswersThem(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){
		reply(ai.Message{ToolCalls: []ai.ToolCall{{ID: "1", Name: "a", Arguments: `{"x":`}, {ID: "2", Name: "b", Arguments: "{}"}}, Truncated: true}),
		reply(ai.Message{Content: "重新来"}),
	}}
	var waits []time.Duration
	loop := retryLoop(model, nil, &waits)
	loop.Execute = func(context.Context, ai.ToolCall) (json.RawMessage, error) {
		t.Fatal("a truncated call must not run")
		return nil, nil
	}
	var seen []string
	loop.AfterTool = func(_ context.Context, call ai.ToolCall, result *ai.ToolResult) {
		seen = append(seen, call.ID+":"+result.Text)
	}
	history, err := loop.Run(context.Background(), question)
	if err != nil {
		t.Fatal(err)
	}
	var results []string
	for _, message := range history {
		if message.Role == ai.RoleTool {
			results = append(results, message.ToolCallID+":"+message.Content)
		}
	}
	want := "1:" + ai.TruncatedCallNotice + ",2:" + ai.TruncatedCallNotice
	if strings.Join(results, ",") != want || len(seen) != 2 || len(model.calls) != 2 {
		t.Fatalf("results = %v, hook saw %v, calls = %d", results, seen, len(model.calls))
	}
	if !json.Valid([]byte(history[1].ToolCalls[0].Arguments)) {
		t.Fatalf("saved arguments = %q, must stay valid JSON", history[1].ToolCalls[0].Arguments)
	}
}

func TestChatReplyIsTheWholeContinuedText(t *testing.T) {
	s := optest.OpenShop(t)
	s.SetAIModel(&aitest.Model{Handler: func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			return ai.Message{Role: ai.RoleAssistant, Content: "你好，", Truncated: true}, nil
		}
		return assistant("老板。"), nil
	}})
	r := chatCall(t, s, s.Owner, []map[string]any{user("打招呼")})
	if r.Status != http.StatusOK || r.Body["reply"] != "你好，老板。" {
		t.Fatalf("chat = %d %v", r.Status, r.Body)
	}
}

func TestLoopCheckpointsAfterTheAnswerAndAfterEveryToolResult(t *testing.T) {
	model := &stepModel{steps: []func() (ai.Message, error){
		reply(ai.Message{ToolCalls: []ai.ToolCall{{ID: "1", Name: "a", Arguments: "{}"}, {ID: "2", Name: "b", Arguments: "{}"}}}),
		reply(ai.Message{Content: "好了"}),
	}}
	var waits []time.Duration
	loop := retryLoop(model, nil, &waits)
	executed := 0
	loop.Execute = func(context.Context, ai.ToolCall) (json.RawMessage, error) {
		executed++
		return json.RawMessage(`"ok"`), nil
	}
	var lengths, executedAt []int
	loop.Checkpoint = func(_ context.Context, history []ai.Message) error {
		lengths = append(lengths, len(history))
		executedAt = append(executedAt, executed)
		return nil
	}
	if _, err := loop.Run(context.Background(), question); err != nil {
		t.Fatal(err)
	}
	// 问题 + 带两个调用的回答 = 2；再各加一条工具结果 = 3、4；最终回答不存检查点。
	if len(lengths) != 3 || lengths[0] != 2 || lengths[1] != 3 || lengths[2] != 4 || executedAt[0] != 0 || executedAt[1] != 1 || executedAt[2] != 2 {
		t.Fatalf("checkpoint history lengths = %v, tools executed at each = %v", lengths, executedAt)
	}
}

func TestLoopCheckpointErrorEndsTheRun(t *testing.T) {
	boom := errors.New("lease lost")
	for _, failAt := range []int{1, 2} {
		model := &stepModel{steps: []func() (ai.Message, error){
			reply(ai.Message{ToolCalls: []ai.ToolCall{{ID: "1", Name: "a", Arguments: "{}"}}}), reply(ai.Message{Content: "不该来"}),
		}}
		var waits []time.Duration
		loop := retryLoop(model, nil, &waits)
		executed, checkpoints := 0, 0
		loop.Execute = func(context.Context, ai.ToolCall) (json.RawMessage, error) {
			executed++
			return json.RawMessage(`"ok"`), nil
		}
		loop.Checkpoint = func(context.Context, []ai.Message) error {
			checkpoints++
			if checkpoints == failAt {
				return boom
			}
			return nil
		}
		if _, err := loop.Run(context.Background(), question); !errors.Is(err, boom) || len(model.calls) != 1 || executed != failAt-1 {
			t.Fatalf("failAt %d: err = %v, model calls = %d, executed = %d", failAt, err, len(model.calls), executed)
		}
	}
}

func TestLoopAnswersEveryToolCallWhetherRunBlockedOrTruncated(t *testing.T) {
	call := func(id string) ai.ToolCall { return ai.ToolCall{ID: id, Name: "t", Arguments: "{}"} }
	cases := map[string]struct {
		steps []func() (ai.Message, error)
		block bool
		ids   []string
	}{
		"blocked and stopped batch": {
			steps: []func() (ai.Message, error){reply(ai.Message{ToolCalls: []ai.ToolCall{call("run"), call("blocked"), call("after-stop")}})},
			block: true, ids: []string{"run", "blocked", "after-stop"},
		},
		"truncated": {
			steps: []func() (ai.Message, error){
				reply(ai.Message{ToolCalls: []ai.ToolCall{call("cut1"), call("cut2")}, Truncated: true}),
				reply(ai.Message{Content: "好了"}),
			},
			ids: []string{"cut1", "cut2"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var waits []time.Duration
			loop := retryLoop(&stepModel{steps: tc.steps}, nil, &waits)
			if tc.block {
				loop.BeforeTool = func(_ context.Context, c ai.ToolCall) (string, bool) {
					return "不行", c.ID == "blocked"
				}
			}
			history, err := loop.Run(context.Background(), question)
			if err != nil {
				t.Fatal(err)
			}
			answered := map[string]string{}
			for _, message := range history {
				if message.Role == ai.RoleTool {
					answered[message.ToolCallID] = message.Content
				}
			}
			for _, id := range tc.ids {
				if answered[id] == "" {
					t.Fatalf("tool call %s has no result in %+v", id, answered)
				}
			}
		})
	}
}
