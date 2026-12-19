package aidirect

import (
	"context"

	"github.com/google/uuid"
)

// RunIDFromContext 返回当前工具调用所属的 AI 运行编号（员工对话的一轮，取触发事件的编号）；没有则为零值。
// #727：对话里直接执行和起草都按（运行编号、操作、参数摘要）幂等，崩溃/丢租约后重放直接返回已有结果。
func RunIDFromContext(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(runIDKey{}).(uuid.UUID)
	return id
}

type runIDKey struct{}

// WithRunID 把本轮运行编号放进上下文；ai.Chat.Ask 对员工对话的每一轮设置，起草工具从上下文取。
func WithRunID(ctx context.Context, id uuid.UUID) context.Context {
	if id == uuid.Nil {
		return ctx
	}
	return context.WithValue(ctx, runIDKey{}, id)
}
