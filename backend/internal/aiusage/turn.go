package aiusage

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// saveTimeout 是写一行延迟记录的期限：运行已经结束，库卡住时不能拖住业务。
const saveTimeout = 5 * time.Second

// TurnMeter 量员工对话一次运行的延迟（工单 #246）：从创建起到第一段回复文字交出、到整次运行结束各过了多久，
// 以及这次运行里记下了几次模型调用。只记数字，不碰对话内容。
type TurnMeter struct {
	elapsed func() time.Duration
	mu      sync.Mutex
	first   *time.Duration
	calls   int
}

// NewTurnMeter 开始计时。
func NewTurnMeter() *TurnMeter { return &TurnMeter{elapsed: ai.Stopwatch()} }

// Recorder 包住模型调用记录器：先数一次，再交给 next（next 为 nil 时只数）。
func (m *TurnMeter) Recorder(next ai.CallRecorder) ai.CallRecorder {
	return func(ctx context.Context, call ai.ModelCall) {
		m.mu.Lock()
		m.calls++
		m.mu.Unlock()
		if next != nil {
			next(ctx, call)
		}
	}
}

// Stream 包住流式接收函数：记下第一段回复文字的时刻，再交给 next。
// 收到重置事件时，前面交出的文字作废、模型调用重发，首个回复时间改取重发后的第一段文字。
func (m *TurnMeter) Stream(next ai.StreamFunc) ai.StreamFunc {
	return func(event ai.StreamEvent) {
		if event.Kind == ai.StreamReset {
			m.mu.Lock()
			m.first = nil
			m.mu.Unlock()
		}
		if event.Kind == ai.StreamDelta {
			m.mu.Lock()
			if m.first == nil {
				at := m.elapsed()
				m.first = &at
			}
			m.mu.Unlock()
		}
		if next != nil {
			next(event)
		}
	}
}

// Turn 是一次对话运行的延迟记录。
type Turn struct {
	TenantID, StoreID, ConversationID uuid.UUID
	// StartedAt 是运行的业务时刻，报表按它归营业日。
	StartedAt time.Time
	// OK 是这次运行有没有产出回答。
	OK bool
}

// Save 写一行延迟记录：没收到流式文字但运行成功（模型不流式）时，首个回复时间取整次时长；失败时首个回复时间为空。
// 写失败只记日志，不影响对话。
func (m *TurnMeter) Save(ctx context.Context, tx Tx, logger *slog.Logger, turn Turn) {
	if tx == nil {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	total := m.elapsed()
	m.mu.Lock()
	first, calls := m.first, m.calls
	m.mu.Unlock()
	if first == nil && turn.OK {
		first = &total
	}
	var firstMs *int32
	if first != nil {
		value := clampMs(*first)
		firstMs = &value
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	err := tx(saveCtx, func(q *dbgen.Queries) error {
		return q.InsertAIChatTurn(saveCtx, dbgen.InsertAIChatTurnParams{
			TenantID: turn.TenantID, StoreID: turn.StoreID, ConversationID: turn.ConversationID,
			StartedAt: pgtype.Timestamptz{Time: turn.StartedAt, Valid: true}, FirstReplyMs: firstMs, TotalMs: clampMs(total),
			ModelCalls: int32(min(calls, 1<<31-1)), Ok: turn.OK,
		})
	})
	if err != nil {
		logger.Error("ai usage: record chat turn failed", "err", err, "store_id", turn.StoreID)
	}
}

func clampMs(d time.Duration) int32 { return int32(min(d.Milliseconds(), 1<<31-1)) }
