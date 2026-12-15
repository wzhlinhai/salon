package eval

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestOpenAIJudgeDeidentifiesAndParsesScores(t *testing.T) {
	const (
		secretKey = "sk-judge-super-secret-001"
		rawPhone  = "13812345678"
		rawUUID   = "11111111-2222-3333-4444-555555555555"
		rawEmail  = "vip@example.com"
	)

	var seenPrompt string
	var seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q, want /v1/chat/completions", r.URL.Path)
		}
		seenAuth = r.Header.Get("Authorization")
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				seenPrompt = m.Content
			}
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"choices": []map[string]any{
				{
					"message": map[string]string{
						"content": "```json\n{\"faithfulness\": 0.92, \"faithfulness_reason\": \"grounded in tool output\", \"answer_relevancy\": 1.2, \"relevancy_reason\": \"directly answers\"}\n```",
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	judge, err := NewOpenAIJudge(OpenAIJudgeConfig{
		BaseURL: srv.URL,
		APIKey:  secretKey,
		Model:   "judge-test-model",
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewOpenAIJudge: %v", err)
	}

	out, err := judge.Evaluate(context.Background(), JudgeInput{
		CaseID:           "golden-1",
		UserInput:        "查顾客手机 " + rawPhone + " ID " + rawUUID + " 邮箱 " + rawEmail,
		RetrievedContext: "tool_output: customer=" + rawUUID + " phone=" + rawPhone + " balance=500",
		FinalAnswer:      "顾客卡内余额 500 元，联系邮箱 " + rawEmail,
	})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if seenAuth != "Bearer "+secretKey {
		t.Fatalf("auth header = %q", seenAuth)
	}
	for _, pii := range []string{rawPhone, rawUUID, rawEmail} {
		if strings.Contains(seenPrompt, pii) {
			t.Fatalf("judge prompt leaked PII %q:\n%s", pii, seenPrompt)
		}
	}
	if out.Faithfulness != 0.92 || out.AnswerRelevancy != 1.0 {
		t.Fatalf("scores = %+v, want faithfulness=0.92 relevancy=1.0 (clamped)", out)
	}
}

func TestOpenAIJudgeGracefulFallbackOnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("upstream exploded"))
	}))
	defer srv.Close()

	judge, err := NewOpenAIJudge(OpenAIJudgeConfig{
		BaseURL: srv.URL,
		APIKey:  "sk-secret-key",
		Model:   "judge-test",
	})
	if err != nil {
		t.Fatal(err)
	}

	c := Case{
		ID:              "fallback-case",
		Story:           "read.report",
		Category:        "read",
		Role:            "owner",
		Messages:        []CaseMessage{{Role: "user", Content: "查今日营业额"}},
		AnswerContains:  []string{"128"},
		ReferenceAnswer: "128元",
	}
	obs := Observed{Reply: "今天营业额 128 元"}
	res := ScoreCase(c, obs, nil)
	applyJudge(context.Background(), judge, c, obs, []string{`{"revenue":"128.00"}`}, &res)

	if !res.Overall || !res.Answer || !res.Dimensions.Generation.Pass {
		t.Fatalf("deterministic scores should remain intact on judge error: %+v", res)
	}
	if !res.Dimensions.Generation.JudgeEnabled || res.Dimensions.Generation.JudgeError == "" {
		t.Fatalf("expected JudgeEnabled=true and JudgeError set: %+v", res.Dimensions.Generation)
	}
	if res.Dimensions.Generation.Faithfulness != nil || res.Dimensions.Generation.AnswerRelevancy != nil {
		t.Fatalf("expected nil judge scores on error: %+v", res.Dimensions.Generation)
	}
}

func TestParseJudgeOutputRejectsInvalidJSON(t *testing.T) {
	for _, raw := range []string{
		"not json",
		`{"faithfulness": 0.9}`,
		`{"answer_relevancy": 0.8}`,
	} {
		if _, err := parseJudgeOutput(raw); err == nil {
			t.Errorf("expected error for %q", raw)
		}
	}
}

