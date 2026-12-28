package storeobs

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestOnlineEvalReserveJudgeSlotConcurrencyAndInsertFailure(t *testing.T) {
	storeID := uuid.New()
	day := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	ev := &OnlineEvaluator{
		cfg: OnlineEvalConfig{JudgeEnabled: true, DailyCap: 2},
	}

	// 10 个并发 worker 在数据库已判 1 条、上限 2 条的情况下同时抢名额：只能有 1 个成功。
	var wg sync.WaitGroup
	var mu sync.Mutex
	granted := 0
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ev.reserveJudgeSlot(storeID, day, 1) {
				mu.Lock()
				granted++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if granted != 1 {
		t.Fatalf("granted=%d, want 1", granted)
	}

	// 若落库失败（release=false），该预占必须保留，后续请求仍不得超额。
	ev.finishJudgeSlot(storeID, day, false)
	if ev.reserveJudgeSlot(storeID, day, 1) {
		t.Fatal("expected slot to remain reserved after unpersisted judge call")
	}

	// 若落库成功（release=true），释放预占后名额恢复（由 DB 计数接管）。
	ev.finishJudgeSlot(storeID, day, true)
	if !ev.reserveJudgeSlot(storeID, day, 1) {
		t.Fatal("expected slot to be available once previous reservation was released")
	}
}

func TestOnlineEvalReserveJudgeSlotPrunesOldDayKeys(t *testing.T) {
	storeID := uuid.New()
	dayOld := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	dayYesterday := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	dayToday := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	ev := &OnlineEvaluator{
		cfg: OnlineEvalConfig{JudgeEnabled: true, DailyCap: 2},
	}

	if !ev.reserveJudgeSlot(storeID, dayOld, 0) {
		t.Fatal("expected reservation on old day")
	}
	ev.finishJudgeSlot(storeID, dayOld, false) // 模拟落库失败滞留

	if !ev.reserveJudgeSlot(storeID, dayYesterday, 0) {
		t.Fatal("expected reservation on yesterday")
	}
	ev.finishJudgeSlot(storeID, dayYesterday, false) // 模拟落库失败滞留

	// 推进到今天：早于昨天的历史键应被清理，昨天与今天的键保留。
	if !ev.reserveJudgeSlot(storeID, dayToday, 0) {
		t.Fatal("expected reservation on today")
	}
	if _, exists := ev.judgeReserved[judgeDayKey{storeID: storeID, day: "2026-12-19"}]; exists {
		t.Fatal("expected stale judgeReserved key older than yesterday to be pruned")
	}
	if got := ev.judgeReserved[judgeDayKey{storeID: storeID, day: "2026-12-20"}]; got != 1 {
		t.Fatalf("yesterday key = %d, want 1", got)
	}
	if got := ev.judgeReserved[judgeDayKey{storeID: storeID, day: "2026-12-21"}]; got != 1 {
		t.Fatalf("today key = %d, want 1", got)
	}
}
