// Package storeobs 是门店 AI 的可观测与评测部分（#716）：在线抽样评测、评测用例集、告警检查、技能使用统计、对话调用过程。
// 它不 import storeai：核心运行通过 Observer 回调和运行数据把消息、事件与事务交进来，storeai 只 import 它。
package storeobs

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// TxFunc 在租户隔离事务里执行数据库访问（同 storeai.RunInput.Tx）。
type TxFunc func(ctx context.Context, fn func(*dbgen.Queries) error) error

// ReadTxFunc 在只读隔离事务（SET LOCAL ROLE salon_app + app.tenant_id）里执行（同 storeai.RunInput.ReadTx）。
type ReadTxFunc func(ctx context.Context, fn func(tx pgx.Tx) error) error

// RunInput 是观测所需的运行数据：不依赖 storeai 的 RunInput/RunResult；由 storeai 的运行回调填入。
type RunInput struct {
	TenantID uuid.UUID
	StoreID  uuid.UUID
	Now      time.Time
	// SessionMessages 是会话已有的消息（告警检查按原结果追加，只留最近 alertHistoryMax 条）。
	SessionMessages json.RawMessage
	// Events 是本批收件箱事件（告警检查看是否全是 AI 告警检查周期事件）。
	Events []dbgen.AiInboxEvent
	// CompactionWindow 是上下文压缩窗口（在线评测算轨迹指标用）。
	CompactionWindow int
	Tx               TxFunc
	ReadTx           ReadTxFunc
}

// ChatTurn 是一次员工对话轮次要交给在线评测的数据。
type ChatTurn struct {
	TenantID       uuid.UUID
	StoreID        uuid.UUID
	Now            time.Time
	TraceID        string
	ConversationID uuid.UUID
	Messages       []ai.Message
	ContextWindow  int
	RunErr         error
	// Trace 是先把调用过程写进 ai_chat_traces 的回调（由 storeai 提供，存失败只记日志）；可为 nil。
	Trace ai.TraceFunc
}

// RunOutcome 是后台运行（门店/员工）结束后交给在线评测的数据。
type RunOutcome struct {
	TenantID      uuid.UUID
	StoreID       uuid.UUID
	Now           time.Time
	BusinessDate  time.Time
	TraceID       string
	StoreRun      bool
	Messages      []ai.Message
	ContextWindow int
}

// AlertCheckInput 是一次 AI 告警检查运行的全部输入。
type AlertCheckInput struct {
	RunInput
	// Limit 是每日 AI 花费上限检查（nil 表示不检查）。
	Limit *aiusage.Limiter
	// KnownTools 是本次运行可用的已登记工具名（由 storeai 从 #711 工具能力表 + 注册表/MCP 给出）。
	KnownTools map[string]bool
	// Logger 记录告警检查/抽样的日志；nil 用 slog.Default()。
	Logger *slog.Logger
}

// AlertCheckResult 是告警检查写回的会话 messages 与状态（storeai 运行时包成自己的 RunResult）。
type AlertCheckResult struct {
	Messages json.RawMessage
	Status   string
}

// Observer 是可观测/评测的接入点：storeai.Runner 只持有一个 *Observer（取代 OnlineEval、AlertWebhook 两个字段和 5 个 Runner 方法）。
type Observer struct {
	// AlertWebhook 是可选的外部运维告警 Webhook 推送器；nil 表示不推送。
	AlertWebhook *AlertWebhook
	// OnlineEval 是可选的异步在线抽样评测器；nil 表示关闭。
	OnlineEval *OnlineEvaluator
	// KnownTools 返回本次运行的已登记工具名（告警工具报错率白名单）；nil 表示没有目录。
	KnownTools func() map[string]bool
	// Logger 是可观测功能的日志；nil 用 slog.Default()。
	Logger *slog.Logger
}

func (o *Observer) logger() *slog.Logger {
	if o != nil && o.Logger != nil {
		return o.Logger
	}
	return slog.Default()
}

// ChatTurn 在一次员工对话轮次结束（成功、失败、中止）时调用：先写调用过程（storeai 的 Trace 回调写 AI 表），再非阻塞触发在线抽样评测。
func (o *Observer) ChatTurn(ctx context.Context, turn ChatTurn) {
	if turn.Trace != nil {
		turn.Trace(ctx, turn.Messages, turn.RunErr)
	}
	if o == nil || o.OnlineEval == nil {
		return
	}
	o.OnlineEval.SampleAndEnqueue(OnlineEvalJob{
		TenantID: turn.TenantID, StoreID: turn.StoreID, Now: turn.Now, TraceID: turn.TraceID,
		Source: OnlineEvalSourceChat, Messages: turn.Messages, ContextWindow: turn.ContextWindow,
	})
}

// RunOutcome 在一次后台运行（门店/员工）结束后调用：非阻塞触发在线抽样评测。
func (o *Observer) RunOutcome(ctx context.Context, out RunOutcome) {
	if o == nil || o.OnlineEval == nil {
		return
	}
	source := OnlineEvalSourceStaffRun
	if out.StoreRun {
		source = OnlineEvalSourceStoreRun
	}
	o.OnlineEval.SampleAndEnqueue(OnlineEvalJob{
		TenantID: out.TenantID, StoreID: out.StoreID, BusinessDate: out.BusinessDate, Now: out.Now, TraceID: out.TraceID,
		Source: source, Messages: out.Messages, ContextWindow: out.ContextWindow,
	})
}
