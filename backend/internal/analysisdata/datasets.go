// Package analysisdata 是 AI 数据分析（analyze_data，ADR-0016）的后端：把本店数据导成去标识的 CSV 数据集，
// 交给隔离执行器跑 AI 写的 Python，图存进对话。每个数据集在这里写死列白名单和所需权限。
package analysisdata

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/analysis"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// WindowMonths 是营业日数据集默认导出的月数。
const WindowMonths = 24

// MaxRows 是单个数据集最多导出的行数；超过就拒绝，不静默截断。
const MaxRows = 300000

// maxRows 是实际生效的上限，线上恒等于 MaxRows；只有同包的测试支持代码（export_test.go）会临时改小，用来测超限拒绝。
var maxRows = MaxRows

// window 是一次导出的参数：本店和营业日窗口（含两端）。
type window struct {
	storeID  uuid.UUID
	from, to pgtype.Date
	limit    int32
}

// Dataset 是一个可交给 AI 分析的数据集。Columns 是列白名单：CSV 的表头就是它，行也按它的顺序取；
// 新增的数据库列不会自动带出去，要加列必须在这里和行映射里都写上。
type Dataset struct {
	// Name 是数据集名，也是交给执行器的文件名（Name + ".csv"）。
	Name string
	// Title 是给模型看的一句中文说明。
	Title string
	// Permission 是调用者至少要有的权限；StoreWide 为 true 时还要求权限是全店范围、没有时间窗口。
	Permission ops.Permission
	StoreWide  bool
	Columns    []string
	// nameCols 是员工自定义的名称列下标：导出前经 nameScrubber 清洗顾客姓名、别名、手机号并限制长度。
	nameCols []int
	rows     func(ctx context.Context, q *dbgen.Queries, w window) ([][]string, error)
}

// File 是数据集交给执行器的文件名。
func (d Dataset) File() string { return d.Name + ".csv" }

// Allowed 报告调用者能不能用这个数据集：有所需权限；需要全店范围的权限不能是只看本人，也不能有时间窗口。
func (d Dataset) Allowed(c ops.Caller) bool {
	if !c.Has(d.Permission) {
		return false
	}
	if d.StoreWide {
		g := c.Grant(d.Permission)
		return g.Scope != ops.ScopeSelf && g.WindowDays == nil
	}
	return true
}

