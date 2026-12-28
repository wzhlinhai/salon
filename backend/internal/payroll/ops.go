package payroll

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/commission"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/payrollmonth"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/postingguard"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// Register 声明底薪、加减项与工资锁月的管理操作。
func Register(r *ops.Registry) {
	ops.Register(r, ops.Operation[SetBaseSalaryInput, BaseSalary]{Name: "set_base_salary", Summary: "追加员工底薪设置", Kind: ops.Write, Permission: perm.PayrollManage, AI: ops.AIDraft, HighRisk: true, Preview: previewSetBaseSalary, Handle: setBaseSalary})
	ops.Register(r, ops.Operation[MonthInput, BaseSalaryList]{Name: "list_base_salaries", Summary: "查看结算月每位员工执行的底薪", Kind: ops.Read, Permission: perm.PayrollManage, AI: ops.AIDirect, Deferred: true, Handle: listBaseSalaries})
	ops.Register(r, ops.Operation[AddPayrollAdjustmentInput, PayrollAdjustment]{Name: "add_payroll_adjustment", Summary: "添加员工月度加减项", Kind: ops.Write, Permission: perm.PayrollManage, AI: ops.AIDraft, HighRisk: true, Preview: previewAddPayrollAdjustment, Handle: addPayrollAdjustment})
	ops.Register(r, ops.Operation[DeletePayrollAdjustmentInput, staff.OK]{Name: "delete_payroll_adjustment", Summary: "删除员工加减项", Kind: ops.Write, Permission: perm.PayrollManage, AI: ops.AIDraft, HighRisk: true, Preview: previewDeletePayrollAdjustment, Handle: deletePayrollAdjustment})
	ops.Register(r, ops.Operation[ListPayrollAdjustmentsInput, PayrollAdjustmentList]{Name: "list_payroll_adjustments", Summary: "列出结算月加减项", Kind: ops.Read, Permission: perm.PayrollManage, AI: ops.AIDirect, Deferred: true, Handle: listPayrollAdjustments})
	ops.Register(r, ops.Operation[ListPayrollMonthsInput, PayrollMonthList]{Name: "list_payroll_months", Summary: "列出各月工资结算状态", Kind: ops.Read, Permission: perm.PayrollManage, AI: ops.AIDirect, Deferred: true, Handle: listPayrollMonths})
	ops.Register(r, ops.Operation[ListPayrollCommissionsInput, commission.CommissionList]{Name: "list_payroll_commissions", Summary: "查看员工当月提成明细", Kind: ops.Read, Permission: perm.PayrollManage, AI: ops.AIDirect, Handle: listPayrollCommissions})
	ops.Register(r, ops.Operation[MonthInput, Payroll]{Name: "get_payroll", Summary: "查看月度工资表", Kind: ops.Read, Permission: perm.PayrollManage, AI: ops.AIDirect, Deferred: true, Handle: getPayroll})
	ops.Register(r, ops.Operation[MonthInput, Payroll]{Name: "lock_payroll_month", Summary: "锁定月度工资与提成", Kind: ops.Write, Permission: perm.PayrollManage, AI: ops.AIDraft, HighRisk: true, Preview: previewLockPayrollMonth, Handle: lockPayrollMonth})
}

// referStaff 确认员工属于本店并返回他的名字；lock 为真时共享锁住员工，预览只读不锁。
func referStaff(ctx context.Context, env ops.Env, id uuid.UUID, lock bool) (staff.Ref, error) {
	if lock {
		rows, err := staff.LockReferences(ctx, env.Q, env.Caller.StoreID, id)
		if err != nil {
			return staff.Ref{}, err
		}
		return staff.Ref{ID: id, Name: rows[id].Name}, nil
	}
	refs, err := names(ctx, env.Q, env.Caller.StoreID, []uuid.UUID{id})
	if err != nil {
		return staff.Ref{}, err
	}
	ref, ok := refs[id]
	if !ok {
		return staff.Ref{}, ops.ErrNotFound
	}
	return ref, nil
}

// guardMonth 是结算月写入的保护；lock 为真时加咨询锁，预览只读不锁。统一走入账闸门 postingguard（#710）。
func guardMonth(ctx context.Context, env ops.Env, month payrollmonth.Month, action string, lock bool) error {
	return postingguard.GuardMonth(ctx, env.Q, env.Caller.StoreID, month, action, lock)
}

// checkBaseSalary 是设置底薪的全部检查，返回结算月、员工和该月原来执行的底薪（没有则 nil）。
func checkBaseSalary(ctx context.Context, env ops.Env, in *SetBaseSalaryInput, lock bool) (payrollmonth.Month, staff.Ref, *BaseSalary, error) {
	month, err := payrollmonth.Parse(in.Month)
	if err != nil {
		return month, staff.Ref{}, nil, err
	}
	if err := guardMonth(ctx, env, month, "设置底薪", lock); err != nil {
		return month, staff.Ref{}, nil, err
	}
	who, err := referStaff(ctx, env, in.StaffID, lock)
	if err != nil {
		return month, who, nil, err
	}
	salaries, err := BaseSalariesInForce(ctx, env.Q, env.Caller.StoreID, month.First())
	if err != nil {
		return month, who, nil, err
	}
	if old, ok := salaries[in.StaffID]; ok {
		return month, who, &old, nil
	}
	return month, who, nil, nil
}

