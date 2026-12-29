package aibriefs

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/attendance"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/payroll"
	"github.com/wzhlinhai/salon/backend/internal/payrollmonth"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// PayrollPrecheck 是工资锁定前检查的周期定时器 key。
const PayrollPrecheck = "payroll_precheck"

// SubjectPayrollMonth 是结算月的对象类别；编号由门店和月份派生，见 PayrollMonthSubjectID。
const SubjectPayrollMonth = "payroll_month"

// maxPrecheckIDs 是事实里每类最多列出的编号个数。
const maxPrecheckIDs = 20

var payrollMonthNamespace = uuid.MustParse("6f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f")

// PayrollMonthSubjectID 是本店某结算月（YYYY-MM）作为交办对象的编号：同一门店同一月份永远是同一个值。
func PayrollMonthSubjectID(storeID uuid.UUID, month string) uuid.UUID {
	return uuid.NewSHA1(payrollMonthNamespace, []byte(storeID.String()+":"+month))
}

// PayrollMonthBySubject 在本店从当前营业月倒推到开店月，找编号对得上的结算月；找不到返回 false。
func PayrollMonthBySubject(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, id uuid.UUID) (payrollmonth.Status, bool, error) {
	statuses, err := payrollmonth.List(ctx, q, storeID, now)
	if err != nil {
		return payrollmonth.Status{}, false, err
	}
	for _, status := range statuses {
		if PayrollMonthSubjectID(storeID, status.Month.String()) == id {
			return status, true, nil
		}
	}
	return payrollmonth.Status{}, false, nil
}

