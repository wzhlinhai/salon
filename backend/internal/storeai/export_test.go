package storeai

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// LoadSessionToolResultForTest 按后台会话的归属读一条存档的工具结果，让外部测试包断言归属条件。
func LoadSessionToolResultForTest(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID, sessionID, id uuid.UUID) (string, error) {
	archive := toolArchive{
		tx: func(ctx context.Context, fn func(*dbgen.Queries) error) error {
			return db.InTenant(ctx, pool, tenantID, fn)
		},
		tenantID: tenantID, storeID: storeID, sessionID: &sessionID,
	}
	return archive.Load(ctx, id)
}

// LoadConversationToolResultForTest 按员工对话的归属读一条存档的工具结果。
func LoadConversationToolResultForTest(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID, conversationID, id uuid.UUID) (string, error) {
	archive := toolArchive{
		tx: func(ctx context.Context, fn func(*dbgen.Queries) error) error {
			return db.InTenant(ctx, pool, tenantID, fn)
		},
		tenantID: tenantID, storeID: storeID, conversationID: &conversationID,
	}
	return archive.Load(ctx, id)
}

// 外部测试包用它们断言系统提示的固定开头。
const (
	StoreRunFixedPrompt    = storeRunFixedPrompt
	EmployeeRunFixedPrompt = employeeRunFixedPrompt
)

// AssertSharedPrefixForTest 让外部测试包复用同一个前缀断言。
var AssertSharedPrefixForTest = assertSharedPrefix

// 记忆模型的两条系统提示（召回、夜间整理）：外部测试按整条提示认出是哪一种记忆调用，不依赖提示里的具体用词。
var (
	MemoryRecallPromptForTest          = memoryRecallPrompt
	MemoryNightlyPromptForTest         = memoryNightlyPrompt
	MemoryNightlyOrganizePromptForTest = memoryNightlyOrganizePrompt
	MemoryNightlyPlanPromptForTest     = memoryNightlyPlanPrompt
)

// MCPArgsCheckForTest 返回外部工具参数检查（防护 3），让外部测试包直接断言它拒绝什么。
func MCPArgsCheckForTest(pool *pgxpool.Pool, tenantID, storeID uuid.UUID) func(ctx context.Context, texts []string) error {
	return mcpArgsCheck(func(ctx context.Context, fn func(*dbgen.Queries) error) error {
		return db.InTenant(ctx, pool, tenantID, fn)
	}, storeID)
}

// NotifyQuotaForTest 在 q 的事务里调一次额度提醒，让外部测试包并发地撞同一个对象。
func NotifyQuotaForTest(ctx context.Context, q *dbgen.Queries, now time.Time, tenantID, storeID uuid.UUID, limitYuan int, day time.Time) error {
	return notifyQuota(ctx, q, now, tenantID, storeID, &ai.DailyLimitError{LimitYuan: limitYuan, Day: day})
}

// QuotaSubjectForTest 返回某门店某营业日额度提醒的对象。
func QuotaSubjectForTest(storeID uuid.UUID, day time.Time) Subject { return quotaSubject(storeID, day) }

// StoreCallerForTest 暴露门店 AI 的调用者，测试用来确认它没有 customer.full_phone。
func StoreCallerForTest(tenantID, storeID uuid.UUID) ops.Caller {
	return storeCaller(tenantID, storeID)
}

// NoOwnerModelForTest 取没有去标识归属时包出来的模型，测试用来确认它不发请求。
func NoOwnerModelForTest(r *Runner, model ai.Model) ai.Model {
	return r.deidentify(model, RunInput{})
}

// ResolveConversationCodesForTest 按员工对话的归属调一次账本的 Resolve（没有顾客编号，只按文字里的姓名找），让外部测试包断言谁被分到代号。
func ResolveConversationCodesForTest(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID, conversationID uuid.UUID, text string) ([]ai.CustomerCode, error) {
	book := customerCodeBook{
		tx: func(ctx context.Context, fn func(*dbgen.Queries) error) error {
			return db.InTenant(ctx, pool, tenantID, fn)
		},
		tenantID: tenantID, storeID: storeID, conversationID: &conversationID,
	}
	return book.Resolve(ctx, nil, text)
}

// SetChatTracePurgeForTest 换掉对话调用过程的清理函数，返回还原函数；测试用它注入清理失败。
func SetChatTracePurgeForTest(f func(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) error) (restore func()) {
	old := chatTracePurge
	chatTracePurge = f
	return func() { chatTracePurge = old }
}

// 夜间整理的字节上限（#646）。
const (
	MaxNightlyBatchBytesForTest     = maxBatchBytes
	MaxNightlyOrganizeBytesForTest  = maxOrganizeBytes
	MaxNightlyBytesForTest          = maxNightlyBytes
	MaxEvidenceBytesForTest         = maxEvidenceBytes
	NightlyBehindAlertNightsForTest = nightlyBehindAlertNights
)

// SetNightlyLimitsForTest 调小一个 Runner 的夜间整理字节上限（每批、整理一次、一晚合计），让测试不用造几十万字节的记录。
func SetNightlyLimitsForTest(r *Runner, batch, organize, total int) {
	r.nightly = nightlyLimits{batch: batch, organize: organize, total: total}
}

const MaxRecordBytesForTest = maxRecordBytes

// AlertCheckResultForTest 让外部测试包断言告警检查会话的追加和截断。
func AlertCheckResultForTest(previous json.RawMessage, summary string) (RunResult, error) {
	return alertCheckResult(previous, summary)
}

// StaffNamesForTest 读本店员工的姓名和别名（去标识放行用的名单），让外部测试包断言门店过滤。
func StaffNamesForTest(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID) ([]string, error) {
	book := customerCodeBook{
		tx: func(ctx context.Context, fn func(*dbgen.Queries) error) error {
			return db.InTenant(ctx, pool, tenantID, fn)
		},
		tenantID: tenantID, storeID: storeID,
	}
	return book.StaffNames(ctx)
}

// ClosingDayBySubjectForTest 让外部测试包断言一天的日结还要不要跟进。
var ClosingDayBySubjectForTest = closingDayBySubject
