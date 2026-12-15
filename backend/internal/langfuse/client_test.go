package langfuse

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestConfigFromEnv(t *testing.T) {
	t.Run("prefers LANGFUSE_HOST and falls back to LANGFUSE_BASE_URL", func(t *testing.T) {
		env := map[string]string{
			BaseURLEnv:   "https://cloud.langfuse.com",
			PublicKeyEnv: "pk-lf-test",
			SecretKeyEnv: "sk-lf-secret",
		}
		getenv := func(k string) string { return env[k] }
		if !Configured(getenv) {
			t.Fatal("expected Configured to be true")
		}
		cfg, err := ConfigFromEnv(getenv)
		if err != nil {
			t.Fatalf("ConfigFromEnv: %v", err)
		}
		if cfg.Host != "https://cloud.langfuse.com" {
			t.Fatalf("Host = %q, want fallback base url", cfg.Host)
		}
		env[HostEnv] = "https://selfhosted.langfuse.local"
		cfg, err = ConfigFromEnv(getenv)
		if err != nil {
			t.Fatalf("ConfigFromEnv: %v", err)
		}
		if cfg.Host != "https://selfhosted.langfuse.local" {
			t.Fatalf("Host = %q, want LANGFUSE_HOST", cfg.Host)
		}
	})

	t.Run("rejects partial config without leaking secrets", func(t *testing.T) {
		secret := "sk-lf-super-secret-value-999"
		env := map[string]string{
			HostEnv:      "https://cloud.langfuse.com",
			SecretKeyEnv: secret,
		}
		_, err := ConfigFromEnv(func(k string) string { return env[k] })
		if err == nil {
			t.Fatal("expected error for missing public key")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked secret: %v", err)
		}
	})
}

