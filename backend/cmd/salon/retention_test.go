package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/airetention"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestAIRetentionRunLoopStopsOnCancel(t *testing.T) {
	shop := optest.OpenShop(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, settings.Location)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		airetention.RunLoop(ctx, shop.Pool, func() time.Time { return now }, airetention.Config{
			Interval: 10 * time.Second,
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("airetention.RunLoop did not stop after ctx cancellation")
	}
}
