package performance

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// AftersaleDeductionInput 是售后退款要冲回的项目业绩：原单、本次批准的售后单和营业日、本次退款合计，
// 以及锁内重读的当前可退基数与其中勾选扣业绩的已批退款合计。
type AftersaleDeductionInput struct {
	OrderID     uuid.UUID
	AftersaleID uuid.UUID
	Day         time.Time
	RefundTotal money.Total
	Base        money.Total
	Deducted    money.Total
}

// DeductAftersale 是售后退款的业绩入口：按退款比例冲回原单每条仍有效的项目业绩，耗卡和手工费不冲回。
// 口径：累计分子只算勾选「扣业绩」的已批退款（Deducted），加上本次 RefundTotal；截断、封顶、按行分摊、
// 读取仍有效的原业绩和写反向流水全在这里。
func DeductAftersale(ctx context.Context, env ops.Env, in AftersaleDeductionInput) error {
	if in.RefundTotal.CmpTotal(money.Total{}) == 0 || in.Base.Fen() == 0 {
		return nil
	}
	orderID := in.OrderID
	entries, err := env.Q.OrderItemPerformanceEntries(ctx, dbgen.OrderItemPerformanceEntriesParams{StoreID: env.Caller.StoreID, OrderID: &orderID})
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	prior, err := env.Q.PriorAftersalePerformanceReversals(ctx, dbgen.PriorAftersalePerformanceReversalsParams{StoreID: env.Caller.StoreID, OrderID: &orderID})
	if err != nil {
		return err
	}
	priorPaid := map[uuid.UUID]int64{}
	priorAmount := map[uuid.UUID]int64{}
	priorCommissionPaid := map[uuid.UUID]int64{}
	priorCommissionAmount := map[uuid.UUID]int64{}
	for _, row := range prior {
		if row.ReversesID == nil {
			continue
		}
		paid, err := parseAftersaleAmount(row.Paid)
		if err != nil {
			return err
		}
		amount, err := parseAftersaleAmount(row.Amount)
		if err != nil {
			return err
		}
		commissionPaid, err := parseAftersaleAmount(row.CommissionPaid)
		if err != nil {
			return err
		}
		commissionAmount, err := parseAftersaleAmount(row.CommissionAmount)
		if err != nil {
			return err
		}
		priorPaid[*row.ReversesID] += paid.Fen()
		priorAmount[*row.ReversesID] += amount.Fen()
		priorCommissionPaid[*row.ReversesID] += commissionPaid.Fen()
		priorCommissionAmount[*row.ReversesID] += commissionAmount.Fen()
	}
	return deductProjectPerformance(ctx, env, in, entries, priorPaid, priorAmount, priorCommissionPaid, priorCommissionAmount)
}

// deductionTargets 按累计扣业绩退款比例计算每条原业绩这一刻应达到的累计冲回目标（分）。
// cumulativeFen 已被截到 [0, baseFen]；原业绩 paid_amount 或提成份额为 0 的行目标为 0。
func deductionTargets(entry dbgen.PerformanceEntry, cumulativeFen, baseFen int64) (paidFen, amountFen, commissionPaidFen, commissionAmountFen int64, err error) {
	paidFen = mulDiv(entry.PaidAmount.Fen(), cumulativeFen, baseFen)
	if paidFen > entry.PaidAmount.Fen() {
		paidFen = entry.PaidAmount.Fen()
	}
	targetPaid, err := money.FromFen(paidFen)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	amountFen = targetPaid.PercentOfProduct(int(entry.Ratio), int(entry.CategoryRatio)).Fen()
	commissionPaidFen = mulDiv(entry.CommissionPaidAmount.Fen(), cumulativeFen, baseFen)
	if commissionPaidFen > entry.CommissionPaidAmount.Fen() {
		commissionPaidFen = entry.CommissionPaidAmount.Fen()
	}
	targetCommissionPaid, err := money.FromFen(commissionPaidFen)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	commissionAmountFen = targetCommissionPaid.PercentOfProduct(int(entry.Ratio), int(entry.CategoryRatio)).Fen()
	return paidFen, amountFen, commissionPaidFen, commissionAmountFen, nil
}

