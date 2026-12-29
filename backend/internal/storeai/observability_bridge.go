package storeai

import (
	"context"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aibrowse"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

// #716：storeai 侧只保留很薄的接入回调：把运行数据交给 storeobs.Observer，再把结果转回 RunResult；
// 告警检查、抽样、在线评测、对话调用过程都在 internal/storeobs 里，不反向 import storeai。

// runAIAlerts 是 ai_alerts 运行种类的 handler：经 Observer 回调做告警检查；Observer 未配置时仍按旧行为做（告警不需要外部依赖，
// 工具目录、花费上限和 Webhook 为空；旧 runAIAlerts 在零值 Runner 下同样可跑）。返回的会话内容/状态与旧一致。
func (r *Runner) runAIAlerts(ctx context.Context, in RunInput) (RunResult, error) {
	obs := r.Observer
	result, err := obs.RunAlertCheck(ctx, storeobs.AlertCheckInput{
		RunInput: storeobs.RunInput{
			TenantID: in.TenantID, StoreID: in.StoreID, Now: in.Now,
			SessionMessages: in.Session.Messages, Events: in.Events, Tx: in.Tx, ReadTx: in.ReadTx,
		},
		Limit: r.Limit, KnownTools: r.alertToolCatalogue(), Logger: r.logger(),
	})
	if err != nil {
		return RunResult{}, err
	}
	return RunResult{Messages: result.Messages, Status: result.Status}, nil
}

// chatTraceWithOnlineEval 返回对话追踪：先按原样写 ai_chat_traces（成功/失败都存、存失败只记日志），轮次结束再经 Observer 非阻塞触发在线抽样评测（#716）。
func (r *Runner) chatTraceWithOnlineEval(ctx context.Context, in RunInput, conversationID uuid.UUID) ai.TraceFunc {
	base := r.chatTrace(in, conversationID)
	obs := r.Observer
	traceID := storeobs.TraceIDFromContext(ctx)
	return func(traceCtx context.Context, messages []ai.Message, runErr error) {
		base(traceCtx, messages, runErr)
		if obs == nil {
			return
		}
		obs.ChatTurn(traceCtx, storeobs.ChatTurn{
			TenantID: in.TenantID, StoreID: in.StoreID, Now: in.Now, TraceID: traceID, ConversationID: conversationID,
			Messages: messages, RunErr: runErr, ContextWindow: r.Compaction.Window,
		})
	}
}

// aiAlertEvent / allAIAlertEvents 供 storeai 调度识别每小时 AI 告警检查周期事件。
func aiAlertEvent(event dbgen.AiInboxEvent) bool {
	return event.Kind == EventPeriodicDue && storeobs.IsAlertCheckEvent(event)
}

func allAIAlertEvents(events []dbgen.AiInboxEvent) bool {
	return inboxevent.AllEventsMatch(events, aiAlertEvent)
}

// alertToolCatalogue 是工具报错告警承认的工具名（#711 工具能力表 + 注册表/MCP）：告警检查交给 storeobs 时作为已知工具名单数据传入，
// storeobs 不 import storeai（#716）。模型自己编出来的名字不在里面，不能变成可无限新增的告警指标。
func (r *Runner) alertToolCatalogue() map[string]bool {
	names := map[string]bool{}
	if r.Registry != nil {
		for _, op := range r.Registry.Operations() {
			names[op.Name] = true
		}
	}
	// 运行时内置工具与循环/外部工具由工具能力表 builtinTools（#711）的 alert 属性统一声明。
	for _, spec := range builtinTools {
		if spec.alert {
			names[spec.toolName()] = true
		}
	}
	for _, name := range []string{ai.ToolSearchName, ai.AnalyzeDataName, aibrowse.OpenName, aibrowse.ReadName, aibrowse.ClickName, aibrowse.BackName} {
		names[name] = true
	}
	for _, name := range r.MCP.Names() {
		names[name] = true
	}
	return names
}
