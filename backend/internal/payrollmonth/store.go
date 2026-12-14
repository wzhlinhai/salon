package payrollmonth

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// Settlement 是结算月的锁定记录。SettledBy 为零值表示系统自动锁定。
type Settlement struct {
	ID        uuid.UUID
	TenantID  uuid.UUID
	Month     Month
	SettledBy uuid.UUID
	SettledAt time.Time
}

// Status 是结算月的锁定状态与可锁定标记。
type Status struct {
	Month           Month
	Settlement      *Settlement
	Lockable        bool
	HasOpenBackfill bool
}

// storeMonths 一次读取门店与营业日，首月为开店月，其余为传入时刻的结算月。
func storeMonths(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, times ...time.Time) (uuid.UUID, []Month, error) {
	store, err := q.GetStore(ctx, storeID)
	if err != nil {
		return uuid.Nil, nil, err
	}
	dates := append([]time.Time{store.CreatedAt.Time}, times...)
	days, err := settings.BusinessDates(ctx, q, storeID, dates)
	if err != nil {
		return uuid.Nil, nil, err
	}
	months := make([]Month, len(days))
	for i, day := range days {
		months[i] = Of(day)
	}
	return store.TenantID, months, nil
}

func check(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, m Month) (uuid.UUID, Month, error) {
	tenantID, months, err := storeMonths(ctx, q, storeID)
	if err != nil {
		return uuid.Nil, Month{}, err
	}
	return tenantID, months[0], floor(m, months[0])
}

func floor(m, opened Month) error {
	if m.Before(opened) {
		return ops.Rule("结算月不能早于开店的月份（" + opened.String() + "）")
	}
	return nil
}

// Check 解析结算月并检查开店月下限，允许未来月份。
func Check(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, s string) (Month, error) {
	m, err := Parse(s)
	if err != nil {
		return Month{}, err
	}
	_, _, err = check(ctx, q, storeID, m)
	return m, err
}

func settlement(row dbgen.CommissionSettlement) *Settlement {
	var settledBy uuid.UUID
	if row.SettledBy != nil {
		settledBy = *row.SettledBy
	}
	return &Settlement{ID: row.ID, TenantID: row.TenantID, Month: Of(row.Month.Time), SettledBy: settledBy, SettledAt: row.SettledAt.Time}
}

