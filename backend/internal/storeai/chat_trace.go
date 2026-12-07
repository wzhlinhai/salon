package storeai

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// ChatTraceRetention 是员工对话每一轮调用过程（ai_chat_traces，#597）保留多久；超过的由门店轮询顺手清掉。
const ChatTraceRetention = 7 * 24 * time.Hour

// chatTraceWriteTimeout 是存一行调用过程的期限。
const chatTraceWriteTimeout = 5 * time.Second

// chatTrace 返回员工对话一次提问结束时存调用过程的函数：模型消息序列（工具调用名和参数、工具结果、回复）整段存一行，成功和失败都存。
// 只给排查用，内容和对话消息表同级；存失败只记日志，不影响回答。
func (r *Runner) chatTrace(in RunInput, conversationID uuid.UUID) ai.TraceFunc {
	runID := conversationRunID(in.Events)
	return func(ctx context.Context, messages []ai.Message, runErr error) {
		// 调用方给的是脱离取消的 ctx，没有期限；这里补上，库卡住时不会拖住回答。
		ctx, cancel := context.WithTimeout(ctx, chatTraceWriteTimeout)
		defer cancel()
		raw, err := json.Marshal(messages)
		if err == nil {
			var failure *string
			if runErr != nil {
				text := ai.CallErrorText(runErr)
				failure = &text
			}
			err = in.Tx(ctx, func(q *dbgen.Queries) error {
				return q.InsertAIChatTrace(ctx, dbgen.InsertAIChatTraceParams{
					TenantID: in.TenantID, StoreID: in.StoreID, ConversationID: conversationID, RunID: runID,
					Ok: runErr == nil, Error: failure, Messages: raw, CreatedAt: timestamp(in.Now),
				})
			})
		}
		if err != nil {
			r.logger().Error("store ai: save chat trace", "conversation_id", conversationID, "err", err)
		}
	}
}

// chatTracePurge 是清理函数；做成变量只为让测试注入失败。
var chatTracePurge = purgeChatTraces

// purgeChatTraces 删掉本店超过 ChatTraceRetention 的对话调用过程，由门店轮询在每一轮里调用。
func purgeChatTraces(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) error {
	_, err := q.DeleteAIChatTracesBefore(ctx, dbgen.DeleteAIChatTracesBeforeParams{StoreID: storeID, Before: timestamp(now.Add(-ChatTraceRetention))})
	return err
}
