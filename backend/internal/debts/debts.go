package debts

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/closingguard"
	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// Register 声明欠款查询、还款、历史欠款登记和对账操作。
func Register(r *ops.Registry) {
	ops.Register(r, ops.Operation[ListCustomerDebtsInput, CustomerDebtList]{Name: "list_customer_debts", Summary: "查看顾客逐笔欠款和还款", Kind: ops.Read, Permission: perm.CustomerView, AI: ops.AIDirect, Handle: listCustomerDebts})
	ops.Register(r, ops.Operation[RepayDebtInput, Debt]{Name: "repay_debt", Summary: "偿还一笔欠款的全部或部分", Kind: ops.Write, Permission: perm.PaymentCollect, AI: ops.AIDraft, HighRisk: true, Preview: previewRepayDebt, Handle: repayDebt})
	ops.Register(r, ops.Operation[RegisterHistoricalDebtInput, Debt]{Name: "register_historical_debt", Summary: "登记不关联单的历史欠款", Kind: ops.Write, Permission: perm.DataImportExport, AI: ops.AIDraft, HighRisk: true, Preview: previewRegisterHistoricalDebt, Handle: func(ctx context.Context, env ops.Env, in *RegisterHistoricalDebtInput) (*Debt, error) {
		return RegisterHistoricalDebt(ctx, env, in)
	}})
	ops.Register(r, ops.Operation[DebtSummaryInput, Summary]{Name: "debt_summary", Summary: "本店挂账、历史欠款、已还及未还对账", Kind: ops.Read, Permission: perm.ReportView, AI: ops.AIDirect, Handle: debtSummary})
	ops.Register(r, ops.Operation[OutstandingDebtsInput, OutstandingDebtList]{Name: "list_outstanding_debts", Summary: "列出本店还没还清的欠款，按欠款日期从早到晚", Kind: ops.Read, Permission: perm.ReportView, AlsoRequires: []ops.Permission{perm.CustomerView}, ScopedBy: perm.CustomerView, AI: ops.AIDirect, Handle: listOutstandingDebts})
}

// RecordOrderDebt 在调用者事务中为单上的一笔挂账登记欠款。
func RecordOrderDebt(ctx context.Context, env ops.Env, customerID, orderID, paymentID uuid.UUID, amount money.Amount, day time.Time) error {
	_, err := env.Q.CreateDebt(ctx, dbgen.CreateDebtParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, CustomerID: customerID, OrderID: &orderID, OrderPaymentID: &paymentID, Amount: amount, BusinessDate: pgtype.Date{Time: day, Valid: true}, RecordedBy: env.Caller.StaffID})
	return err
}

// checkHistoricalDate 检查历史欠款的金额和日期，返回欠款日期，执行和草稿预览共用。
func checkHistoricalDate(ctx context.Context, env ops.Env, in *RegisterHistoricalDebtInput) (time.Time, error) {
	if in.Amount.Cmp(money.Amount{}) <= 0 {
		return time.Time{}, ops.Rule("欠款金额须大于零")
	}
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return time.Time{}, err
	}
	incurred, err := time.Parse(time.DateOnly, in.IncurredOn)
	if err != nil {
		// rule-untested: RegisterHistoricalDebtInput.IncurredOn 的 schema format=date 在调用前用 time.DateOnly 校验
		return time.Time{}, ops.Rule("欠款日期无效")
	}
	if incurred.Format(time.DateOnly) > day.Format(time.DateOnly) {
		return time.Time{}, ops.Rule("欠款日期不能晚于今天")
	}
	return incurred, nil
}

// RegisterHistoricalDebt 在调用者事务中校验并登记历史欠款，供操作和导入复用。
func RegisterHistoricalDebt(ctx context.Context, env ops.Env, in *RegisterHistoricalDebtInput) (*Debt, error) {
	incurred, err := checkHistoricalDate(ctx, env, in)
	if err != nil {
		return nil, err
	}
	if err := closingguard.Guard(ctx, env.Q, env.Caller.StoreID, incurred); err != nil {
		return nil, err
	}
	if _, err := customers.LockReference(ctx, env, in.CustomerID); err != nil {
		return nil, rowError(err)
	}
	row, err := env.Q.CreateDebt(ctx, dbgen.CreateDebtParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, CustomerID: in.CustomerID, Amount: in.Amount, BusinessDate: pgtype.Date{Time: incurred, Valid: true}, Note: in.Note, RecordedBy: env.Caller.StaffID})
	if err != nil {
		return nil, err
	}
	out, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	if err := audit.Record(ctx, env, "register_historical_debt", audit.DebtTarget(row.ID, row.CustomerID), nil, out); err != nil {
		return nil, err
	}
	return out, nil
}

func rowError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ops.ErrNotFound
	}
	return err
}

