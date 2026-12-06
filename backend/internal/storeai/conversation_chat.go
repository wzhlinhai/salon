package storeai

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/analysisdata"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// ConversationChatDeps 是组一次员工对话要换的依赖：线上从收件箱事件里取，评测从夹具里取。
// 护栏、计划和记忆说明、额外工具、存档、压缩的过滤等都由 NewConversationChat 固定，线上和评测一样。
type ConversationChatDeps struct {
	Registry *ops.Registry
	// Model 是对话用的模型；SubRunModel 是 delegate 子运行用的模型（nil 表示用对话本身的）。
	Model, SubRunModel ai.Model
	// Now 是这次对话的时刻；Tx 在本租户的事务里执行，存档、子运行、记忆工具和营业日都用它。
	Now                     func() time.Time
	Tx                      func(ctx context.Context, fn func(q *dbgen.Queries) error) error
	TenantID, StoreID       uuid.UUID
	ConversationID, InboxID uuid.UUID
	RunID                   string
	// EventID 是触发这次对话的收件箱事件，记忆版本记它作来源；评测没有，为 nil。
	EventID    *uuid.UUID
	Rules      settings.Rules
	Cost       func(model string, usage *ai.Usage) (int64, bool)
	Clock      func() time.Time
	Record     ai.CallRecorder
	Stream     ai.StreamFunc
	Compaction ai.CompactConfig
	Sleep      func(ctx context.Context, d time.Duration) error
	// MCP 为 nil 表示没配外部工具（线上没配置时也是 nil；评测不配）。
	MCP      *ai.MCP
	Memory   AlwaysMemory
	Recalled string
	// Analysis 是数据分析执行器（#556，ADR-0016）；nil 表示没配执行器，对话里没有 analyze_data 工具。
	Analysis analysisdata.Executor
	// NoPlan 和 NoDelegate 只给评测做对照实验：NoPlan 不给计划说明和 plan_update 工具，NoDelegate 不给 delegate 工具。
	// 零值（线上和评测默认）两样都给；线上的 runConversation 不设。
	NoPlan, NoDelegate bool
}

// NewConversationChat 组员工对话：线上的 runConversation 和对话评测都调它，评测因此和线上用同一套护栏、
// 计划和记忆说明、额外工具（含记忆工具）、存档和子运行；两边只换模型、数据库、记录器、时钟。
func NewConversationChat(d ConversationChatDeps) *ai.Chat {
	conversationGuard := ai.GuardConfig{
		Margin: time.Duration(d.Rules.AIWrapUpMarginSeconds()) * time.Second,
		Budget: int64(d.Rules.AIBudgetConversationCents()) * aiusage.CostPerCent, Cost: d.Cost, Clock: d.Clock,
		ReadOnly: func(name string) bool { return name == "memory_list" || name == "memory_read" },
		Mutates:  func(name string) bool { return name == "memory_write" || name == "memory_delete" },
	}
	subRunGuard := ai.GuardConfig{Budget: int64(d.Rules.AIBudgetSubRunCents()) * aiusage.CostPerCent, Cost: d.Cost, Clock: d.Clock}
	conversationID := d.ConversationID
	tools, guide := conversationExtraTools, planGuidePrompt+memoryGuidePrompt
	if d.NoPlan {
		tools, guide = memoryTools, memoryGuidePrompt
	}
	var runID uuid.UUID
	if d.EventID != nil {
		runID = *d.EventID
	}
	extension := ai.Extension{
		Tools: tools, Guide: guide, Memory: formatMemory(d.Memory), Recalled: d.Recalled,
		Call: conversationToolCall(conversationID, d.RunID, memoryTool{tx: d.Tx, inboxID: d.InboxID, now: d.Now(), eventID: d.EventID}.call),
	}
	if d.Analysis != nil {
		extension.Analyzer = analysisdata.New(analysisdata.Config{
			Exec: d.Analysis, Tx: d.Tx, TenantID: d.TenantID, StoreID: d.StoreID, ConversationID: conversationID, RunID: runID, Now: d.Now,
		})
	}
	chat := ai.NewChat(d.Registry, func() ai.Model { return d.Model }, d.Now,
		func(ctx context.Context, caller ops.Caller, now time.Time) (time.Time, error) {
			var day time.Time
			err := d.Tx(ctx, func(q *dbgen.Queries) error {
				var err error
				day, err = settings.BusinessDate(ctx, q, caller.StoreID, now)
				return err
			})
			return day, err
		}).WithCallRecorder(d.Record).WithStream(d.Stream).WithCompaction(d.Compaction).WithSleep(d.Sleep).WithRequestFilter(conversationRequest).
		WithArchive(toolArchive{tx: d.Tx, tenantID: d.TenantID, storeID: d.StoreID, conversationID: &conversationID, now: d.Now()}).
		WithDelegate(d.SubRunModel, subRunStore{tx: d.Tx, tenantID: d.TenantID, storeID: d.StoreID, conversationID: &conversationID, now: d.Now()}).
		WithMCP(d.MCP, mcpArgsCheck(d.Tx, d.StoreID)).WithExtension(extension)
	if d.NoDelegate {
		chat.WithoutDelegate()
	}
	return chat.WithGuard(conversationGuard, subRunGuard)
}
