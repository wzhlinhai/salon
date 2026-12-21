package storeobs

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAlertWebhookDeliverTransitionsLogRedactsQueryToken(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	const queryToken = "log-secret-token-98765"
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))

	wh, err := NewAlertWebhook("http://"+addr+"/hook?token="+queryToken, "", logger)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	wh.deliverTransitions(context.Background(), now, uuid.New(), uuid.New(), []alertTransition{
		{event: "alert.opened", metric: "failed_events", episode: 1, active: true},
	})

	logged := logBuf.String()
	if logged == "" {
		t.Fatal("expected warn log on delivery failure")
	}
	if strings.Contains(logged, queryToken) {
		t.Fatalf("deliverTransitions log leaked query token: %s", logged)
	}
	if !strings.Contains(logged, "http://"+addr) {
		t.Fatalf("expected redacted target in log: %s", logged)
	}
}