func listCustomerDebts(ctx context.Context, env ops.Env, in *ListCustomerDebtsInput) (*CustomerDebtList, error) {
	if err := customers.CheckViewable(ctx, env, in.CustomerID); err != nil {
		return nil, err
	}
	rows, err := env.Q.ListCustomerDebts(ctx, dbgen.ListCustomerDebtsParams{StoreID: env.Caller.StoreID, CustomerID: in.CustomerID})
	if err != nil {
		return nil, err
	}
	items, err := views(ctx, env, rows)
	if err != nil {
		return nil, err
	}
	out := &CustomerDebtList{Items: []Debt{}}
	var amount, repaid, outstanding money.Total
	for _, d := range items {
		if in.OutstandingOnly && d.Outstanding.Cmp(money.Amount{}) == 0 {
			continue
		}
		out.Items = append(out.Items, d)
		if d.Status == "voided" {
			continue
		}
		amount = amount.AddProduct(d.Amount, 1)
		repaid = repaid.AddProduct(d.Repaid, 1)
		outstanding = outstanding.AddProduct(d.Outstanding, 1)
	}
	out.Totals = Totals{Amount: amount.Format(), Repaid: repaid.Format(), Outstanding: outstanding.Format()}
	return out, nil
}

func listOutstandingDebts(ctx context.Context, env ops.Env, _ *OutstandingDebtsInput) (*OutstandingDebtList, error) {
	rows, err := env.Q.ListOutstandingDebts(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	out := &OutstandingDebtList{Items: []OutstandingDebt{}}
	if len(rows) == 0 {
		return out, nil
	}
	items, err := views(ctx, env, rows)
	if err != nil {
		return nil, err
	}
	customerIDs := make([]uuid.UUID, 0, len(rows))
	orderIDs := []uuid.UUID{}
	staffIDs := []uuid.UUID{}
	for _, row := range rows {
		customerIDs = append(customerIDs, row.CustomerID)
		if row.OrderID != nil {
			orderIDs = append(orderIDs, *row.OrderID)
		}
		staffIDs = append(staffIDs, row.RecordedBy)
	}
	customerRows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: env.Caller.StoreID, Ids: customerIDs})
	if err != nil {
		return nil, err
	}
	customerByID := make(map[uuid.UUID]dbgen.Customer, len(customerRows))
	for _, c := range customerRows {
		customerByID[c.ID] = c
	}
	itemNames := map[uuid.UUID][]string{}
	lines, err := env.Q.ListDebtOrderItemNames(ctx, dbgen.ListDebtOrderItemNamesParams{StoreID: env.Caller.StoreID, OrderIds: orderIDs})
	if err != nil {
		return nil, err
	}
	for _, line := range lines {
		itemNames[line.OrderID] = append(itemNames[line.OrderID], line.ItemName)
	}
	recorders, err := staff.References(ctx, env.Q, env.Caller.StoreID, staffIDs)
	if err != nil {
		return nil, err
	}
	for i, row := range rows {
		c, ok := customerByID[row.CustomerID]
		if !ok || !customers.CanView(env.Caller, c) {
			continue
		}
		d := items[i]
		names := []string{}
		if d.Kind == "order" && d.OrderID != nil {
			if listed := itemNames[*d.OrderID]; listed != nil {
				names = listed
			}
		}
		out.Items = append(out.Items, OutstandingDebt{
			ID: d.ID, Kind: d.Kind, BusinessDate: d.BusinessDate,
			Amount: d.Amount, Repaid: d.Repaid, Outstanding: d.Outstanding,
			Note: d.Note, OrderID: d.OrderID,
			Customer:   OutstandingDebtCustomer{ID: c.ID, Name: c.Name},
			RecordedBy: recorders[d.RecordedBy],
			ItemNames:  names,
		})
	}
	return out, nil
}

func views(ctx context.Context, env ops.Env, rows []dbgen.Debt) ([]Debt, error) {
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	repayments, err := env.Q.ListDebtRepayments(ctx, dbgen.ListDebtRepaymentsParams{StoreID: env.Caller.StoreID, DebtIds: ids})
	if err != nil {
		return nil, err
	}
	voided, err := env.Q.VoidedDebts(ctx, dbgen.VoidedDebtsParams{StoreID: env.Caller.StoreID, DebtIds: ids})
	if err != nil {
		return nil, err
	}
	voidedIDs := map[uuid.UUID]bool{}
	for _, id := range voided {
		voidedIDs[id] = true
	}
	byID := map[uuid.UUID][]Repayment{}
	for _, r := range repayments {
		byID[r.DebtID] = append(byID[r.DebtID], Repayment{ID: r.ID, Amount: r.Amount, Method: r.Method, BusinessDate: r.BusinessDate.Time.Format(time.DateOnly), RepaidBy: r.RepaidBy, At: r.At.Time})
	}
	out := make([]Debt, 0, len(rows))
	for _, r := range rows {
		ps := byID[r.ID]
		if ps == nil {
			ps = []Repayment{}
		}
		repaid := money.Amount{}
		for _, p := range ps {
			repaid, err = repaid.Add(p.Amount)
			if err != nil {
				return nil, err
			}
		}
		outstanding, err := r.Amount.Apply(money.Amount{}.Sub(repaid))
		if err != nil {
			return nil, err
		}
		status := "outstanding"
		if outstanding.Cmp(money.Amount{}) == 0 {
			status = "repaid"
		}
		if voidedIDs[r.ID] {
			status = "voided"
			outstanding = money.Amount{}
		}
		kind := "historical"
		if r.OrderID != nil {
			kind = "order"
		}
		out = append(out, Debt{Status: status, ID: r.ID, Kind: kind, OrderID: r.OrderID, BusinessDate: r.BusinessDate.Time.Format(time.DateOnly), Amount: r.Amount, Repaid: repaid, Outstanding: outstanding, Note: r.Note, RecordedBy: r.RecordedBy, At: r.At.Time, Repayments: ps})
	}
	return out, nil
}

