package storeai

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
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
	MemoryRecallPromptForTest          = aimemory.RecallPrompt
	MemoryNightlyPromptForTest         = aimemory.NightlyPrompt
	MemoryNightlyOrganizePromptForTest = aimemory.NightlyOrganizePrompt
	MemoryNightlyPlanPromptForTest     = aimemory.NightlyPlanPrompt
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

// 夜间整理的字节上限（#646）。
const (
	MaxNightlyBatchBytesForTest    = aimemory.MaxNightlyBatchBytes
	MaxNightlyOrganizeBytesForTest = aimemory.MaxNightlyOrganizeBytes
	MaxNightlyBytesForTest         = aimemory.MaxNightlyBytes
	MaxEvidenceBytesForTest        = aimemory.MaxEvidenceBytes
)

// SetNightlyLimitsForTest 调小一个 Runner 的夜间整理字节上限（每批、整理一次、一晚合计），让测试不用造几十万字节的记录。
func SetNightlyLimitsForTest(r *Runner, batch, organize, total int) {
	r.nightly = aimemory.NightlyLimits{Batch: batch, Organize: organize, Total: total}
}

const MaxRecordBytesForTest = aimemory.MaxRecordBytes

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

// LateArrivalDueForTest 是下一次迟到扫描的时刻。
var LateArrivalDueForTest = lateArrivalDue

// AssignRevisitForTest 直接写一位的回访，让外部测试包逐条断言锁内的检查：代码取的候选正常走不到这些拒绝。
func AssignRevisitForTest(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID, now time.Time, pick RevisitCandidate, script string) error {
	rc := &runContext{in: RunInput{TenantID: tenantID, StoreID: storeID, Now: now, Tx: func(ctx context.Context, fn func(*dbgen.Queries) error) error {
		return db.InTenant(ctx, pool, tenantID, fn)
	}}}
	if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
		var err error
		rc.businessDay, rc.rules, err = settings.CurrentRules(ctx, q, storeID, now)
		return err
	}); err != nil {
		return err
	}
	_, err := rc.assignRevisit(ctx, pick, script)
	return err
}

// EmployeeRunToolsForTest 列出员工运行发给模型的工具，和其中一执行就被当成不可用的。由工具循环执行的四个不经 rc.execute，不查。
func EmployeeRunToolsForTest(ctx context.Context, pool *pgxpool.Pool, registry *ops.Registry, caller ops.Caller, now time.Time) (offered, refused []string) {
	rc := &runContext{runner: &Runner{Registry: registry}, kind: RunEmployee, caller: caller, in: RunInput{
		TenantID: caller.TenantID, StoreID: caller.StoreID, Now: now, Inbox: dbgen.AiInbox{StaffID: &caller.StaffID},
		Tx: func(ctx context.Context, fn func(*dbgen.Queries) error) error {
			return db.InTenant(ctx, pool, caller.TenantID, fn)
		},
	}}
	for _, tool := range rc.tools() {
		offered = append(offered, tool.Name)
		if slices.Contains([]string{"read_tool_result", "compact", "delegate", "load_skill"}, tool.Name) {
			continue
		}
		if _, err := rc.execute(ctx, tool.Name, `{}`); err != nil && strings.Contains(err.Error(), "工具不存在或不可用") {
			refused = append(refused, tool.Name)
		}
	}
	return offered, refused
}
