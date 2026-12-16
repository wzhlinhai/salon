package ai_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func limitError() error {
	return &ai.DailyLimitError{LimitYuan: 100, Day: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)}
}

func TestDailyLimitErrorText(t *testing.T) {
	err := limitError()
	if !errors.Is(err, ai.ErrDailyLimit) || err.Error() != "今天的 AI 额度用完了（上限 100 元）" {
		t.Fatalf("err = %v", err)
	}
	if got := ai.CallErrorText(err); got != "daily_limit" {
		t.Fatalf("call error text = %q", got)
	}
}

// 被每日上限拦下的调用没有发出，不记一行失败的调用；别的失败照常记。
func TestChatRecordedDoesNotRecordDailyLimit(t *testing.T) {
	var calls []ai.ModelCall
	record := func(_ context.Context, call ai.ModelCall) { calls = append(calls, call) }
	blocked := &aitest.Model{Handler: func(context.Context, int, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{}, limitError()
	}}
	if _, err := ai.ChatRecorded(context.Background(), blocked, nil, nil, ai.ModelCall{}, record); !errors.Is(err, ai.ErrDailyLimit) {
		t.Fatalf("err = %v, want the daily limit", err)
	}
	if len(calls) != 0 {
		t.Fatalf("a blocked call was recorded: %+v", calls)
	}
}

// 摘要调用被每日上限拦下时，原样交回额度用完的错误，不改成「压缩失败」。
func TestCompactKeepsDailyLimitError(t *testing.T) {
	model := &summaryModel{fail: limitError()}
	messages := []ai.Message{userN(300), answerN(300), userN(301)}
	_, _, err := newCompactor(model).Compact(context.Background(), messages, nil)
	if !errors.Is(err, ai.ErrDailyLimit) || errors.Is(err, ai.ErrCompactionFailed) {
		t.Fatalf("err = %v, want the daily limit and not a compaction failure", err)
	}
}

// 额度用完不重试：一次调用就结束。
func TestLoopDoesNotRetryDailyLimit(t *testing.T) {
	model := &aitest.Model{Handler: func(context.Context, int, []ai.Message, []ops.Tool) (ai.Message, error) {
		return ai.Message{}, limitError()
	}}
	loop := ai.Loop{
		Model: model, System: ai.Message{Role: ai.RoleSystem, Content: "系"},
		Sleep: func(context.Context, time.Duration) error { return nil },
	}
	_, err := loop.Run(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: "你好"}})
	if !errors.Is(err, ai.ErrDailyLimit) || model.Calls() != 1 {
		t.Fatalf("err = %v, model calls = %d, want the daily limit after one call", err, model.Calls())
	}
}
