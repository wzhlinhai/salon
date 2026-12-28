// Package ssehub 提供进程内通用的泛型 SSE 订阅分发中心与标准 SSE 响应循环，
// 统一管理单 key 并发连接上限（超限淘汰最老连接）、慢订阅踢出、原子回放钩子与心跳 Flush。
package ssehub

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/metrics"
)

const (
	// DefaultBuffer 是未指定时的单订阅者事件通道缓冲条数。
	DefaultBuffer = 64
	// DefaultMaxPerKey 是单个 key 允许的最大并发 SSE 订阅数，超限时淘汰最老的连接防泄漏。
	DefaultMaxPerKey = 8
	// DefaultHeartbeat 是无事件时发送 SSE 注释心跳的默认间隔。
	DefaultHeartbeat = 15 * time.Second
)

// Options 配置泛型 SSE 分发中心的缓冲、连接上限与锁内钩子。
type Options[K comparable, E any] struct {
	// Buffer 是单个订阅者通道缓冲容量；<=0 使用 DefaultBuffer。
	Buffer int
	// MaxPerKey 是单个 key 的最大并发订阅数；<=0 使用 DefaultMaxPerKey。
	MaxPerKey int
	// OnSubscribe 在登记新订阅时于 Hub 锁内调用，返回的事件会按顺序预先写入新订阅通道，
	// 保证回放快照与后续实时广播之间不漏不重。
	OnSubscribe func(K) []E
	// OnPublish 在向订阅者广播前于 Hub 锁内调用，用于同步更新业务侧回放状态。
	OnPublish func(K, E)
	// StreamName 是可选的低基数 Prometheus 流标签（如 "chat"、"inbox"），非空时上报活跃连接、超限驱逐与慢消费丢弃指标。
	StreamName string
	// Metrics 是可选的指标注册表；StreamName 非空且 Metrics 为 nil 时上报到 metrics.Default()。
	Metrics *metrics.Registry
}

type sub[E any] struct {
	events chan E
	closed bool
}

// Hub 是并发安全的进程内泛型 SSE 订阅分发中心。
type Hub[K comparable, E any] struct {
	mu          sync.Mutex
	buffer      int
	maxPerKey   int
	onSubscribe func(K) []E
	onPublish   func(K, E)
	streamName  string
	metrics     *metrics.Registry
	subs        map[K][]*sub[E]
}

// New 构造一个泛型 SSE 订阅分发中心。
func New[K comparable, E any](opts Options[K, E]) *Hub[K, E] {
	buf := opts.Buffer
	if buf <= 0 {
		buf = DefaultBuffer
	}
	maxPerKey := opts.MaxPerKey
	if maxPerKey <= 0 {
		maxPerKey = DefaultMaxPerKey
	}
	reg := opts.Metrics
	if opts.StreamName != "" && reg == nil {
		reg = metrics.Default()
	}
	return &Hub[K, E]{
		buffer:      buf,
		maxPerKey:   maxPerKey,
		onSubscribe: opts.OnSubscribe,
		onPublish:   opts.OnPublish,
		streamName:  opts.StreamName,
		metrics:     reg,
		subs:        map[K][]*sub[E]{},
	}
}

// Subscribe 订阅指定 key 的事件，返回带缓冲的只读通道和可重复调用的取消函数。
// 若该 key 当前活跃订阅已达到 MaxPerKey，会淘汰并关闭最早注册的订阅连接。
func (h *Hub[K, E]) Subscribe(key K) (<-chan E, func()) {
	s := &sub[E]{events: make(chan E, h.buffer)}
	h.mu.Lock()
	if h.onSubscribe != nil {
		for _, ev := range h.onSubscribe(key) {
			select {
			case s.events <- ev:
			default:
			}
		}
	}
	evicted := 0
	list := h.subs[key]
	for len(list) >= h.maxPerKey {
		oldest := list[0]
		list = list[1:]
		oldest.closed = true
		close(oldest.events)
		evicted++
	}
	h.subs[key] = append(list, s)
	if h.metrics != nil {
		h.metrics.IncSSEStream(h.streamName)
		for range evicted {
			h.metrics.DecSSEStream(h.streamName)
			h.metrics.IncSSEEviction(h.streamName)
		}
	}
	h.mu.Unlock()
	return s.events, func() { h.remove(key, s) }
}

// Publish 向指定 key 的全部订阅者非阻塞广播一条事件；缓冲已满的慢订阅者会被关闭并移除。
func (h *Hub[K, E]) Publish(key K, ev E) {
	dropped := 0
	h.mu.Lock()
	if h.onPublish != nil {
		h.onPublish(key, ev)
	}
	list := h.subs[key]
	if len(list) == 0 {
		h.mu.Unlock()
		return
	}
	kept := list[:0]
	for _, s := range list {
		select {
		case s.events <- ev:
			kept = append(kept, s)
		default:
			s.closed = true
			close(s.events)
		}
	}
	dropped = len(list) - len(kept)
	if len(kept) == 0 {
		delete(h.subs, key)
	} else {
		clear(list[len(kept):])
		h.subs[key] = kept
	}
	if h.metrics != nil {
		for range dropped {
			h.metrics.DecSSEStream(h.streamName)
			h.metrics.IncSSESlowDrop(h.streamName)
		}
	}
	h.mu.Unlock()
}

// Count 返回指定 key 当前活跃的订阅数。
func (h *Hub[K, E]) Count(key K) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[key])
}

func (h *Hub[K, E]) remove(key K, target *sub[E]) {
	removed := false
	h.mu.Lock()
	if !target.closed {
		list := h.subs[key]
		for i, s := range list {
			if s == target {
				list = slices.Delete(list, i, i+1)
				if len(list) == 0 {
					delete(h.subs, key)
				} else {
					h.subs[key] = list
				}
				target.closed = true
				close(target.events)
				removed = true
				break
			}
		}
	}
	if removed && h.metrics != nil {
		h.metrics.DecSSEStream(h.streamName)
	}
	h.mu.Unlock()
}

// WriteHeaders 写入标准 SSE 响应头与 200 状态码，并返回安全 Flush 函数。
func WriteHeaders(w http.ResponseWriter) func() {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	return func() { _ = http.NewResponseController(w).Flush() }
}

// Serve 启动标准 SSE 推送主循环：先写入响应头与首包刷新，再持续转发 events 并按 heartbeat 间隔发保活注释，
// 直到 ctx 取消、订阅通道关闭、写入失败或 write 回调返回 done=true。
func Serve[E any](ctx context.Context, w http.ResponseWriter, events <-chan E, heartbeat time.Duration, write func(http.ResponseWriter, E) (done bool, err error)) error {
	flush := WriteHeaders(w)
	flush()
	if heartbeat <= 0 {
		heartbeat = DefaultHeartbeat
	}
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return nil
			}
		case ev, open := <-events:
			if !open {
				return nil
			}
			done, err := write(w, ev)
			if err != nil {
				return nil
			}
			if done {
				flush()
				return nil
			}
		}
		flush()
	}
}
