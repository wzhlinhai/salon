package storeobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

func obsDiscardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// #716：告警 Webhook 的纯输入单测（HMAC 签名、零隐私、熔断）不依赖 storeai 夹具；期望值与原 storeai 测试一致。
func TestAlertWebhookHMACSignatureAndZeroPII(t *testing.T) {
	const secret = "webhook-hmac-secret-test-123"
	var mu sync.Mutex
	var gotSig string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotSig = r.Header.Get(storeobs.AlertWebhookSignatureHeader)
		gotBody = body
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	wh, err := storeobs.NewAlertWebhook(srv.URL+"?token=secret-query", secret, obsDiscardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wh.RedactedURL(), "secret-query") {
		t.Fatalf("RedactedURL leaked query string: %q", wh.RedactedURL())
	}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	tenantID, storeID := uuid.New(), uuid.New()
	if err := wh.Send(context.Background(), now, storeobs.AlertWebhookPayload{Event: "alert.opened", TenantID: tenantID, StoreID: storeID, Metric: "tool_errors:13812345678", Episode: 1, Active: true, Timestamp: now}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	sig, body := gotSig, gotBody
	mu.Unlock()
	wantSig := storeobs.SignAlertWebhook(secret, body)
	if sig == "" || sig != wantSig {
		t.Fatalf("X-Salon-Signature = %q, want %q", sig, wantSig)
	}
	if strings.Contains(string(body), "13812345678") {
		t.Fatalf("webhook payload leaked phone digits: %s", body)
	}
	var decoded storeobs.AlertWebhookPayload
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Metric != "unknown" || decoded.Event != "alert.opened" || decoded.TenantID != tenantID || decoded.StoreID != storeID {
		t.Fatalf("decoded payload = %+v", decoded)
	}
}

func TestAlertWebhookCircuitBreakerTripsAfterThreeFailures(t *testing.T) {
	var hits atomic.Int32
	var shouldFail atomic.Bool
	shouldFail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		if shouldFail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	wh, err := storeobs.NewAlertWebhook(srv.URL, "", obsDiscardLogger())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	payload := storeobs.AlertWebhookPayload{Event: "alert.opened", TenantID: uuid.New(), StoreID: uuid.New(), Metric: "failed_events", Episode: 1, Active: true, Timestamp: now}
	for i := range 3 {
		if err := wh.Send(context.Background(), now, payload); err == nil {
			t.Fatalf("attempt %d: expected error", i+1)
		}
	}
	if hits.Load() != 3 {
		t.Fatalf("hits = %d, want 3", hits.Load())
	}
	if err := wh.Send(context.Background(), now.Add(time.Minute), payload); !errors.Is(err, storeobs.ErrAlertWebhookCircuitOpen) {
		t.Fatalf("during cooldown err = %v, want ErrAlertWebhookCircuitOpen", err)
	}
	if hits.Load() != 3 {
		t.Fatalf("hits during open circuit = %d, want 3", hits.Load())
	}
	shouldFail.Store(false)
	if err := wh.Send(context.Background(), now.Add(6*time.Minute), payload); err != nil {
		t.Fatalf("after cooldown recovery failed: %v", err)
	}
	if hits.Load() != 4 {
		t.Fatalf("hits after recovery = %d, want 4", hits.Load())
	}
}

func TestAlertWebhookRejectsRedirect(t *testing.T) {
	var redirectHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	const queryToken = "redirect-secret-token-xyz"
	wh, err := storeobs.NewAlertWebhook(redirector.URL+"/hook?token="+queryToken, "", obsDiscardLogger())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	err = wh.Send(context.Background(), now, storeobs.AlertWebhookPayload{
		Event: "alert.opened", TenantID: uuid.New(), StoreID: uuid.New(), Metric: "failed_events", Episode: 1, Active: true, Timestamp: now,
	})
	if err == nil {
		t.Fatal("expected redirect to be rejected")
	}
	if redirectHits.Load() != 0 {
		t.Fatalf("redirect target received %d request(s), want 0", redirectHits.Load())
	}
	if strings.Contains(err.Error(), queryToken) {
		t.Fatalf("error leaked query token: %v", err)
	}
}

func TestAlertWebhookTransportErrorRedactsQueryToken(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	const queryToken = "transport-secret-token-abc"
	wh, err := storeobs.NewAlertWebhook("http://"+addr+"/hook?token="+queryToken, "", obsDiscardLogger())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	err = wh.Send(context.Background(), now, storeobs.AlertWebhookPayload{
		Event: "alert.opened", TenantID: uuid.New(), StoreID: uuid.New(), Metric: "failed_events", Episode: 1, Active: true, Timestamp: now,
	})
	if err == nil {
		t.Fatal("expected transport error on closed port")
	}
	if strings.Contains(err.Error(), queryToken) {
		t.Fatalf("transport error leaked query token: %v", err)
	}
	if !strings.Contains(err.Error(), "http://"+addr) {
		t.Fatalf("expected redacted host in error, got: %v", err)
	}
}
