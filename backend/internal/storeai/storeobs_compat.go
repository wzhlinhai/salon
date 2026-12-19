package storeai

import (
	"context"
	"github.com/google/uuid"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
	"time"
)

// #716：可观测与评测已搬进 internal/storeobs；下面保留原 storeai 导出名的别名，旧调用方/测试（不改期望值）照旧可用。
const (
	AIAlertCheck                 = storeobs.AIAlertCheck
	SubjectAIAlertCheck          = storeobs.SubjectAIAlertCheck
	SubjectAIAlert               = storeobs.SubjectAIAlert
	AlertWebhookURLEnv           = storeobs.AlertWebhookURLEnv
	AlertWebhookSecretEnv        = storeobs.AlertWebhookSecretEnv
	AlertWebhookSignatureHeader  = storeobs.AlertWebhookSignatureHeader
	AIOnlineEvalSampleRateEnv    = storeobs.AIOnlineEvalSampleRateEnv
	AIOnlineEvalDailyCapEnv      = storeobs.AIOnlineEvalDailyCapEnv
	AIOnlineEvalJudgeEnabledEnv  = storeobs.AIOnlineEvalJudgeEnabledEnv
	AIOnlineEvalJudgeModelEnv    = storeobs.AIOnlineEvalJudgeModelEnv
	LangfuseHostEnv              = storeobs.LangfuseHostEnv
	OnlineEvalSourceChat         = storeobs.OnlineEvalSourceChat
	OnlineEvalSourceStoreRun     = storeobs.OnlineEvalSourceStoreRun
	OnlineEvalSourceStaffRun     = storeobs.OnlineEvalSourceStaffRun
	OnlineEvalJudgeSkipped       = storeobs.OnlineEvalJudgeSkipped
	OnlineEvalJudgeOK            = storeobs.OnlineEvalJudgeOK
	OnlineEvalJudgeError         = storeobs.OnlineEvalJudgeError
	SampleSignalToolError        = storeobs.SampleSignalToolError
	SampleSignalDraftRejected    = storeobs.SampleSignalDraftRejected
	SampleSignalStaffWords       = storeobs.SampleSignalStaffWords
	nightlyBehindAlertNights     = storeobs.NightlyBehindAlertNights
	EvalSampleDailyMax           = storeobs.EvalSampleDailyMax
	SampleSourceChatTurn         = storeobs.SampleSourceChatTurn
	SampleSourceRun              = storeobs.SampleSourceRun
	SetupRejectFixtureAftersale  = storeobs.SetupRejectFixtureAftersale
	SetupApproveFixtureAftersale = storeobs.SetupApproveFixtureAftersale
	SetupApproveFixtureRefund    = storeobs.SetupApproveFixtureRefund
	SetupSeedTrendWeeks          = storeobs.SetupSeedTrendWeeks
)

type (
	Observer                = storeobs.Observer
	AlertCheckInput         = storeobs.AlertCheckInput
	ObserverAlertCheckInput = storeobs.AlertCheckInput
	AlertWebhook            = storeobs.AlertWebhook
	AlertWebhookPayload     = storeobs.AlertWebhookPayload
	OnlineEvaluator         = storeobs.OnlineEvaluator
	OnlineEvalConfig        = storeobs.OnlineEvalConfig
	OnlineEvalTrajectory    = storeobs.OnlineEvalTrajectory
	OnlineEvalJob           = storeobs.OnlineEvalJob
	OnlineEvalTxFunc        = storeobs.OnlineEvalTxFunc
	OnlineScoreSink         = storeobs.OnlineScoreSink
	OnlineScore             = storeobs.OnlineScore
	LangfuseScoreSink       = storeobs.LangfuseScoreSink
	ClassifierCase          = storeobs.ClassifierCase
	ClassifierCaseObject    = storeobs.ClassifierCaseObject
	ClassifierCaseReminder  = storeobs.ClassifierCaseReminder
	ClassifierSuite         = storeobs.ClassifierSuite
	AgentCase               = storeobs.AgentCase
	AgentCaseEvent          = storeobs.AgentCaseEvent
	AgentCaseReminder       = storeobs.AgentCaseReminder
	AgentExpectedCall       = storeobs.AgentExpectedCall
	AgentSuite              = storeobs.AgentSuite
	AISkillStatsInput       = storeobs.AISkillStatsInput
	AISkillOutcomes         = storeobs.AISkillOutcomes
	AISkillStat             = storeobs.AISkillStat
	AISkillBaseline         = storeobs.AISkillBaseline
	AISkillStats            = storeobs.AISkillStats
	ListAIChatTurnsInput    = storeobs.ListAIChatTurnsInput
	AIChatTurn              = storeobs.AIChatTurn
	AIChatTurnList          = storeobs.AIChatTurnList
	GetAIChatTurnInput      = storeobs.GetAIChatTurnInput
	AIChatTraceStep         = storeobs.AIChatTraceStep
	AIChatTurnDetail        = storeobs.AIChatTurnDetail
)

var (
	ErrAlertWebhookCircuitOpen  = storeobs.ErrAlertWebhookCircuitOpen
	NewAlertWebhook             = storeobs.NewAlertWebhook
	NewAlertWebhookFromEnv      = storeobs.NewAlertWebhookFromEnv
	SignAlertWebhook            = storeobs.SignAlertWebhook
	OnlineEvalConfigFromEnv     = storeobs.OnlineEvalConfigFromEnv
	NewOnlineEvaluator          = storeobs.NewOnlineEvaluator
	NewOnlineEvaluatorWithTx    = storeobs.NewOnlineEvaluatorWithTx
	AnalyzeOnlineTrajectory     = storeobs.AnalyzeOnlineTrajectory
	NewLangfuseScoreSink        = storeobs.NewLangfuseScoreSink
	NewLangfuseScoreSinkFromEnv = storeobs.NewLangfuseScoreSinkFromEnv
	SampleEvalCases             = storeobs.SampleEvalCases
	LoadClassifierSuite         = storeobs.LoadClassifierSuite
	LoadAgentSuite              = storeobs.LoadAgentSuite
	AgentSetups                 = storeobs.AgentSetups
)

// RegisterRuns 除原运行记录外，技能统计（ai_skill_stats）与员工对话调用过程两个操作由 storeobs 注册；#716 保持操作名、权限、行为不变。
func registerObservabilityOps(r *ops.Registry) {
	storeobs.RegisterOps(r)
}

// aiAlertEvent / allAIAlertEvents 原在 alerts.go；搬运后告警检查的事件识别仍由 storeai 调度用（#716 行为不变）。
func aiAlertEvent(event dbgen.AiInboxEvent) bool {
	return event.Kind == EventPeriodicDue && storeobs.IsAlertCheckEvent(event)
}

func allAIAlertEvents(events []dbgen.AiInboxEvent) bool { return allEventsMatch(events, aiAlertEvent) }

// alignAIAlertTimerCompat 是定时器对齐的回调（#716）：告警包搬去 storeobs 后，storeai 每轮仍按原时刻对齐每小时检查定时器。
func alignAIAlertTimerCompat(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (int64, error) {
	return storeobs.AlignAIAlertTimer(ctx, q, storeID, now)
}
