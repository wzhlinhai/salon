package aiconversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v5"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 流式事件的种类，也是 SSE 的 event 名。
const (
	// StreamDelta 是 AI 回答的一段文字（data: {"text": …}）。
	StreamDelta = "delta"
	// StreamTool 是 AI 开始调某个工具（data: {"label": 中文名}），不带参数和结果。
	StreamTool = "tool"
	// StreamReset 是这一轮重试，前端清掉已显示的流式文字（data: {}）。
	StreamReset = "reset"
	// StreamPlan 是计划清单的整份最新内容（data: {"items":[{"step":…,"status":…}]}），每次 plan_update 成功后发，不是增量。
	StreamPlan = "plan"
	// StreamDone 是这次回答已处理完（存库、失败、被撤回或会话被删都算），前端重新取会话（data: {}）。
	StreamDone = "done"
)

const (
	// StreamPath 是本人会话的流式接口路径，{id} 是会话编号。
	StreamPath = "/api/ai/conversations/:id/stream"
	// streamBuffer 是每个订阅者的缓冲条数；前端读得太慢缓冲满了就断开订阅，前端退回轮询。
	streamBuffer = 256
	// streamHeartbeat 是没有事件时发注释行的间隔，防代理把空闲连接断掉。
	streamHeartbeat = 15 * time.Second
)

// StreamEvent 是一次员工对话运行中发给订阅者的一个事件。Plan 事件的 Text 是整段 {"items":[…]} JSON。
type StreamEvent struct {
	Kind string
	Text string
}

// streamHub 是进程内按会话编号分发的订阅表：worker 和 HTTP 在同一个进程里。多实例部署时要改成 Postgres NOTIFY（见 backend/README.md）。
type streamHub struct {
	mu   sync.Mutex
	subs map[uuid.UUID]map[*streamSub]struct{}
	// live 记下每个正在跑的会话本轮已发的文字和最新一份计划清单，让晚到的订阅者先补上再接实时事件；reset 清空，done 之后丢掉。
	live map[uuid.UUID]*liveStream
}

type liveStream struct {
	text string
	plan string
}

type streamSub struct {
	events chan StreamEvent
}

var streams = &streamHub{subs: map[uuid.UUID]map[*streamSub]struct{}{}, live: map[uuid.UUID]*liveStream{}}

// SubscribeStream 订阅一个会话的流式事件：返回带缓冲的通道和取消函数。
// 发送从不阻塞：缓冲满了就关掉这个订阅（通道被关闭），订阅者据此退回轮询；取消函数可以重复调用。
// 这个会话正在跑时，通道里先有一条 delta（本轮已发的全部文字）和一条 plan（最新清单，如有），再接实时事件；
// 取快照和登记订阅在同一把锁里完成，补发的内容和之后的实时事件之间不漏不重。
func SubscribeStream(conversationID uuid.UUID) (<-chan StreamEvent, func()) {
	sub := &streamSub{events: make(chan StreamEvent, streamBuffer)}
	streams.mu.Lock()
	if live := streams.live[conversationID]; live != nil {
		if live.text != "" {
			sub.events <- StreamEvent{Kind: StreamDelta, Text: live.text}
		}
		if live.plan != "" {
			sub.events <- StreamEvent{Kind: StreamPlan, Text: live.plan}
		}
	}
	if streams.subs[conversationID] == nil {
		streams.subs[conversationID] = map[*streamSub]struct{}{}
	}
	streams.subs[conversationID][sub] = struct{}{}
	streams.mu.Unlock()
	return sub.events, func() { streams.remove(conversationID, sub) }
}

func (h *streamHub) remove(conversationID uuid.UUID, sub *streamSub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removeLocked(conversationID, sub)
}

func (h *streamHub) removeLocked(conversationID uuid.UUID, sub *streamSub) {
	if _, ok := h.subs[conversationID][sub]; !ok {
		return
	}
	delete(h.subs[conversationID], sub)
	if len(h.subs[conversationID]) == 0 {
		delete(h.subs, conversationID)
	}
	close(sub.events)
}

