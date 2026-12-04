package payroll

import (
	"context"
	"strconv"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/payrollmonth"
)

// salaryText 把底薪方式和金额写成「固定底薪 ¥3000.00」；没有设置时写「未设置」。
func salaryText(salary *BaseSalary) string {
	if salary == nil {
		return "未设置"
	}
	mode := "固定底薪"
	if salary.Mode == "guarantee" {
		mode = "保底"
	}
	return mode + " " + ops.Yuan(salary.Amount.Format())
}

// signedYuan 把有正负的金额写成「+¥50.00」「-¥50.00」。
func signedYuan(amount string) string {
	if amount != "" && amount[0] == '-' {
		return ops.Yuan(amount)
	}
	return "+" + ops.Yuan(amount)
}

// previewSetBaseSalary 复用 checkBaseSalary 的全部检查（只读不锁），列出该员工底薪的前后。
func previewSetBaseSalary(ctx context.Context, env ops.Env, in *SetBaseSalaryInput) (any, error) {
	month, who, old, err := checkBaseSalary(ctx, env, in, false)
	if err != nil {
		return nil, err
	}
	after := &BaseSalary{Mode: in.Mode, Amount: in.Amount}
	return ops.NewPreview("设置 "+who.Name+" 从 "+month.String()+" 起的底薪："+salaryText(after),
		ops.Row("员工", who.Name),
		ops.Row("生效月", month.String()),
		ops.Row("底薪", ops.Move(salaryText(old), salaryText(after)))), nil
}

// staffAdjustments 是某员工某结算月现有加减项的合计。
func staffAdjustments(ctx context.Context, env ops.Env, month payrollmonth.Month, staffID uuid.UUID) (money.SignedTotal, error) {
	rows, err := env.Q.PayrollMonthAdjustments(ctx, dbgen.PayrollMonthAdjustmentsParams{StoreID: env.Caller.StoreID, Month: monthDate(month.First())})
	if err != nil {
		return money.SignedTotal{}, err
	}
	var sum money.SignedTotal
	for _, row := range rows {
		if row.StaffID == staffID {
			sum = sum.Add(row.Amount)
		}
	}
	return sum, nil
}

// previewAddPayrollAdjustment 复用 checkAdjustment 的全部检查（只读不锁），列出这条加减项和该员工当月加减项合计的前后。
func previewAddPayrollAdjustment(ctx context.Context, env ops.Env, in *AddPayrollAdjustmentInput) (any, error) {
	month, who, name, err := checkAdjustment(ctx, env, in, false)
	if err != nil {
		return nil, err
	}
	before, err := staffAdjustments(ctx, env, month, in.StaffID)
	if err != nil {
		return nil, err
	}
	after := before.Add(in.Amount)
	return ops.NewPreview(month.String()+" 给 "+who.Name+" 加一条「"+name+"」"+signedYuan(in.Amount.Format()),
		ops.Row("员工", who.Name),
		ops.Row("结算月", month.String()),
		ops.Row("加减项", name+" "+signedYuan(in.Amount.Format())),
		ops.Row("当月加减项合计", ops.Move(ops.Yuan(before.Format()), ops.Yuan(after.Format())))), nil
}

// previewDeletePayrollAdjustment 复用 checkDeleteAdjustment 的全部检查（只读不锁），列出被删的加减项和该员工当月加减项合计的前后。
func previewDeletePayrollAdjustment(ctx context.Context, env ops.Env, in *DeletePayrollAdjustmentInput) (any, error) {
	view, err := checkDeleteAdjustment(ctx, env, in.ID, false)
	if err != nil {
		return nil, err
	}
	month, err := payrollmonth.Parse(view.Month)
	if err != nil {
		return nil, err
	}
	before, err := staffAdjustments(ctx, env, month, view.Staff.ID)
	if err != nil {
		return nil, err
	}
	after := before.Add(money.ChangeFromFen(-view.Amount.Fen()))
	return ops.NewPreview(month.String()+" 删掉 "+view.Staff.Name+" 的「"+view.Name+"」"+signedYuan(view.Amount.Format()),
		ops.Row("员工", view.Staff.Name),
		ops.Row("结算月", month.String()),
		ops.Row("加减项", view.Name+" "+signedYuan(view.Amount.Format())),
		ops.Row("当月加减项合计", ops.Move(ops.Yuan(before.Format()), ops.Yuan(after.Format())))), nil
}

// previewLockPayrollMonth 复用 payrollmonth.PeekLock 的全部检查（只读不锁），列出结算月状态的前后和工资表合计。
func previewLockPayrollMonth(ctx context.Context, env ops.Env, in *MonthInput) (any, error) {
	month, _, err := payrollmonth.PeekLock(ctx, env.Q, env.Caller.StoreID, in.Month, env.Now)
	if err != nil {
		return nil, err
	}
	live, err := livePayroll(ctx, env, month)
	if err != nil {
		return nil, err
	}
	return ops.NewPreview("锁定 "+month.String()+" 的工资和提成，工资合计 "+ops.Yuan(live.Totals.Total.Format()),
		ops.Row("结算月状态", ops.Move("未锁定", "已锁定")),
		ops.Row("员工人数", strconv.Itoa(len(live.Lines))),
		ops.Row("提成合计", ops.Yuan(live.Totals.CommissionTotal.Format())),
		ops.Row("加减项合计", ops.Yuan(live.Totals.AdjustmentsTotal.Format())),
		ops.Row("工资合计", ops.Yuan(live.Totals.Total.Format()))), nil
}