func TestBuildJudgeInputRetainsLargeToolOutputAndInjectsBusinessDate(t *testing.T) {
	c := Case{
		ID:       "large-tool-output",
		Messages: []CaseMessage{{Role: "user", Content: "查王姐挂单"}},
	}
	// >800B 但 <4000B 的中文工具输出必须完整保留，不得在 800B 被截断。
	prefix := strings.Repeat("项目明细：洗剪吹标准价68元；", 40) // >1400 bytes
	marker := "关键事实：王姐挂单洗剪吹88元小李助理"
	mediumOut := prefix + marker
	if len(mediumOut) <= 800 || len(mediumOut) >= maxJudgeToolOutputBytes {
		t.Fatalf("unexpected test payload size %d", len(mediumOut))
	}
	// >4000B 的多字节中文输出必须在合法 UTF-8 字符边界截断。
	hugeOut := strings.Repeat("中文数据", 1500) // 18000 bytes

	in := BuildJudgeInput(c, Observed{Reply: "王姐挂单洗剪吹88元", BusinessDate: "2026-11-10"}, []string{mediumOut, hugeOut})
	if !strings.Contains(in.RetrievedContext, "当前营业日：2026-11-10") {
		t.Fatalf("missing business date in judge context:\n%s", in.RetrievedContext)
	}
	if !strings.Contains(in.RetrievedContext, marker) {
		t.Fatalf("marker after 800B was truncated from judge context")
	}
	if !utf8.ValidString(in.RetrievedContext) {
		t.Fatal("truncated judge context is not valid UTF-8")
	}

	// 验证默认营业日回退（Observed.BusinessDate 为空时用 fixtureNow 2026-11-10）及总上下文 16000B 上限。
	manyOutputs := make([]string, 6)
	for i := range manyOutputs {
		manyOutputs[i] = strings.Repeat("多条工具输出明细", 400)
	}
	capped := BuildJudgeInput(c, Observed{Reply: "ok"}, manyOutputs)
	if !strings.Contains(capped.RetrievedContext, "当前营业日：2026-11-10") {
		t.Fatalf("default business date missing: %s", capped.RetrievedContext[:min(200, len(capped.RetrievedContext))])
	}
	if len(capped.RetrievedContext) > maxJudgeRetrievedContextBytes+len("...") {
		t.Fatalf("retrieved context len = %d, want <= %d", len(capped.RetrievedContext), maxJudgeRetrievedContextBytes+len("..."))
	}
	if !utf8.ValidString(capped.RetrievedContext) {
		t.Fatal("capped retrieved context is not valid UTF-8")
	}
}

func TestOpenAIJudgeDefaultTimeoutAndRetryRecovery(t *testing.T) {
	if DefaultJudgeTimeout != 60*time.Second {
		t.Fatalf("DefaultJudgeTimeout = %v, want 60s", DefaultJudgeTimeout)
	}

	t.Run("recovers on 1 retry after missing-field or malformed JSON", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			content := `{"faithfulness": 0.9}` // missing answer_relevancy on attempt 1
			if n == 2 {
				content = `{"faithfulness": 0.95, "faithfulness_reason": "ok", "answer_relevancy": 0.98, "relevancy_reason": "direct"}`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]string{"content": content}}},
			})
		}))
		defer srv.Close()

		judge, err := NewOpenAIJudge(OpenAIJudgeConfig{BaseURL: srv.URL, APIKey: "sk-test", Model: "judge-test"})
		if err != nil {
			t.Fatal(err)
		}
		out, err := judge.Evaluate(context.Background(), JudgeInput{CaseID: "retry-json", UserInput: "q", FinalAnswer: "a"})
		if err != nil {
			t.Fatalf("Evaluate should recover on retry, got err: %v", err)
		}
		if calls.Load() != 2 || out.Faithfulness != 0.95 || out.AnswerRelevancy != 0.98 {
			t.Fatalf("calls=%d out=%+v", calls.Load(), out)
		}
	})

	t.Run("recovers on 1 retry after transient client timeout", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				time.Sleep(150 * time.Millisecond)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]string{
					"content": `{"faithfulness": 1.0, "faithfulness_reason": "grounded", "answer_relevancy": 1.0, "relevancy_reason": "clear"}`,
				}}},
			})
		}))
		defer srv.Close()

		judge, err := NewOpenAIJudge(OpenAIJudgeConfig{
			BaseURL: srv.URL,
			APIKey:  "sk-test",
			Model:   "judge-test",
			Timeout: 60 * time.Millisecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		out, err := judge.Evaluate(context.Background(), JudgeInput{CaseID: "retry-timeout", UserInput: "q", FinalAnswer: "a"})
		if err != nil {
			t.Fatalf("Evaluate should recover after transient timeout, got err: %v", err)
		}
		if calls.Load() != 2 || out.Faithfulness != 1.0 || out.AnswerRelevancy != 1.0 {
			t.Fatalf("calls=%d out=%+v", calls.Load(), out)
		}
	})
}