// PublishStream 把事件发给这个会话的全部订阅者，并记下晚到订阅者要补的状态（已发文字、最新清单；reset 清空，done 丢掉）；
// 没人订阅也记（只多存一个字符串），某个订阅者缓冲满了就关掉它的订阅。从不阻塞。
func PublishStream(conversationID uuid.UUID, event StreamEvent) {
	streams.mu.Lock()
	defer streams.mu.Unlock()
	switch event.Kind {
	case StreamDone:
		delete(streams.live, conversationID)
	case StreamDelta, StreamPlan, StreamReset, StreamTool:
		live := streams.live[conversationID]
		if live == nil {
			live = &liveStream{}
			streams.live[conversationID] = live
		}
		switch event.Kind {
		case StreamTool:
			// 调工具之前的话是过渡语，不进最终回答：补发快照只留最近一次工具之后的文字。
			live.text = ""
		case StreamDelta:
			live.text += event.Text
		case StreamPlan:
			live.plan = event.Text
		default:
			live.text, live.plan = "", ""
		}
	}
	for sub := range streams.subs[conversationID] {
		select {
		case sub.events <- event:
		default:
			streams.removeLocked(conversationID, sub)
		}
	}
}

// PublishStreamDone 通知订阅者这个会话这次回答已处理完，前端该重新取会话。
func PublishStreamDone(conversationID uuid.UUID) {
	PublishStream(conversationID, StreamEvent{Kind: StreamDone})
}

// RegisterStream 挂上本人会话的流式接口：GET StreamPath，Authorization: Bearer 鉴权（和业务操作同一套），
// 只能订阅本人的会话；不是本人的和不存在的一样返回 404。事件见 StreamDelta 等常量，格式是标准 SSE。
func RegisterStream(e *echo.Echo, pool *pgxpool.Pool) {
	e.GET(StreamPath, streamHandler(pool))
}

func streamHandler(pool *pgxpool.Pool) echo.HandlerFunc {
	return func(c *echo.Context) error {
		caller, ok := ops.CallerFrom(c.Request().Context())
		if !ok || caller.StaffID == uuid.Nil {
			return c.JSON(http.StatusUnauthorized, map[string]string{"detail": "unauthenticated"})
		}
		id, err := uuid.Parse(c.Param("id"))
		if err != nil {
			return c.JSON(http.StatusNotFound, map[string]string{"detail": "not found"})
		}
		ctx := c.Request().Context()
		// 先订阅再查 pending：查完到订阅之间发出的 done 不会丢。
		events, cancel := SubscribeStream(id)
		defer cancel()
		pending, err := conversationPending(ctx, pool, caller, id)
		if errors.Is(err, ops.ErrNotFound) {
			return c.JSON(http.StatusNotFound, map[string]string{"detail": "not found"})
		}
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"detail": "internal error"})
		}
		header := c.Response().Header()
		header.Set("Content-Type", "text/event-stream")
		header.Set("Cache-Control", "no-cache")
		header.Set("X-Accel-Buffering", "no")
		c.Response().WriteHeader(http.StatusOK)
		flush := func() { _ = http.NewResponseController(c.Response()).Flush() }
		if !pending {
			_ = writeSSE(c.Response(), StreamEvent{Kind: StreamDone})
			flush()
			return nil
		}
		flush()
		heartbeat := time.NewTicker(streamHeartbeat)
		defer heartbeat.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-heartbeat.C:
				if _, err := fmt.Fprint(c.Response(), ": keep-alive\n\n"); err != nil {
					return nil
				}
			case event, open := <-events:
				if !open {
					// 缓冲满了被断开：不发 done，前端读到流结束就退回轮询。
					return nil
				}
				if err := writeSSE(c.Response(), event); err != nil {
					return nil
				}
				if event.Kind == StreamDone {
					flush()
					return nil
				}
			}
			flush()
		}
	}
}

// conversationPending 报告本人的会话是不是还有排队或正在跑的话；会话不是本人的或不存在返回 ops.ErrNotFound。
func conversationPending(ctx context.Context, pool *pgxpool.Pool, caller ops.Caller, id uuid.UUID) (bool, error) {
	pending := false
	err := db.InTenantReadOnly(ctx, pool, caller.TenantID, func(q *dbgen.Queries) error {
		c, err := q.GetAIConversation(ctx, dbgen.GetAIConversationParams{StoreID: caller.StoreID, StaffID: caller.StaffID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return ops.ErrNotFound
		}
		if err != nil {
			return err
		}
		pending, err = q.ConversationHasOpenEvents(ctx, dbgen.ConversationHasOpenEventsParams{StoreID: caller.StoreID, ConversationID: &c.ID})
		return err
	})
	return pending, err
}

// writeSSE 按 SSE 格式写一个事件：event 名加一行 JSON data。
func writeSSE(w http.ResponseWriter, event StreamEvent) error {
	var data any = map[string]string{}
	switch event.Kind {
	case StreamDelta:
		data = map[string]string{"text": event.Text}
	case StreamTool:
		data = map[string]string{"label": event.Text}
	case StreamPlan:
		data = json.RawMessage(event.Text)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Kind, raw)
	return err
}
