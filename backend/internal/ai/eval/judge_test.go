package eval

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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
