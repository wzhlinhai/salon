package reports

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// Register 声明十一个报表读操作。
func Register(r *ops.Registry, pool *pgxpool.Pool, prices aiusage.Prices) {
	ops.Register(r, ops.Operation[BusinessReportInput, BusinessReport]{Name: "get_business_report", Summary: "查看营业日报或月报（一次完整返回当日/当月营业汇总：服务实收营业额 service_revenue、售卡充值收款 sales_revenue、现场/非现场总收款及客次单数；问今日或某日营业额直接用本工具即可，无需再查日结 get_day_close 或收款明细 list_collections）", Kind: ops.Read, Permission: perm.ReportView, AI: ops.AIDirect, Handle: getBusinessReport})
	ops.Register(r, ops.Operation[StaffReportInput, StaffReport]{Name: "get_staff_report", Summary: "查看员工业绩分析", Kind: ops.Read, Permission: perm.PerformanceView, ScopedBy: perm.PerformanceView, AI: ops.AIDirect, Handle: getStaffReport})
	ops.Register(r, ops.Operation[StaffHistoryInput, StaffHistory]{Name: "get_staff_history", Summary: "查看员工做过的项目、项目用时和服务过的顾客", Kind: ops.Read, Permission: perm.PerformanceView, AI: ops.AINone, Handle: getStaffHistory})
	ops.Register(r, ops.Operation[ItemReportInput, ItemReport]{Name: "get_item_report", Summary: "查看项目分析", Kind: ops.Read, Permission: perm.ReportView, AI: ops.AIDirect, Handle: getItemReport})
	ops.Register(r, ops.Operation[CardReportInput, CardReport]{Name: "get_card_report", Summary: "查看卡项分析", Kind: ops.Read, Permission: perm.ReportView, AI: ops.AIDirect, Handle: getCardReport})
	ops.Register(r, ops.Operation[CustomerSourceReportInput, CustomerSourceReport]{Name: "get_customer_source_report", Summary: "查看新客来源报表", Kind: ops.Read, Permission: perm.ReportView, AI: ops.AIDirect, Handle: getCustomerSourceReport})
	ops.Register(r, ops.Operation[StoredValueReportInput, StoredValueReport]{Name: "get_stored_value_report", Summary: "查看卡内余额逐日变动", Kind: ops.Read, Permission: perm.ReportView, AI: ops.AIDirect, Handle: getStoredValueReport})
	ops.Register(r, ops.Operation[CardBalanceReportInput, CardBalanceReport]{Name: "get_card_balance_report", Summary: "列出还有余额或次数的卡，按到期日从近到远", Kind: ops.Read, Permission: perm.ReportView, AlsoRequires: []ops.Permission{perm.CustomerView}, ScopedBy: perm.CustomerView, AI: ops.AIDirect, Handle: getCardBalanceReport})
	ops.Register(r, ops.Operation[UsageMetricsInput, UsageMetrics]{Name: "get_usage_metrics", Summary: "查看使用指标：草稿结果、开单到结账用时、AI 延迟和用量", Kind: ops.Read, Permission: perm.ReportView, AI: ops.AINone, Handle: getUsageMetrics(r)})
	ops.Register(r, ops.Operation[RevenueDiagnosisInput, RevenueDiagnosis]{Name: "diagnose_revenue_drop", Summary: "诊断营业额变化原因：量价拆解、项目/类别、发型师产能考勤、团购售后与客群卡池归因", Kind: ops.Read, Permission: perm.ReportView, AI: ops.AIDirect, Handle: diagnoseRevenueDrop})
	ops.Register(r, ops.Operation[AIHealthMetricsInput, AIHealthMetrics]{Name: "get_ai_health_metrics", Summary: "查看 AI 健康指标：执行漏斗、填槽命中率、工具健康、主动引擎、延迟费用与活跃告警", Kind: ops.Read, Permission: perm.ReportView, AI: ops.AINone, Handle: getAIHealthMetrics(pool, prices)})
}