func TestClientEndpointsAndAuth(t *testing.T) {
	const (
		pk = "pk-lf-unit-123"
		sk = "sk-lf-unit-456"
	)
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(pk+":"+sk))

	type captured struct {
		path string
		auth string
		body map[string]any
	}
	var got []captured

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		got = append(got, captured{
			path: r.URL.Path,
			auth: r.Header.Get("Authorization"),
			body: body,
		})
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/public/v2/datasets":
			_, _ = w.Write([]byte(`{"id":"ds-1","name":"salon-golden-v1"}`))
		case "/api/public/dataset-items":
			_, _ = w.Write([]byte(`{"id":"item-1","datasetName":"salon-golden-v1","status":"ACTIVE"}`))
		case "/api/public/dataset-run-items":
			_, _ = w.Write([]byte(`{"id":"run-item-1","datasetRunName":"exp-01","datasetItemId":"item-1","traceId":"trace-1"}`))
		case "/api/public/scores":
			_, _ = w.Write([]byte(`{"id":"score-1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := New(Config{
		Host:      srv.URL + "/",
		PublicKey: pk,
		SecretKey: sk,
		Timeout:   5 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := context.Background()
	ds, err := client.UpsertDataset(ctx, "salon-golden-v1", "Golden 28 cases", map[string]any{"version": "v1"})
	if err != nil || ds.ID != "ds-1" || ds.Name != "salon-golden-v1" {
		t.Fatalf("UpsertDataset = %+v, err=%v", ds, err)
	}

	item, err := client.UpsertDatasetItem(ctx, DatasetItem{
		ID:             "salon-golden-v1:case-1",
		DatasetName:    "salon-golden-v1",
		Input:          map[string]any{"question": "今天营业额多少？"},
		ExpectedOutput: map[string]any{"reference_answer": "128元"},
		Metadata:       map[string]any{"category": "read", "role": "owner"},
	})
	if err != nil || item.ID != "item-1" {
		t.Fatalf("UpsertDatasetItem = %+v, err=%v", item, err)
	}

	runItem, err := client.CreateDatasetRunItem(ctx, DatasetRunItem{
		RunName:        "exp-01",
		RunDescription: "Wave 5 eval",
		DatasetItemID:  "salon-golden-v1:case-1",
		TraceID:        "trace-1",
		Metadata:       map[string]any{"git_sha": "abc123", "model": "deepseek-flash"},
	})
	if err != nil || runItem.ID != "run-item-1" {
		t.Fatalf("CreateDatasetRunItem = %+v, err=%v", runItem, err)
	}

	score, err := client.CreateScore(ctx, Score{
		TraceID:  "trace-1",
		Name:     "overall_pass",
		Value:    1.0,
		DataType: ScoreDataTypeNumeric,
		Comment:  "all 4 dimensions passed",
	})
	if err != nil || score.ID != "score-1" {
		t.Fatalf("CreateScore = %+v, err=%v", score, err)
	}

	wantPaths := []string{
		"/api/public/v2/datasets",
		"/api/public/dataset-items",
		"/api/public/dataset-run-items",
		"/api/public/scores",
	}
	if len(got) != len(wantPaths) {
		t.Fatalf("requests = %d, want %d", len(got), len(wantPaths))
	}
	for i, p := range wantPaths {
		if got[i].path != p {
			t.Errorf("req[%d].path = %q, want %q", i, got[i].path, p)
		}
		if got[i].auth != wantAuth {
			t.Errorf("req[%d].auth = %q, want valid Basic Auth", i, got[i].auth)
		}
	}
	if got[3].body["traceId"] != "trace-1" || got[3].body["name"] != "overall_pass" || got[3].body["dataType"] != ScoreDataTypeNumeric {
		t.Errorf("score payload = %+v", got[3].body)
	}
}

func TestClientRedactsSecretsInErrorsAndHandlesTimeouts(t *testing.T) {
	const (
		pk = "pk-lf-sensitive-key"
		sk = "sk-lf-sensitive-secret"
	)
	basicToken := base64.StdEncoding.EncodeToString([]byte(pk + ":" + sk))

	t.Run("redacts echoed credentials from HTTP error body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("invalid auth for " + pk + ":" + sk + " token=" + basicToken))
		}))
		defer srv.Close()

		client, err := New(Config{Host: srv.URL, PublicKey: pk, SecretKey: sk})
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.CreateScore(context.Background(), Score{TraceID: "t1", Name: "overall_pass", Value: 1})
		if err == nil {
			t.Fatal("expected HTTP 401 error")
		}
		msg := err.Error()
		for _, leak := range []string{pk, sk, basicToken} {
			if strings.Contains(msg, leak) {
				t.Fatalf("error message leaked %q: %s", leak, msg)
			}
		}
		if !strings.Contains(msg, "[REDACTED]") {
			t.Fatalf("expected [REDACTED] marker in error: %s", msg)
		}
	})

	t.Run("honors bounded timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(200 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		client, err := New(Config{Host: srv.URL, PublicKey: pk, SecretKey: sk, Timeout: 40 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.UpsertDataset(context.Background(), "ds", "", nil)
		if err == nil {
			t.Fatal("expected timeout error")
		}
	})

	t.Run("rejects invalid host and empty required fields", func(t *testing.T) {
		if _, err := New(Config{Host: "ftp://bad", PublicKey: pk, SecretKey: sk}); err == nil {
			t.Fatal("expected error for non-http scheme")
		}
		client, err := New(Config{Host: "https://example.com", PublicKey: pk, SecretKey: sk})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.UpsertDataset(context.Background(), "", "", nil); err == nil {
			t.Fatal("expected error for empty dataset name")
		}
		if _, err := client.UpsertDatasetItem(context.Background(), DatasetItem{}); err == nil {
			t.Fatal("expected error for empty datasetName")
		}
		if _, err := client.CreateDatasetRunItem(context.Background(), DatasetRunItem{RunName: "r"}); err == nil {
			t.Fatal("expected error for empty datasetItemId")
		}
		if _, err := client.CreateScore(context.Background(), Score{TraceID: "t"}); err == nil {
			t.Fatal("expected error for empty score name")
		}
	})
}
