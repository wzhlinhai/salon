package ai

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"time"
)

const (
	// MaxModelRetries 是一次模型调用遇到可重试的错误时最多再试几次（一共 1+3 次）。
	MaxModelRetries = 3
	// MaxRetryAfter 是上游用 Retry-After 要求等待时最多听从的时长。
	MaxRetryAfter = 30 * time.Second
	// maxRetryJitter 是退避时间上叠加的随机抖动上限（占退避时间的比例）。
	maxRetryJitter = 0.2
)

// retryableModelError 报告这次模型错误值得再试：限流（429）、上游 5xx、没有状态码的连接错误；
// 调用方的取消和期限、响应格式错误、没配置模型都不算。
func retryableModelError(ctx context.Context, err error) bool {
	var modelErr *ModelError
	if ctx.Err() != nil || !errors.As(err, &modelErr) || modelErr.ContextTooLong {
		// 上下文超长重发同样的请求还是超长：交给循环压缩后再试，不走退避重试。
		return false
	}
	if modelErr.Status != 0 {
		return modelErr.Status == 429 || (modelErr.Status >= 500 && modelErr.Status <= 599)
	}
	for _, permanent := range []error{context.Canceled, context.DeadlineExceeded, ErrTimeout, ErrMalformedResponse, ErrNotConfigured} {
		if errors.Is(err, permanent) {
			return false
		}
	}
	return true
}

// retryDelay 是第 attempt 次（从 0 数）重试前要等多久：上游给了 Retry-After 就按它等（最多 MaxRetryAfter），
// 否则 1s、2s、4s 再加不超过 20% 的随机抖动。
func retryDelay(err error, attempt int) time.Duration {
	var modelErr *ModelError
	if errors.As(err, &modelErr) && modelErr.RetryAfter > 0 {
		return min(modelErr.RetryAfter, MaxRetryAfter)
	}
	base := time.Second << attempt
	return base + time.Duration(rand.Float64()*maxRetryJitter*float64(base))
}

// sleepContext 等 d 这么久，ctx 先结束就提前返回它的错误。
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// callModel 调一次模型，遇到可重试的错误按退避重试，最多 MaxModelRetries 次；每次尝试都经 ChatRecorded 记账。
// 等待会越过 ctx 的期限时不等了，直接返回最后一次的错误。
func (l *Loop) callModel(ctx context.Context, sent []Message) (Message, error) {
	sleep := l.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	for attempt := 0; ; attempt++ {
		message, err := ChatRecorded(ctx, l.Model, sent, l.Tools, l.Meta, l.Record)
		if err == nil || attempt >= MaxModelRetries || !retryableModelError(ctx, err) {
			return message, err
		}
		wait := retryDelay(err, attempt)
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= wait { //nolint:forbidigo // 比较的是 ctx 期限，不是业务时刻。
			return message, err
		}
		slog.Warn("ai model call failed, retrying", "error", CallErrorText(err), "attempt", attempt+1, "wait", wait)
		if sleep(ctx, wait) != nil {
			return message, err
		}
	}
}
