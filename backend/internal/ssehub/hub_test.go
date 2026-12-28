package ssehub_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ssehub"
)

func TestHubEvictsOldestSubscriberWhenOverMaxPerKey(t *testing.T) {
	hub := ssehub.New(ssehub.Options[string, int]{Buffer: 8, MaxPerKey: 3})

	ch1, cancel1 := hub.Subscribe("u1")
	defer cancel1()
	ch2, cancel2 := hub.Subscribe("u1")
	defer cancel2()
	ch3, cancel3 := hub.Subscribe("u1")
	defer cancel3()
	other, cancelOther := hub.Subscribe("u2")
	defer cancelOther()

	if got := hub.Count("u1"); got != 3 {
		t.Fatalf("count(u1) = %d, want 3", got)
	}

	// 第 4 个连接必须淘汰最早的 ch1，且不影响其他 key（u2）。
	ch4, cancel4 := hub.Subscribe("u1")
	defer cancel4()

	if got := hub.Count("u1"); got != 3 {
		t.Fatalf("count(u1) after overflow = %d, want 3", got)
	}
	if got := hub.Count("u2"); got != 1 {
		t.Fatalf("count(u2) = %d, want 1", got)
	}
	select {
	case _, open := <-ch1:
		if open {
			t.Fatal("oldest subscriber ch1 should have been closed on eviction")
		}
	case <-time.After(time.Second):
		t.Fatal("oldest subscriber ch1 was not closed")
	}

	hub.Publish("u1", 42)
	for i, ch := range []<-chan int{ch2, ch3, ch4} {
		select {
		case got, open := <-ch:
			if !open || got != 42 {
				t.Fatalf("subscriber %d got (%d, %v), want (42, true)", i+2, got, open)
			}
		case <-time.After(time.Second):
			t.Fatalf("subscriber %d did not receive event", i+2)
		}
	}
	select {
	case got := <-other:
		t.Fatalf("other key u2 unexpectedly received %d", got)
	default:
	}

	// 重复取消已淘汰连接不会 panic。
	cancel1()
	cancel1()
}

func TestHubSlowSubscriberEvictedWithoutBlockingConcurrentPublishers(t *testing.T) {
	hub := ssehub.New(ssehub.Options[string, int]{Buffer: 2, MaxPerKey: 4})
	slow, cancelSlow := hub.Subscribe("k")
	defer cancelSlow()
	fast, cancelFast := hub.Subscribe("k")
	defer cancelFast()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 20 {
			hub.Publish("k", i)
			select {
			case <-fast:
			default:
			}
		}
	}()
	wg.Wait()

	// slow 应已被关闭。
	drained := 0
	for range slow {
		drained++
	}
	if drained > 2 {
		t.Fatalf("slow drained %d events, want <= 2", drained)
	}
	if got := hub.Count("k"); got != 1 {
		t.Fatalf("count(k) = %d, want 1 (only fast remaining)", got)
	}
}

func TestServeWritesHeadersHeartbeatAndStopsOnDone(t *testing.T) {
	hub := ssehub.New(ssehub.Options[string, string]{Buffer: 4})
	ch, cancel := hub.Subscribe("k")
	defer cancel()

	rec := httptest.NewRecorder()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	doneCh := make(chan error, 1)
	go func() {
		doneCh <- ssehub.Serve(ctx, rec, ch, 15*time.Millisecond, func(w http.ResponseWriter, ev string) (bool, error) {
			_, err := fmt.Fprintf(w, "event: msg\ndata: %s\n\n", ev)
			return ev == "END", err
		})
	}()

	time.Sleep(35 * time.Millisecond)
	hub.Publish("k", "hello")
	hub.Publish("k", "END")

	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("Serve error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Serve did not return after done event")
	}

	if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q", got)
	}
	body := rec.Body.String()
	if !strings.Contains(body, ": keep-alive\n\n") || !strings.Contains(body, "data: hello\n\n") || !strings.Contains(body, "data: END\n\n") {
		t.Fatalf("unexpected SSE body: %q", body)
	}
}