// PayrollPrecheckMonth 判断今天要不要做工资锁定前检查：取最早的未锁定结算月，
// 今天（营业日）落在它的自动锁定日前 ai_payroll_precheck_days 天内（含首不含尾）才返回该月。
func PayrollPrecheckMonth(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (string, bool, error) {
	today, rules, err := settings.CurrentRules(ctx, q, storeID, now)
	if err != nil {
		return "", false, err
	}
	days := rules.AIPayrollPrecheckDays()
	if days == 0 {
		return "", false, nil
	}
	statuses, err := payrollmonth.List(ctx, q, storeID, now)
	if err != nil {
		return "", false, err
	}
	for i := len(statuses) - 1; i >= 0; i-- {
		if statuses[i].Settlement != nil {
			continue
		}
		lock := payroll.AutoLockDate(statuses[i].Month, rules.PayrollAutoLockDay())
		if today.Before(lock.AddDate(0, 0, -days)) || !today.Before(lock) {
			return "", false, nil
		}
		return statuses[i].Month.String(), true, nil
	}
	return "", false, nil
}

// RegisterPayrollPrecheckOps 注册工资锁定前检查事实只读操作。
func RegisterPayrollPrecheckOps(r *ops.Registry) {
	ops.Register(r, ops.Operation[PayrollPrecheckInput, PayrollPrecheckFacts]{
		Name: "payroll_precheck_facts", Summary: "工资锁定前检查的事实：漏打卡、没关联单据的团购券、待审批售后单；只有编号和数字，不含姓名和手机号",
		Kind: ops.Read, Permission: perm.PayrollManage, AI: ops.AIDirect, Deferred: true, Handle: PayrollPrecheckFactsOf,
	})
}

// PayrollPrecheckInput 是要检查的结算月。
type PayrollPrecheckInput struct {
	Month string `json:"month" doc:"结算月，格式 YYYY-MM"`
}

// MissingPunchStaff 是一位漏打卡员工的编号和天数。
type MissingPunchStaff struct {
	StaffID     uuid.UUID `json:"staff_id"`
	MissingDays int       `json:"missing_days"`
}

// PrecheckIDs 是一类待处理对象的总数和最多 20 个编号。
type PrecheckIDs struct {
	Count int         `json:"count"`
	IDs   []uuid.UUID `json:"ids" doc:"最多 20 个编号；总数多于 20 时只给最早的 20 个"`
}

// PayrollPrecheckFacts 是结算月锁定前要处理的事实：编号和数字，没有姓名和手机号。
type PayrollPrecheckFacts struct {
	Month             string              `json:"month"`
	SubjectID         uuid.UUID           `json:"subject_id" doc:"交办这个结算月时 subject_id 用它，subject_kind 用 payroll_month"`
	AutoLockDate      string              `json:"auto_lock_date"`
	Locked            bool                `json:"locked"`
	MissingPunches    []MissingPunchStaff `json:"missing_punches" doc:"漏打卡且没核准的在职员工，只列天数大于 0 的"`
	UnlinkedCoupons   PrecheckIDs         `json:"unlinked_coupons" doc:"该月核销但没关联单据的团购券"`
	PendingAftersales PrecheckIDs         `json:"pending_aftersales" doc:"全店待审批的售后单"`
}

// PayrollPrecheckFactsOf 计算结算月锁定前要处理的事实。
func PayrollPrecheckFactsOf(ctx context.Context, env ops.Env, in *PayrollPrecheckInput) (*PayrollPrecheckFacts, error) {
	storeID := env.Caller.StoreID
	month, err := payrollmonth.Check(ctx, env.Q, storeID, strings.TrimSpace(in.Month))
	if err != nil {
		return nil, err
	}
	_, rules, err := settings.CurrentRules(ctx, env.Q, storeID, env.Now)
	if err != nil {
		return nil, err
	}
	settlement, err := payrollmonth.GetSettlement(ctx, env.Q, storeID, month)
	if err != nil {
		return nil, err
	}
	out := &PayrollPrecheckFacts{
		Month: month.String(), SubjectID: PayrollMonthSubjectID(storeID, month.String()),
		AutoLockDate: payroll.AutoLockDate(month, rules.PayrollAutoLockDay()).Format(settings.DateLayout),
		Locked:       settlement != nil, MissingPunches: []MissingPunchStaff{},
		UnlinkedCoupons: PrecheckIDs{IDs: []uuid.UUID{}}, PendingAftersales: PrecheckIDs{IDs: []uuid.UUID{}},
	}
	missing, err := attendance.MissingCounts(ctx, env, month)
	if err != nil {
		return nil, err
	}
	for id, days := range missing {
		out.MissingPunches = append(out.MissingPunches, MissingPunchStaff{StaffID: id, MissingDays: days})
	}
	slices.SortFunc(out.MissingPunches, func(a, b MissingPunchStaff) int { return strings.Compare(a.StaffID.String(), b.StaffID.String()) })

	// 营业日可能跨自然日，窗口两端各放宽几天，再按营业日筛出该月。
	loc := settings.Location
	from := time.Date(month.First().Year(), month.First().Month(), 1, 0, 0, 0, 0, loc).AddDate(0, 0, -2)
	to := time.Date(month.Last().Year(), month.Last().Month(), month.Last().Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 3)
	coupons, err := env.Q.ListUnlinkedRedemptionTimes(ctx, dbgen.ListUnlinkedRedemptionTimesParams{
		StoreID: storeID, FromTime: pgtype.Timestamptz{Time: from, Valid: true}, ToTime: pgtype.Timestamptz{Time: to, Valid: true},
	})
	if err != nil {
		return nil, err
	}
	times := make([]time.Time, len(coupons))
	for i, row := range coupons {
		times[i] = row.At.Time
	}
	days, err := settings.BusinessDates(ctx, env.Q, storeID, times)
	if err != nil {
		return nil, err
	}
	for i, row := range coupons {
		if payrollmonth.Of(days[i]).String() != month.String() {
			continue
		}
		out.UnlinkedCoupons.Count++
		if len(out.UnlinkedCoupons.IDs) < maxPrecheckIDs {
			out.UnlinkedCoupons.IDs = append(out.UnlinkedCoupons.IDs, row.ID)
		}
	}
	pending, err := env.Q.ListPendingAftersaleIDs(ctx, dbgen.ListPendingAftersaleIDsParams{StoreID: storeID, RowLimit: maxPrecheckIDs})
	if err != nil {
		return nil, err
	}
	for _, row := range pending {
		out.PendingAftersales.Count = int(row.Total)
		out.PendingAftersales.IDs = append(out.PendingAftersales.IDs, row.ID)
	}
	return out, nil
}