func view(ctx context.Context, env ops.Env, row dbgen.Debt) (*Debt, error) {
	ds, err := views(ctx, env, []dbgen.Debt{row})
	if err != nil {
		return nil, err
	}
	return &ds[0], nil
}

// checkRepay 检查这笔欠款还能不能按这个金额还，执行和草稿预览共用。
func checkRepay(before *Debt, in *RepayDebtInput) error {
	if before.Status == "voided" {
		return ops.Rule("这笔欠款已撤单")
	}
	if before.Outstanding.Cmp(money.Amount{}) == 0 {
		return ops.Rule("这笔欠款已还清")
	}
	if in.Amount.Cmp(before.Outstanding) > 0 {
		return ops.Rule("还款超过未还金额")
	}
	return nil
}

func repayDebt(ctx context.Context, env ops.Env, in *RepayDebtInput) (*Debt, error) {
	now := env.Now
	if in.Amount.Cmp(money.Amount{}) <= 0 {
		return nil, ops.Rule("还款金额须大于零")
	}
	row, err := env.Q.LockDebt(ctx, dbgen.LockDebtParams{StoreID: env.Caller.StoreID, ID: in.DebtID})
	if err != nil {
		return nil, rowError(err)
	}
	if err := customers.CheckViewable(ctx, env, row.CustomerID); err != nil {
		return nil, err
	}
	before, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	if err := checkRepay(before, in); err != nil {
		return nil, err
	}
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, now)
	if err != nil {
		return nil, err
	}
	// 等待欠款行锁期间可能已经跨日并封账，拿到共享封账锁后再查一次。
	if err := closingguard.Guard(ctx, env.Q, env.Caller.StoreID, day); err != nil {
		return nil, err
	}
	if err := env.Q.CreateDebtRepayment(ctx, dbgen.CreateDebtRepaymentParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, DebtID: row.ID, Amount: in.Amount, Method: in.Method, BusinessDate: pgtype.Date{Time: day, Valid: true}, RepaidBy: env.Caller.StaffID}); err != nil {
		return nil, err
	}
	out, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	if err := audit.Record(ctx, env, "repay_debt", audit.DebtTarget(row.ID, row.CustomerID), before, out); err != nil {
		return nil, err
	}
	return out, nil
}

func debtSummary(ctx context.Context, env ops.Env, _ *DebtSummaryInput) (*Summary, error) {
	rows, err := env.Q.DebtSummary(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	zero := Totals{Amount: "0.00", Repaid: "0.00", Outstanding: "0.00"}
	out := &Summary{Totals: zero, Order: zero, Historical: zero}
	var amount, repaid, outstanding money.Total
	for _, r := range rows {
		var a, p, o money.Total
		if err := a.Scan(r.Amount); err != nil {
			return nil, err
		}
		if err := p.Scan(r.Repaid); err != nil {
			return nil, err
		}
		if err := o.Scan(r.Outstanding); err != nil {
			return nil, err
		}
		totals := Totals{Amount: a.Format(), Repaid: p.Format(), Outstanding: o.Format()}
		if r.IsOrder {
			out.Order = totals
		} else {
			out.Historical = totals
		}
		// SQL 已按来源汇总，累计金额仍保持十进制且不限单笔上限。
		amount = amount.AddTotal(a)
		repaid = repaid.AddTotal(p)
		outstanding = outstanding.AddTotal(o)
		out.OutstandingCount += r.OutstandingCount
	}
	out.Totals = Totals{Amount: amount.Format(), Repaid: repaid.Format(), Outstanding: outstanding.Format()}
	return out, nil
}

// LockOrderForVoid 按 UUID 锁住单上的欠款并拒绝已有还款的撤单。
func LockOrderForVoid(ctx context.Context, env ops.Env, orderID uuid.UUID) error {
	rows, err := env.Q.LockOrderDebts(ctx, dbgen.LockOrderDebtsParams{StoreID: env.Caller.StoreID, OrderID: &orderID})
	if err != nil {
		return err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	repayments, err := env.Q.ListDebtRepayments(ctx, dbgen.ListDebtRepaymentsParams{StoreID: env.Caller.StoreID, DebtIds: ids})
	if err != nil {
		return err
	}
	if len(repayments) != 0 {
		return ops.Rule("这张单的挂账已有还款，不能撤单")
	}
	return nil
}