// GetSettlement 读取结算月锁定记录，未锁定时返回 nil。
func GetSettlement(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, m Month) (*Settlement, error) {
	row, err := q.GetCommissionSettlement(ctx, dbgen.GetCommissionSettlementParams{StoreID: storeID, Month: pgtype.Date{Time: m.First(), Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return settlement(row), nil
}

// Guard 按咨询锁、开店月下限、未锁定的顺序保护结算月写入。
func Guard(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, m Month, action string) error {
	if err := q.LockPayroll(ctx, storeID); err != nil {
		return err
	}
	return PeekGuard(ctx, q, storeID, m, action)
}

// PeekGuard 与 Guard 做同样的开店月下限和未锁定检查，但不加咨询锁，供只读预览使用。
func PeekGuard(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, m Month, action string) error {
	if _, _, err := check(ctx, q, storeID, m); err != nil {
		return err
	}
	return checkUnlocked(ctx, q, storeID, m, action)
}

// GuardPosting 让当日入账与锁月互斥；预览只读，正式写入先取共享锁再查锁月记录。
// 请求的营业日取自 env.Now，等待其他行锁期间可能已经跨月。
func GuardPosting(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, day time.Time, lock bool) error {
	if lock {
		if err := q.LockPayrollShared(ctx, storeID); err != nil {
			return err
		}
	}
	return checkUnlocked(ctx, q, storeID, Of(day), "记账，请按新营业日重试")
}

func checkUnlocked(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, m Month, action string) error {
	locked, err := GetSettlement(ctx, q, storeID, m)
	if err != nil {
		return err
	}
	if locked != nil {
		return ops.Rule(m.String() + " 已经锁定，不能再" + action)
	}
	return nil
}

func lockable(m, opened, current Month, locked, previous bool) bool {
	return !locked && m.Before(current) && (m == opened || previous)
}

// 每次只查一次挂单，列表、锁月预览和正式锁月使用同一判定。
func openBackfillMonths(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID) (map[Month]bool, error) {
	rows, err := q.OpenBackfillMonths(ctx, storeID)
	if err != nil {
		return nil, err
	}
	pending := make(map[Month]bool, len(rows))
	for _, row := range rows {
		pending[Of(row.Time)] = true
	}
	return pending, nil
}

// List 从当前营业月倒序列出到开店月的结算状态。
func List(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) ([]Status, error) {
	_, months, err := storeMonths(ctx, q, storeID, now)
	if err != nil {
		return nil, err
	}
	opened, current := months[0], months[1]
	rows, err := q.ListCommissionSettlements(ctx, storeID)
	if err != nil {
		return nil, err
	}
	locked := map[Month]*Settlement{}
	for _, row := range rows {
		s := settlement(row)
		locked[s.Month] = s
	}
	pending, err := openBackfillMonths(ctx, q, storeID)
	if err != nil {
		return nil, err
	}
	out := []Status{}
	for m := current; !m.Before(opened); m = m.Prev() {
		canLock := lockable(m, opened, current, locked[m] != nil, locked[m.Prev()] != nil)
		out = append(out, Status{Month: m, Settlement: locked[m], Lockable: canLock && !pending[m], HasOpenBackfill: pending[m]})
	}
	return out, nil
}

// PeekLock 做锁月的全部检查（格式、开店月下限、未锁定、月已结束、上月已锁、无未结补录单），不加咨询锁，供只读预览使用；返回结算月和租户。
func PeekLock(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, s string, now time.Time) (Month, uuid.UUID, error) {
	m, err := Parse(s)
	if err != nil {
		return m, uuid.Nil, err
	}
	tenantID, opened, err := check(ctx, q, storeID, m)
	if err != nil {
		return m, uuid.Nil, err
	}
	existing, err := GetSettlement(ctx, q, storeID, m)
	if err != nil {
		return m, uuid.Nil, err
	}
	if existing != nil {
		return m, uuid.Nil, ops.Rule(m.String() + " 已经锁定")
	}
	today, err := settings.BusinessDate(ctx, q, storeID, now)
	if err != nil {
		return m, uuid.Nil, err
	}
	if !today.After(m.Last()) {
		return m, uuid.Nil, ops.Rule(m.String() + " 还没结束，不能锁定")
	}
	if m != opened {
		previous, err := GetSettlement(ctx, q, storeID, m.Prev())
		if err != nil {
			return m, uuid.Nil, err
		}
		if previous == nil {
			return m, uuid.Nil, ops.Rule("请先锁定 " + m.Prev().String())
		}
	}
	pending, err := openBackfillMonths(ctx, q, storeID)
	if err != nil {
		return m, uuid.Nil, err
	}
	if pending[m] {
		return m, uuid.Nil, ops.Rule(m.String() + " 还有未结账的补录单，请先结账")
	}
	return m, tenantID, nil
}

// Lock 检查锁定条件并写入结算月锁定记录，调用者在同一事务保存提成和工资表行。
// by 为零值表示系统自动锁定，锁定记录没有员工操作者。
func Lock(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, s string, by uuid.UUID, now time.Time) (*Settlement, error) {
	if err := q.LockPayroll(ctx, storeID); err != nil {
		return nil, err
	}
	m, tenantID, err := PeekLock(ctx, q, storeID, s, now)
	if err != nil {
		return nil, err
	}
	var settledBy *uuid.UUID
	if by != uuid.Nil {
		settledBy = &by
	}
	row, err := q.AddCommissionSettlement(ctx, dbgen.AddCommissionSettlementParams{TenantID: tenantID, StoreID: storeID, Month: pgtype.Date{Time: m.First(), Valid: true}, SettledBy: settledBy})
	if err != nil {
		return nil, err
	}
	return settlement(row), nil
}
