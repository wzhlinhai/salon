package storeai

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aibrowse"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/analysisdata"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// ConversationChatDeps 是组一次员工对话要换的依赖：线上从收件箱事件里取，评测从夹具里取。
// 护栏、计划和记忆说明、额外工具、存档、压缩的过滤等都由 NewConversationChat 固定，线上和评测一样。
type ConversationChatDeps struct {
	Registry *ops.Registry
	Model    ai.Model
	// Now 是这次对话的时刻；Tx 在本租户的事务里执行，存档、记忆工具和营业日都用它。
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
	ToolRecord ai.ToolCallRecorder
	Stream     ai.StreamFunc
	Compaction ai.CompactConfig
	Sleep      func(ctx context.Context, d time.Duration) error
	// MCP 为 nil 表示没配外部工具（线上没配置时也是 nil；评测不配）。
	MCP      *ai.MCP
	Memory   aimemory.AlwaysMemory
	Recalled string
	// Analysis 是数据分析执行器（#556，ADR-0016）；nil 表示没配执行器，对话里没有 analyze_data 工具。
	Analysis analysisdata.Executor
	// Browse 是商家后台只读浏览（#560，ADR-0017）：Platforms 为 nil 或 BrowseConnected 为空（门店没有已连接的平台）时对话里没有 browse_* 工具。
	// BrowseConnected 由调用方在这次运行开始时查好；BrowseGap 是跨运行共享的翻页间隔记录，nil 只在本次运行内隔开；BrowseClock、BrowseSleep 量和等两次翻页的间隔，nil 用真实时钟，测试注入假的。
	Browse          aibrowse.Platforms
	BrowseConnected []platformconn.Platform
	BrowseGap       *aibrowse.Gap
	BrowseClock     func() time.Time
	BrowseSleep     func(ctx context.Context, d time.Duration) error
	// Off 是要关掉的可关约束（ai.ConstraintsOff，#577）：线上取自 AI_CONSTRAINTS_OFF，评测取自 --off；nil（默认）全开。
	Off ai.ConstraintsOff
	// Classifier 是直接执行（ADR-0014）用的分类器：非 nil 时员工对话里名单内的低风险操作在分类器放行、门店开关开着时直接办，
	// 其余起草；nil 表示这个对话不直接执行、一律起草（评测和测试默认）。
	Classifier aidirect.Classifier
	// EscalateStaffID 非空时开放零自由文字的 escalate_to_store 工具（仅线上员工对话设置，不影响离线评测指纹）。
	EscalateStaffID uuid.UUID
	// EnableKnowledgeSearch 为 true 时附加只读的 search_knowledge 工具（仅线上员工对话或显式测试开启，
	// 保持 ai/eval 的基础 PromptFingerprint 和 baseline.cassette.json 100% 兼容）。
	EnableKnowledgeSearch bool
	// ExtraSkills 是本店已由老板批准生效的门店流程；为空时不注入动态目录块。
	ExtraSkills []ai.Skill
	// SkillProposalStaffID 非空时开放 propose_store_skill 工具（仅线上员工对话或显式测试开启，
	// 只写 pending 队列绝不自动生效，保持离线评测指纹不变）。
	SkillProposalStaffID uuid.UUID
	// TaskStaffID 非空时开放 my_tasks 工具（员工给自己定定时任务）；定时任务触发的运行和离线评测不设。
	TaskStaffID uuid.UUID
}

