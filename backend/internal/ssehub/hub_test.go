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

	"github.com/wzhlinhai/salon/backend/internal/metrics"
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

func prometheusText(t *testing.T, reg *metrics.Registry) string {
	t.Helper()
	var sb strings.Builder
	if err := reg.WritePrometheus(&sb); err != nil {
		t.Fatal(err)
	}
	return sb.String()
}

func TestHubMetricsTrackActiveEvictionsSlowDropsAndZeroPII(t *testing.T) {
	reg := metrics.New()
	hub := ssehub.New(ssehub.Options[string, int]{
		Buffer:     1,
		MaxPerKey:  2,
		StreamName: "chat",
		Metrics:    reg,
	})

	_, cancel1 := hub.Subscribe("k1")
	_, cancel2 := hub.Subscribe("k1")
	// 超过 MaxPerKey=2，淘汰最老的 cancel1。
	_, cancel3 := hub.Subscribe("k1")
	// 重复取消已淘汰连接，活跃数不能被多减。
	cancel1()
	cancel1()

	// 连续发两条，缓冲容量为 1 且无人读取，两条活跃连接均作为慢消费者被丢弃。
	hub.Publish("k1", 1)
	hub.Publish("k1", 2)
	// 慢消费已被移除后取消不会多减。
	cancel2()
	cancel3()

	// 再建立并正常取消一个连接，验证活跃连接回零。
	_, cancel4 := hub.Subscribe("k2")
	mid := prometheusText(t, reg)
	if !strings.Contains(mid, `salon_sse_active_streams{stream="chat"} 1`) {
		t.Fatalf("mid active streams mismatch:\n%s", mid)
	}
	cancel4()
	cancel4()

	// 非白名单流名（含手机号/UUID）必须折叠到 "other"，绝不泄漏高基数标签或 PII。
	piiHub := ssehub.New(ssehub.Options[string, int]{
		Buffer:     1,
		MaxPerKey:  1,
		StreamName: "13800138000",
		Metrics:    reg,
	})
	_, piiCancel1 := piiHub.Subscribe("x")
	_, piiCancel2 := piiHub.Subscribe("x")
	piiCancel1()
	piiCancel2()

	out := prometheusText(t, reg)
	for _, want := range []string{
		`salon_sse_active_streams{stream="chat"} 0`,
		`salon_sse_evictions_total{stream="chat"} 1`,
		`salon_sse_slow_drops_total{stream="chat"} 2`,
		`salon_sse_active_streams{stream="other"} 0`,
		`salon_sse_evictions_total{stream="other"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in metrics:\n%s", want, out)
		}
	}
	if strings.Contains(out, "13800138000") {
		t.Fatalf("metrics leaked raw StreamName:\n%s", out)
	}
}

func TestHubHighConcurrencySubscribePublishEvictAndCancelRace(t *testing.T) {
	reg := metrics.New()
	hub := ssehub.New(ssehub.Options[string, int]{
		Buffer:     2,
		MaxPerKey:  4,
		StreamName: "inbox",
		Metrics:    reg,
	})

	keys := []string{"u1", "u2", "u3", "u4"}
	var wg sync.WaitGroup

	// 并发订阅、消费/慢消费、重复取消。
	for g := range 12 {
		wg.Go(func() {
			for i := range 60 {
				k := keys[(g+i)%len(keys)]
				ch, cancel := hub.Subscribe(k)
				if i%2 == 0 {
					select {
					case <-ch:
					default:
					}
				}
				cancel()
				cancel()
			}
		})
	}
	// 并发持续发布制造慢消费丢弃和锁竞争。
	for g := range 6 {
		wg.Go(func() {
			for i := range 120 {
				hub.Publish(keys[(g+i)%len(keys)], i)
			}
		})
	}
	wg.Wait()

	for _, k := range keys {
		if got := hub.Count(k); got != 0 {
			t.Fatalf("count(%s) = %d after all cancels, want 0", k, got)
		}
	}
	out := prometheusText(t, reg)
	if !strings.Contains(out, `salon_sse_active_streams{stream="inbox"} 0`) {
		t.Fatalf("active streams did not reconcile to 0:\n%s", out)
	}
}