// deductionDelta 返回从已冲回累计（prior*）到目标（target*）的增量：不倒退（≤0 该条不再写），并保证金额类字段不超过对应的实收类字段。
func deductionDelta(targetPaid, targetAmount, targetCommissionPaid, targetCommissionAmount int64, priorPaid, priorAmount, priorCommissionPaid, priorCommissionAmount int64) (paid, amount, commissionPaid, commissionAmount int64) {
	paid = targetPaid - priorPaid
	amount = targetAmount - priorAmount
	commissionPaid = targetCommissionPaid - priorCommissionPaid
	commissionAmount = targetCommissionAmount - priorCommissionAmount
	if paid <= 0 {
		return 0, 0, 0, 0
	}
	if amount < 0 {
		amount = 0
	}
	if amount > paid {
		amount = paid
	}
	if commissionPaid < 0 {
		commissionPaid = 0
	}
	if commissionAmount < 0 {
		commissionAmount = 0
	}
	if commissionAmount > commissionPaid {
		commissionAmount = commissionPaid
	}
	return paid, amount, commissionPaid, commissionAmount
}

func parseAftersaleAmount(s string) (money.Amount, error) {
	var a money.Amount
	err := a.Scan(s)
	return a, err
}

// deductProjectPerformance 是 DeductAftersale 的计算与写流水部分：纯算术按分向下取整、逐条不超过原业绩、沿用此前已冲回累计。
func deductProjectPerformance(ctx context.Context, env ops.Env, in AftersaleDeductionInput, entries []dbgen.PerformanceEntry, priorPaid, priorAmount, priorCommissionPaid, priorCommissionAmount map[uuid.UUID]int64) error {
	cumulative := in.Deducted.AddTotal(in.RefundTotal)
	cumulativeFen := cumulative.Fen()
	if cumulativeFen > in.Base.Fen() {
		cumulativeFen = in.Base.Fen()
	}
	for _, entry := range entries {
		targetPaidFen, targetAmountFen, targetCommissionPaidFen, targetCommissionAmountFen, err := deductionTargets(entry, cumulativeFen, in.Base.Fen())
		if err != nil {
			return err
		}
		deltaPaid, deltaAmount, deltaCommissionPaid, deltaCommissionAmount := deductionDelta(targetPaidFen, targetAmountFen, targetCommissionPaidFen, targetCommissionAmountFen, priorPaid[entry.ID], priorAmount[entry.ID], priorCommissionPaid[entry.ID], priorCommissionAmount[entry.ID])
		if deltaPaid == 0 {
			continue
		}
		paid, err := money.FromFen(deltaPaid)
		if err != nil {
			return err
		}
		amount, err := money.FromFen(deltaAmount)
		if err != nil {
			return err
		}
		commissionPaid, err := money.FromFen(deltaCommissionPaid)
		if err != nil {
			return err
		}
		commissionAmount, err := money.FromFen(deltaCommissionAmount)
		if err != nil {
			return err
		}
		if err := env.Q.AddPerformanceEntry(ctx, dbgen.AddPerformanceEntryParams{
			TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, Kind: "item",
			BusinessDate: pgtype.Date{Time: in.Day, Valid: true},
			OrderID:      entry.OrderID, OrderItemID: entry.OrderItemID, CheckoutID: entry.CheckoutID, SettingsSnapshotID: entry.SettingsSnapshotID,
			Slot: entry.Slot, PositionID: entry.PositionID, StaffID: entry.StaffID, Method: entry.Method,
			PaidAmount: paid, CommissionPaidAmount: commissionPaid, Ratio: entry.Ratio, CategoryRatio: entry.CategoryRatio,
			Amount: amount, CommissionAmount: commissionAmount,
			ReversesID: &entry.ID, AftersaleID: &in.AftersaleID, Member: entry.Member,
		}); err != nil {
			return err
		}
	}
	return nil
}
