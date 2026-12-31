package storeai

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// 停止只管停止那一刻之前的话：信号到得晚、新的话已经开始回答时，不能把新的回答停掉。
func TestStopSignalSparesWordsSaidAfterIt(t *testing.T) {
	registry := stopRegistry{runs: map[uuid.UUID]*stoppableRun{}}
	id, stoppedAt := uuid.New(), time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	stopped := func(stop <-chan struct{}) bool {
		select {
		case <-stop:
			return true
		default:
			return false
		}
	}
	later, unwatch := registry.watch(id, stoppedAt.Add(time.Second))
	registry.signal(id, stoppedAt)
	if stopped(later) {
		t.Fatal("an answer to words said after the stop must go on")
	}
	unwatch()
	earlier, unwatch := registry.watch(id, stoppedAt)
	defer unwatch()
	registry.signal(id, stoppedAt)
	if !stopped(earlier) {
		t.Fatal("an answer to words said before the stop must end")
	}
}