// Datasets 返回全部数据集，按名字排序。
func Datasets() []Dataset {
	out := append([]Dataset(nil), datasets...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Available 返回调用者能用的数据集。
func Available(c ops.Caller) []Dataset {
	var out []Dataset
	for _, d := range Datasets() {
		if d.Allowed(c) {
			out = append(out, d)
		}
	}
	return out
}

// Find 按名字找数据集。
func Find(name string) (Dataset, bool) {
	for _, d := range datasets {
		if d.Name == name {
			return d, true
		}
	}
	return Dataset{}, false
}

// CSV 导出数据集：营业日窗口 [from, to]、本店。调用者要自己先用 Allowed 检查权限；q 必须是本租户的事务。
func CSV(ctx context.Context, q *dbgen.Queries, d Dataset, storeID uuid.UUID, from, to time.Time) ([]byte, error) {
	rows, err := d.rows(ctx, q, window{
		storeID: storeID, from: pgtype.Date{Time: from, Valid: true}, to: pgtype.Date{Time: to, Valid: true}, limit: int32(maxRows) + 1,
	})
	if err != nil {
		return nil, err
	}
	if len(rows) > maxRows {
		return nil, ops.Rule(fmt.Sprintf("数据集 %s 超过 %d 行，太大了，不能分析", d.Name, maxRows))
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := w.Write(d.Columns); err != nil {
		return nil, err
	}
	var scrubber *nameScrubber
	if len(d.nameCols) > 0 && len(rows) > 0 {
		var err error
		scrubber, err = newNameScrubber(ctx, q, storeID)
		if err != nil {
			return nil, err
		}
	}
	for _, row := range rows {
		if len(row) != len(d.Columns) {
			return nil, fmt.Errorf("analysis dataset %s: row has %d values, want %d columns", d.Name, len(row), len(d.Columns))
		}
		if scrubber != nil {
			for _, col := range d.nameCols {
				clean, err := scrubber.scrub(ctx, q, row[col])
				if err != nil {
					return nil, err
				}
				row[col] = clean
			}
		}
		if err := w.Write(row); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	if buf.Len() > analysis.MaxFileBytes {
		return nil, ops.Rule(fmt.Sprintf("数据集 %s 超过 %d MB，太大了，不能分析", d.Name, analysis.MaxFileBytes>>20))
	}
	return buf.Bytes(), nil
}

var datasets = []Dataset{
	{
		Name: "orders", Title: "订单（一单一行：营业日、顾客编号、状态、是否指定、开单人、结账日、作废日）",
		Permission: perm.ReportView,
		Columns: []string{"order_id", "business_date", "customer_id", "status", "gender", "designated", "backfill", "opened_by", "opened_at",
			"settled_business_date", "voided_business_date", "merged_into"},
		rows: func(ctx context.Context, q *dbgen.Queries, w window) ([][]string, error) {
			rows, err := q.AnalysisOrders(ctx, dbgen.AnalysisOrdersParams{StoreID: w.storeID, DateFrom: w.from, DateTo: w.to, RowLimit: w.limit})
			out := make([][]string, len(rows))
			for i, r := range rows {
				out[i] = []string{r.OrderID, r.BusinessDate, r.CustomerID, r.Status, r.Gender, r.Designated, r.Backfill, r.OpenedBy, r.OpenedAt,
					r.SettledBusinessDate, r.VoidedBusinessDate, r.MergedInto}
			}
			return out, err
		},
	},
	{
		Name: "order_items", Title: "订单明细（一个项目一行：项目、价格、折扣、是否已去掉）",
		Permission: perm.ReportView,
		nameCols:   []int{5}, // item_name
		Columns: []string{"order_item_id", "order_id", "business_date", "customer_id", "item_id", "item_name", "item_kind", "category_id", "price", "discount",
			"price_source", "labor_fee_amount", "labor_fee_percent", "added_at", "removed"},
		rows: func(ctx context.Context, q *dbgen.Queries, w window) ([][]string, error) {
			rows, err := q.AnalysisOrderItems(ctx, dbgen.AnalysisOrderItemsParams{StoreID: w.storeID, DateFrom: w.from, DateTo: w.to, RowLimit: w.limit})
			out := make([][]string, len(rows))
			for i, r := range rows {
				out[i] = []string{r.OrderItemID, r.OrderID, r.BusinessDate, r.CustomerID, r.ItemID, r.ItemName, r.ItemKind, r.CategoryID, r.Price, r.Discount,
					r.PriceSource, r.LaborFeeAmount, r.LaborFeePercent, r.AddedAt, r.Removed}
			}
			return out, err
		},
	},
	{
		Name: "items", Title: "项目（项目表：名称、分类、标价、时长、是否在售；不按日期截取）",
		Permission: perm.ReportView,
		nameCols:   []int{1, 4}, // name, category_name
		Columns:    []string{"item_id", "name", "kind", "category_id", "category_name", "price", "duration_minutes", "bookable", "active", "created_on"},
		rows: func(ctx context.Context, q *dbgen.Queries, w window) ([][]string, error) {
			rows, err := q.AnalysisItems(ctx, dbgen.AnalysisItemsParams{StoreID: w.storeID, RowLimit: w.limit})
			out := make([][]string, len(rows))
			for i, r := range rows {
				out[i] = []string{r.ItemID, r.Name, r.Kind, r.CategoryID, r.CategoryName, r.Price, r.DurationMinutes, r.Bookable, r.Active, r.CreatedOn}
			}
			return out, err
		},
	},
	{
		Name: "payments", Title: "支付方式（一笔支付一行：结账营业日、支付方式、金额、用的卡）",
		Permission: perm.ReportView,
		Columns:    []string{"payment_id", "order_id", "checkout_id", "business_date", "customer_id", "method", "amount", "card_id", "order_item_id"},
		rows: func(ctx context.Context, q *dbgen.Queries, w window) ([][]string, error) {
			rows, err := q.AnalysisPayments(ctx, dbgen.AnalysisPaymentsParams{StoreID: w.storeID, DateFrom: w.from, DateTo: w.to, RowLimit: w.limit})
			out := make([][]string, len(rows))
			for i, r := range rows {
				out[i] = []string{r.PaymentID, r.OrderID, r.CheckoutID, r.BusinessDate, r.CustomerID, r.Method, r.Amount, r.CardID, r.OrderItemID}
			}
			return out, err
		},
	},
	{
		Name: "performance", Title: "员工业绩（一条业绩流水一行：员工、岗位、支付方式、业绩金额和提成金额；冲正、作废、售后是负数行）",
		Permission: perm.PerformanceView, StoreWide: true,
		nameCols: []int{8}, // position_name
		Columns: []string{"entry_id", "kind", "business_date", "order_id", "order_item_id", "staff_id", "staff_name", "position_id", "position_name", "method",
			"paid_amount", "ratio", "amount", "commission_paid_amount", "commission_amount", "purchase", "is_reversal"},
		rows: func(ctx context.Context, q *dbgen.Queries, w window) ([][]string, error) {
			rows, err := q.AnalysisPerformance(ctx, dbgen.AnalysisPerformanceParams{StoreID: w.storeID, DateFrom: w.from, DateTo: w.to, RowLimit: w.limit})
			out := make([][]string, len(rows))
			for i, r := range rows {
				out[i] = []string{r.EntryID, r.Kind, r.BusinessDate, r.OrderID, r.OrderItemID, r.StaffID, r.StaffName, r.PositionID, r.PositionName, r.Method,
					r.PaidAmount, r.Ratio, r.Amount, r.CommissionPaidAmount, r.CommissionAmount, r.Purchase, r.IsReversal}
			}
			return out, err
		},
	},
	{
		Name: "staff", Title: "员工（编号、姓名、岗位、级别、是否在职；不按日期截取）",
		Permission: perm.PerformanceView, StoreWide: true,
		nameCols: []int{4, 5}, // position_name, level_name
		Columns:  []string{"staff_id", "number", "name", "position_id", "position_name", "level_name", "active"},
		rows: func(ctx context.Context, q *dbgen.Queries, w window) ([][]string, error) {
			rows, err := q.AnalysisStaff(ctx, dbgen.AnalysisStaffParams{StoreID: w.storeID, RowLimit: w.limit})
			out := make([][]string, len(rows))
			for i, r := range rows {
				out[i] = []string{r.StaffID, r.Number, r.Name, r.PositionID, r.PositionName, r.LevelName, r.Active}
			}
			return out, err
		},
	},
	{
		Name: "customers", Title: "顾客（只有编号、性别、来源、负责员工、建档日；没有姓名和联系方式；不按日期截取）",
		Permission: perm.CustomerView, StoreWide: true,
		nameCols: []int{3}, // source_name
		Columns:  []string{"customer_id", "gender", "source_id", "source_name", "responsible_staff_id", "created_on", "merged_into"},
		rows: func(ctx context.Context, q *dbgen.Queries, w window) ([][]string, error) {
			rows, err := q.AnalysisCustomers(ctx, dbgen.AnalysisCustomersParams{StoreID: w.storeID, RowLimit: w.limit})
			out := make([][]string, len(rows))
			for i, r := range rows {
				out[i] = []string{r.CustomerID, r.Gender, r.SourceID, r.SourceName, r.ResponsibleStaffID, r.CreatedOn, r.MergedInto}
			}
			return out, err
		},
	},
	{
		Name: "cards", Title: "卡（一张卡一行：顾客编号、卡种、开卡日、到期日、状态；不按日期截取）",
		Permission: perm.CustomerView, StoreWide: true,
		nameCols: []int{3}, // card_type_name
		Columns:  []string{"card_id", "customer_id", "card_type_id", "card_type_name", "card_kind", "opened_on", "expires_on", "status"},
		rows: func(ctx context.Context, q *dbgen.Queries, w window) ([][]string, error) {
			rows, err := q.AnalysisCards(ctx, dbgen.AnalysisCardsParams{StoreID: w.storeID, RowLimit: w.limit})
			out := make([][]string, len(rows))
			for i, r := range rows {
				out[i] = []string{r.CardID, r.CustomerID, r.CardTypeID, r.CardTypeName, r.CardKind, r.OpenedOn, r.ExpiresOn, r.Status}
			}
			return out, err
		},
	},
	{
		Name: "card_ledger", Title: "卡余额变动（一次变动一行：本金和赠送金的变动与变动后余额）",
		Permission: perm.CustomerView, StoreWide: true,
		Columns: []string{"ledger_id", "card_id", "customer_id", "kind", "business_date", "principal_delta", "bonus_delta", "principal_after", "bonus_after",
			"is_reversal"},
		rows: func(ctx context.Context, q *dbgen.Queries, w window) ([][]string, error) {
			rows, err := q.AnalysisCardLedger(ctx, dbgen.AnalysisCardLedgerParams{StoreID: w.storeID, DateFrom: w.from, DateTo: w.to, RowLimit: w.limit})
			out := make([][]string, len(rows))
			for i, r := range rows {
				out[i] = []string{r.LedgerID, r.CardID, r.CustomerID, r.Kind, r.BusinessDate, r.PrincipalDelta, r.BonusDelta, r.PrincipalAfter, r.BonusAfter, r.IsReversal}
			}
			return out, err
		},
	},
}
