package storeai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/ssehub"
)

// 员工待处理收件箱 SSE 事件的种类，也是 SSE 的 event 名。
const (
	// InboxEventChanged 表示员工的待处理收件箱有通用变化，前端应刷新提醒与草稿。
	InboxEventChanged = "inbox_changed"
	// InboxEventUrgentReminder 表示有新的立即提醒（tier=now）派发给该员工。
	InboxEventUrgentReminder = "urgent_reminder"
	// InboxEventDraftCreated 表示有新的待确认草稿发给该员工。
	InboxEventDraftCreated = "draft_created"
)

const (
	// InboxStreamPath 是本人待处理收件箱的实时推送接口路径。
	InboxStreamPath = "/api/ai/inbox/stream"
	// inboxStreamBuffer 是每个订阅者的缓冲条数；前端读得太慢缓冲满了就断开，前端退回轮询。
	inboxStreamBuffer = 64
	// inboxStreamHeartbeat 是没有事件时发注释行的间隔，防代理把空闲连接断掉。
	inboxStreamHeartbeat = 15 * time.Second
)

// InboxEvent 是员工待处理收件箱 SSE 推送的单条事件。
type InboxEvent struct {
	Kind       string     `json:"kind"`
	ReminderID *uuid.UUID `json:"reminder_id,omitempty"`
	DraftID    *uuid.UUID `json:"draft_id,omitempty"`
	Tier       string     `json:"tier,omitempty"`
}

type inboxSubKey struct {
	tenantID uuid.UUID
	storeID  uuid.UUID
	staffID  uuid.UUID
}

// InboxHub 是进程内按租户、门店和员工严格隔离的待处理收件箱 SSE 分发中心。
type InboxHub struct {
	hub       *ssehub.Hub[inboxSubKey, InboxEvent]
	heartbeat time.Duration
}

// NewInboxHub 创建一个新的进程内待处理收件箱 SSE 分发中心。
func NewInboxHub() *InboxHub {
	return &InboxHub{
		hub: ssehub.New(ssehub.Options[inboxSubKey, InboxEvent]{
			Buffer:     inboxStreamBuffer,
			MaxPerKey:  ssehub.DefaultMaxPerKey,
			StreamName: "inbox",
		}),
		heartbeat: inboxStreamHeartbeat,
	}
}

// DefaultInboxHub 是进程内默认的待处理收件箱 SSE 分发中心。
var DefaultInboxHub = NewInboxHub()

// Subscribe 订阅指定租户、门店、员工的待处理收件箱事件，返回带缓冲的通道和可重复调用的取消函数。
func (h *InboxHub) Subscribe(tenantID, storeID, staffID uuid.UUID) (<-chan InboxEvent, func()) {
	return h.hub.Subscribe(inboxSubKey{tenantID: tenantID, storeID: storeID, staffID: staffID})
}

// Notify 向指定租户、门店、员工的全部在线订阅者推送一条事件；发送从不阻塞，慢订阅者会被关闭并移除。
func (h *InboxHub) Notify(tenantID, storeID, staffID uuid.UUID, ev InboxEvent) {
	if tenantID == uuid.Nil || storeID == uuid.Nil || staffID == uuid.Nil || ev.Kind == "" {
		return
	}
	h.hub.Publish(inboxSubKey{tenantID: tenantID, storeID: storeID, staffID: staffID}, ev)
}

// SubscriberCount 返回指定员工当前的活跃订阅数。
func (h *InboxHub) SubscriberCount(tenantID, storeID, staffID uuid.UUID) int {
	return h.hub.Count(inboxSubKey{tenantID: tenantID, storeID: storeID, staffID: staffID})
}

// RegisterInboxStream 在 Echo 实例上挂载本人待处理收件箱的 SSE 接口（GET /api/ai/inbox/stream）。
func RegisterInboxStream(e *echo.Echo) {
	DefaultInboxHub.Register(e)
}

// Register 在 Echo 实例上挂载该分发中心的 SSE 接口：Authorization: Bearer 鉴权，只推送本人事件。
func (h *InboxHub) Register(e *echo.Echo) {
	e.GET(InboxStreamPath, h.streamHandler())
}

func (h *InboxHub) streamHandler() echo.HandlerFunc {
	return func(c *echo.Context) error {
		caller, ok := ops.CallerFrom(c.Request().Context())
		if !ok || caller.StaffID == uuid.Nil || caller.TenantID == uuid.Nil || caller.StoreID == uuid.Nil {
			return c.JSON(http.StatusUnauthorized, map[string]string{"detail": "unauthenticated"})
		}
		ctx := c.Request().Context()
		events, cancel := h.Subscribe(caller.TenantID, caller.StoreID, caller.StaffID)
		defer cancel()

		return ssehub.Serve(ctx, c.Response(), events, h.heartbeat, func(w http.ResponseWriter, ev InboxEvent) (bool, error) {
			return false, writeInboxSSE(w, ev)
		})
	}
}

func writeInboxSSE(w http.ResponseWriter, ev InboxEvent) error {
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Kind, raw)
	return err
}