func setBaseSalary(ctx context.Context, env ops.Env, in *SetBaseSalaryInput) (*BaseSalary, error) {
	month, _, old, err := checkBaseSalary(ctx, env, in, true)
	if err != nil {
		return nil, err
	}
	var before any
	if old != nil {
		before = *old
	}
	row, err := env.Q.AddBaseSalary(ctx, dbgen.AddBaseSalaryParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, StaffID: in.StaffID, EffectiveMonth: pgtype.Date{Time: month.First(), Valid: true}, Mode: in.Mode, Amount: in.Amount, SavedBy: env.Caller.StaffID})
	if err != nil {
		return nil, err
	}
	refs, err := names(ctx, env.Q, env.Caller.StoreID, []uuid.UUID{row.StaffID, row.SavedBy})
	if err != nil {
		return nil, err
	}
	after := salaryView(row, refs)
	if err := audit.Record(ctx, env, "set_base_salary", audit.BaseSalaryTarget(in.StaffID), before, after); err != nil {
		return nil, err
	}
	return &after, nil
}

// checkAdjustment 是添加加减项的全部检查，返回结算月、员工和清理后的名称。
func checkAdjustment(ctx context.Context, env ops.Env, in *AddPayrollAdjustmentInput, lock bool) (payrollmonth.Month, staff.Ref, string, error) {
	month, err := payrollmonth.Parse(in.Month)
	if err != nil {
		return month, staff.Ref{}, "", err
	}
	if err := guardMonth(ctx, env, month, "添加加减项", lock); err != nil {
		return month, staff.Ref{}, "", err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return month, staff.Ref{}, "", ops.Rule("加减项名称不能为空")
	}
	if in.Amount.Fen() == 0 {
		return month, staff.Ref{}, "", ops.Rule("加减项金额不能为 0")
	}
	who, err := referStaff(ctx, env, in.StaffID, lock)
	return month, who, name, err
}

func addPayrollAdjustment(ctx context.Context, env ops.Env, in *AddPayrollAdjustmentInput) (*PayrollAdjustment, error) {
	month, _, name, err := checkAdjustment(ctx, env, in, true)
	if err != nil {
		return nil, err
	}
	row, err := env.Q.AddPayrollAdjustment(ctx, dbgen.AddPayrollAdjustmentParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, Month: pgtype.Date{Time: month.First(), Valid: true}, StaffID: in.StaffID, Name: name, Amount: in.Amount, Note: in.Note, CreatedBy: env.Caller.StaffID})
	if err != nil {
		return nil, err
	}
	views, err := adjustmentViews(ctx, env, []dbgen.PayrollAdjustment{row})
	if err != nil {
		return nil, err
	}
	after := views[0]
	if err := audit.Record(ctx, env, "add_payroll_adjustment", audit.PayrollAdjustmentTarget(row.ID), nil, after); err != nil {
		return nil, err
	}
	return &after, nil
}

// checkDeleteAdjustment 是删除加减项的全部检查，返回要删的加减项视图。
func checkDeleteAdjustment(ctx context.Context, env ops.Env, id uuid.UUID, lock bool) (PayrollAdjustment, error) {
	row, err := env.Q.GetPayrollAdjustment(ctx, dbgen.GetPayrollAdjustmentParams{StoreID: env.Caller.StoreID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return PayrollAdjustment{}, fmt.Errorf("加减项不存在：%w", ops.ErrNotFound)
	}
	if err != nil {
		return PayrollAdjustment{}, err
	}
	if err := guardMonth(ctx, env, payrollmonth.Of(row.Month.Time), "删除加减项", lock); err != nil {
		return PayrollAdjustment{}, err
	}
	views, err := adjustmentViews(ctx, env, []dbgen.PayrollAdjustment{row})
	if err != nil {
		return PayrollAdjustment{}, err
	}
	return views[0], nil
}

func deletePayrollAdjustment(ctx context.Context, env ops.Env, in *DeletePayrollAdjustmentInput) (*staff.OK, error) {
	view, err := checkDeleteAdjustment(ctx, env, in.ID, true)
	if err != nil {
		return nil, err
	}
	deleted, err := env.Q.DeletePayrollAdjustment(ctx, dbgen.DeletePayrollAdjustmentParams{StoreID: env.Caller.StoreID, ID: in.ID})
	if err != nil {
		return nil, err
	}
	if deleted == 0 {
		return nil, fmt.Errorf("加减项不存在：%w", ops.ErrNotFound)
	}
	if err := audit.Record(ctx, env, "delete_payroll_adjustment", audit.PayrollAdjustmentTarget(in.ID), view, nil); err != nil {
		return nil, err
	}
	return &staff.OK{OK: true}, nil
}
