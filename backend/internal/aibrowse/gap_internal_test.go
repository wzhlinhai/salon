package aibrowse

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/platformconn"
)

func TestGapReservesPerStoreAndPlatform(t *testing.T) {
	g := NewGap()
	storeA, storeB := uuid.New(), uuid.New()
	t0 := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	if got := g.reserve(storeA, platformconn.Meituan, t0); !got.Equal(t0) {
		t.Fatalf("第一次预约 %v，want 马上（%v）", got, t0)
	}
	if got := g.reserve(storeA, platformconn.Meituan, t0); !got.Equal(t0.Add(MinOpenGap)) {
		t.Fatalf("同店同平台第二次预约 %v，want 隔 %v", got, MinOpenGap)
	}
	// 排队的预约一个接一个：第三次排在第二次之后。
	if got := g.reserve(storeA, platformconn.Meituan, t0); !got.Equal(t0.Add(2 * MinOpenGap)) {
		t.Fatalf("同店同平台第三次预约 %v，want 再隔 %v", got, MinOpenGap)
	}
	if got := g.reserve(storeA, platformconn.Dianping, t0); !got.Equal(t0) {
		t.Fatalf("同店另一个平台预约 %v，want 马上", got)
	}
	if got := g.reserve(storeB, platformconn.Meituan, t0); !got.Equal(t0) {
		t.Fatalf("另一家店预约 %v，want 马上", got)
	}
	// 隔够了就不等，也不往前挪。
	if got := g.reserve(storeA, platformconn.Meituan, t0.Add(time.Minute)); !got.Equal(t0.Add(time.Minute)) {
		t.Fatalf("隔够之后预约 %v，want 马上", got)
	}
}

func TestGapReservationsAreSafeAndDistinctUnderConcurrency(t *testing.T) {
	g := NewGap()
	store := uuid.New()
	t0 := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	const n = 20
	slots := make(chan time.Time, n)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- g.reserve(store, platformconn.Meituan, t0)
		}()
	}
	wg.Wait()
	close(slots)
	seen := map[time.Time]bool{}
	for slot := range slots {
		if seen[slot] {
			t.Fatalf("两路并发预约到同一时刻 %v", slot)
		}
		seen[slot] = true
	}
}