// NewConversationChat 组员工对话：线上的 runConversation 和对话评测都调它，评测因此和线上用同一套护栏、
// 计划和记忆说明、额外工具（含记忆工具）、存档；两边只换模型、数据库、记录器、时钟。
func NewConversationChat(d ConversationChatDeps) *ai.Chat {
	conversationGuard := ai.GuardConfig{
		Margin: time.Duration(d.Rules.AIWrapUpMarginSeconds()) * time.Second,
		Budget: int64(d.Rules.AIBudgetConversationCents()) * aiusage.CostPerCent, Cost: d.Cost, Clock: d.Clock,
		ReadOnly: func(name string) bool {
			return name == "memory_list" || name == "memory_read" || name == aimemory.SearchKnowledgeName
		},
		Mutates: func(name string) bool {
			return name == "memory_write" || name == "memory_delete" || name == ProposeStoreSkillToolName || name == myTasksName
		},
	}
	conversationID := d.ConversationID
	tools, guide := conversationTools(d.Off), conversationGuide(d.Off)
	var runID uuid.UUID
	if d.EventID != nil {
		runID = *d.EventID
	}
	toolCall := conversationToolCall(conversationID, d.RunID, aimemory.NewTool(d.Tx, d.InboxID, d.Now(), d.EventID).Call)
	if d.EnableKnowledgeSearch && d.Tx != nil {
		tools = append(append([]ops.Tool(nil), tools...), aimemory.SearchKnowledgeTool())
	}
	if d.EscalateStaffID != uuid.Nil && d.Tx != nil {
		tools = append(append([]ops.Tool(nil), tools...), escalateToStoreTool)
		esc := escalationTool{
			tx: d.Tx, tenantID: d.TenantID, storeID: d.StoreID,
			staffID: d.EscalateStaffID, conversationID: conversationID, now: d.Now(),
		}
		baseCall := toolCall
		toolCall = func(ctx context.Context, name, args string) (json.RawMessage, error) {
			if name == escalateToStoreName {
				return esc.call(ctx, args)
			}
			return baseCall(ctx, name, args)
		}
	}
	if d.SkillProposalStaffID != uuid.Nil && d.Tx != nil {
		tools = append(append([]ops.Tool(nil), tools...), proposeStoreSkillTool)
		prop := skillProposalTool{
			tx: d.Tx, tenantID: d.TenantID, storeID: d.StoreID,
			staffID: d.SkillProposalStaffID, now: d.Now(),
		}
		baseCall := toolCall
		toolCall = func(ctx context.Context, name, args string) (json.RawMessage, error) {
			if name == ProposeStoreSkillToolName {
				return prop.call(ctx, args)
			}
			return baseCall(ctx, name, args)
		}
	}
	if d.TaskStaffID != uuid.Nil && d.Tx != nil {
		tools = append(append([]ops.Tool(nil), tools...), myTasksTool)
		own := staffTaskTool{tx: d.Tx, tenantID: d.TenantID, storeID: d.StoreID, staffID: d.TaskStaffID, now: d.Now()}
		baseCall := toolCall
		toolCall = func(ctx context.Context, name, args string) (json.RawMessage, error) {
			if name == myTasksName {
				return own.call(ctx, args)
			}
			return baseCall(ctx, name, args)
		}
	}
	extension := ai.Extension{
		Tools: tools, Guide: guide, Memory: aimemory.FormatMemory(d.Memory), Recalled: d.Recalled,
		Call: toolCall, ExtraSkills: d.ExtraSkills,
	}
	if d.Classifier != nil {
		extension.Direct = &aidirect.Executor{
			Registry: d.Registry, Rules: d.Rules, Classify: d.Classifier, ConversationID: conversationID, RunID: d.EventID, Now: d.Now,
			Publish: func(view aidirect.ActionView) {
				aiconversations.NewTurnStream(conversationID, d.RunID).Action(view)
			},
		}
	}
	if d.Analysis != nil {
		extension.Analyzer = analysisdata.New(analysisdata.Config{
			Exec: d.Analysis, Tx: d.Tx, TenantID: d.TenantID, StoreID: d.StoreID, ConversationID: conversationID, RunID: runID, Now: d.Now,
		})
	}
	if run := aibrowse.New(aibrowse.Config{
		Platforms: d.Browse, Connected: d.BrowseConnected, TenantID: d.TenantID, StoreID: d.StoreID, Tx: d.Tx, Now: d.Now,
		DailyPages: d.Rules.AIBrowseDailyPages(), Check: mcpArgsCheck(d.Tx, d.StoreID), Clock: d.BrowseClock, Sleep: d.BrowseSleep, Gap: d.BrowseGap,
	}); run != nil {
		extension.Browser = run
	}
	var convID *uuid.UUID
	if conversationID != uuid.Nil {
		id := conversationID
		convID = &id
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
		}).WithCallRecorder(d.Record).WithToolRecorder(d.ToolRecord, convID).WithStream(d.Stream).WithCompaction(d.Compaction).WithSleep(d.Sleep).WithRequestFilter(conversationRequest).WithAuthorization(aiconversations.StaffSpoke).
		WithArchive(toolArchive{tx: d.Tx, tenantID: d.TenantID, storeID: d.StoreID, conversationID: &conversationID, now: d.Now()}).
		WithMCP(d.MCP, mcpArgsCheck(d.Tx, d.StoreID)).WithExtension(extension).WithRunID(runID)
	return chat.WithConstraintsOff(d.Off).WithGuard(conversationGuard)
}

// conversationTools 是员工对话的扩展工具：记忆工具，加上计划清单（plan 约束被关时没有）。
func conversationTools(off ai.ConstraintsOff) []ops.Tool {
	if off.Has(ai.ConstraintPlan) {
		return aimemory.Tools()
	}
	return conversationExtraTools
}

// conversationGuide 是员工对话系统提示里跟在固定说明后的附加说明：计划说明（plan 约束被关时没有）加记忆说明。
func conversationGuide(off ai.ConstraintsOff) string {
	if off.Has(ai.ConstraintPlan) {
		return aimemory.GuidePrompt
	}
	return planGuidePrompt + aimemory.GuidePrompt
}
