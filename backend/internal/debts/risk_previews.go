package debts

import (
	"context"

	"github.com/google/uuid"
	"github.com/wzhlinhai/salon/backend/internal/closingguard"
	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/paymethod"
)

func yuan(a money.Amount) string { return ops.Yuan(a.Format()) }

// customerOutstanding 是顾客现在没还清的欠款合计。
func customerOutstanding(ctx context.Context, env ops.Env, customerID uuid.UUID) (money.Total, error) {
	rows, err := env.Q.ListCustomerDebts(ctx, dbgen.ListCustomerDebtsParams{StoreID: env.Caller.StoreID, CustomerID: customerID})
	if err != nil {
		return money.Total{}, err
	}
	items, err := views(ctx, env, rows)
	if err != nil {
		return money.Total{}, err
	}
	var total money.Total
	for _, d := range items {
		if d.Status != "voided" {
			total = total.AddProduct(d.Outstanding, 1)
		}
	}
	return total, nil
}

func previewRepayDebt(ctx context.Context, env ops.Env, in *RepayDebtInput) (any, error) {
	if in.Amount.Cmp(money.Amount{}) <= 0 {
		return nil, ops.Rule("还款金额须大于零")
	}
	row, err := env.Q.GetDebt(ctx, dbgen.GetDebtParams{StoreID: env.Caller.StoreID, ID: in.DebtID})
	if err != nil {
		return nil, ops.RowError(err)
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
	name, err := customers.PreviewName(ctx, env, row.CustomerID)
	if err != nil {
		return nil, err
	}
	left, err := before.Outstanding.Apply(money.Amount{}.Sub(in.Amount))
	if err != nil {
		return nil, err
	}
	all, err := customerOutstanding(ctx, env, row.CustomerID)
	if err != nil {
		return nil, err
	}
	return ops.NewPreview(
		"顾客 "+name+" 还款 "+yuan(in.Amount)+"（"+paymethod.Label(in.Method)+"）",
		ops.Row("这笔欠款未还", ops.Move(yuan(before.Outstanding), yuan(left))),
		ops.Row("该顾客欠款合计", ops.Move(ops.Yuan(all.Format()), ops.Yuan(all.DeductTotal(money.Total{}.AddProduct(in.Amount, 1)).Format()))),
		ops.Row("收款方式", paymethod.Label(in.Method)),
	), nil
}

func previewRegisterHistoricalDebt(ctx context.Context, env ops.Env, in *RegisterHistoricalDebtInput) (any, error) {
	incurred, err := checkHistoricalDate(ctx, env, in)
	if err != nil {
		return nil, err
	}
	if err := closingguard.Check(ctx, env.Q, env.Caller.StoreID, incurred); err != nil {
		return nil, err
	}
	name, err := customers.PreviewName(ctx, env, in.CustomerID)
	if err != nil {
		return nil, err
	}
	all, err := customerOutstanding(ctx, env, in.CustomerID)
	if err != nil {
		return nil, err
	}
	rows := []ops.PreviewRow{
		ops.Row("该顾客欠款合计", ops.Move(ops.Yuan(all.Format()), ops.Yuan(all.AddProduct(in.Amount, 1).Format()))),
		ops.Row("欠款日期", in.IncurredOn),
	}
	if in.Note != nil && *in.Note != "" {
		rows = append(rows, ops.Row("备注", *in.Note))
	}
	return ops.NewPreview("给顾客 "+name+" 登记 "+in.IncurredOn+" 的历史欠款 "+yuan(in.Amount), rows...), nil
}
