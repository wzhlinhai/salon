package performance

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
)

// Unit 是按来源、结账、冲回、项目行和岗位归并的业绩单位。
type Unit struct {
	ID                                                                     uuid.UUID
	Kind                                                                   string
	StaffID                                                                uuid.UUID
	BusinessDate                                                           time.Time
	CreatedAt                                                              time.Time
	OrderID, OrderItemID                                                   *uuid.UUID
	ItemID                                                                 uuid.UUID
	CategoryID                                                             *uuid.UUID
	Slot                                                                   *int16
	PositionID, CheckoutID, CardLedgerID, RedPacketID, VoidID, AftersaleID *uuid.UUID
	StaffChangeID                                                          *uuid.UUID
	Member                                                                 *bool
	Designated                                                             bool
	Entries                                                                []UnitEntry
	Base                                                                   UnitBase
	Reverses                                                               *Unit
}

// UnitEntry 是业绩单位内按 ID 排序的支付方式记录。
type UnitEntry struct {
	ID                   uuid.UUID
	Method               string
	PaidAmount           money.Amount
	CommissionPaidAmount money.Amount
	Ratio                int16
	CategoryRatio        int16
	Amount               money.Amount
	CommissionAmount     money.Amount
}

// UnitBase 留存各类基数的分值、原价事实及按需报告的原价计算错误。
type UnitBase struct {
	Paid, Performance, CashPerformance, CardPerformance int64
	// 固定提成按人计，使用业绩实收而非可能为零的提成份额；冲回时还需此前累计实收。
	FixedPaid, PriorFixedRefund int64
	LinePrice                   money.Amount
	LinePaid                    string
	ProratedLinePrice           int64
	LinePriceError              error
}

type lineKey struct{ item, checkout, staffChange uuid.UUID }
type lineFact struct {
	itemID     uuid.UUID
	categoryID *uuid.UUID
	price      money.Amount
	paid       string
	designated bool
}
type unitKey struct {
	kind                                  string
	checkout, void, line, sale, aftersale uuid.UUID
	staffChange                           uuid.UUID
	reversal                              bool
	slot                                  int16
}
type unit struct {
	entries   []dbgen.PerformanceEntry
	first     dbgen.PerformanceEntry
	createdAt time.Time
}

func optional[T any](p *T) (out T) {
	if p != nil {
		return *p
	}
	return
}

func groupEntries(entries []dbgen.PerformanceEntry) []unit {
	groups := map[unitKey]*unit{}
	seen := map[uuid.UUID]bool{}
	for _, e := range entries {
		if seen[e.ID] {
			continue
		}
		seen[e.ID] = true
		if e.StaffID == nil {
			continue
		}
		k := unitKey{kind: e.Kind, checkout: optional(e.CheckoutID), void: optional(e.VoidID), line: optional(e.OrderItemID), aftersale: optional(e.AftersaleID), staffChange: optional(e.StaffChangeID), reversal: e.ReversesID != nil, slot: optional(e.Slot)}
		if e.Kind == "sale" {
			k.sale = e.ID
		}
		u := groups[k]
		if u == nil {
			u = &unit{first: e, createdAt: e.CreatedAt.Time}
			groups[k] = u
		}
		u.entries = append(u.entries, e)
		if e.ID.String() < u.first.ID.String() {
			u.first = e
		}
		if e.CreatedAt.Time.Before(u.createdAt) {
			u.createdAt = e.CreatedAt.Time
		}
	}
	out := make([]unit, 0, len(groups))
	for _, u := range groups {
		slices.SortFunc(u.entries, func(a, b dbgen.PerformanceEntry) int { return cmp.Compare(a.ID.String(), b.ID.String()) })
		out = append(out, *u)
	}
	return out
}

// Units 按门店、营业日范围和员工批量加载含原笔及基数构成的业绩单位。
func Units(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, from, to time.Time, staffID *uuid.UUID) ([]Unit, error) {
	entries, err := q.PerformanceUnitEntries(ctx, dbgen.PerformanceUnitEntriesParams{StoreID: storeID, DateFrom: pgtype.Date{Time: from, Valid: true}, DateTo: pgtype.Date{Time: to, Valid: true}, StaffID: staffID})
	if err != nil {
		return nil, err
	}
	ids, lines := []uuid.UUID{}, []uuid.UUID{}
	for _, e := range entries {
		if e.ReversesID != nil {
			ids = append(ids, *e.ReversesID)
		}
		if e.OrderItemID != nil {
			lines = append(lines, *e.OrderItemID)
		}
	}
	related, err := q.PerformanceReversalContext(ctx, dbgen.PerformanceReversalContextParams{
		StoreID: storeID, Ids: ids, DateTo: pgtype.Date{Time: to, Valid: true},
	})
	if err != nil {
		return nil, err
	}
	for _, e := range related {
		if e.OrderItemID != nil {
			lines = append(lines, *e.OrderItemID)
		}
	}
	rows, err := q.PerformanceLineFacts(ctx, dbgen.PerformanceLineFactsParams{StoreID: storeID, Ids: lines})
	if err != nil {
		return nil, err
	}
	facts := map[lineKey]lineFact{}
	for _, r := range rows {
		facts[lineKey{r.ID, optional(r.CheckoutID), optional(r.StaffChangeID)}] = lineFact{itemID: r.ItemID, categoryID: r.CategoryID, price: r.Price, paid: r.LinePaid, designated: r.Designated}
	}
	return composeUnits(entries, related, facts), nil
}

func compose(u unit, f lineFact) Unit {
	e := u.first
	out := Unit{ID: e.ID, Kind: e.Kind, StaffID: *e.StaffID, BusinessDate: e.BusinessDate.Time, CreatedAt: u.createdAt,
		OrderID: e.OrderID, OrderItemID: e.OrderItemID, ItemID: f.itemID, CategoryID: f.categoryID, Slot: e.Slot, PositionID: e.PositionID,
		CheckoutID: e.CheckoutID, CardLedgerID: e.CardLedgerID, RedPacketID: e.RedPacketID, VoidID: e.VoidID, AftersaleID: e.AftersaleID, StaffChangeID: e.StaffChangeID,
		Member: e.Member, Designated: f.designated, Entries: make([]UnitEntry, 0, len(u.entries))}
	for _, row := range u.entries {
		out.Entries = append(out.Entries, UnitEntry{ID: row.ID, Method: row.Method, PaidAmount: row.PaidAmount, CommissionPaidAmount: row.CommissionPaidAmount, Ratio: row.Ratio, CategoryRatio: row.CategoryRatio, Amount: row.Amount, CommissionAmount: row.CommissionAmount})
		out.Base.Paid += row.CommissionPaidAmount.Fen()
		out.Base.FixedPaid += row.PaidAmount.Fen()
		out.Base.Performance += row.CommissionAmount.Fen()
		for _, method := range paymentMethods {
			if method.name != row.Method {
				continue
			}
			switch method.group {
			case "cash":
				out.Base.CashPerformance += row.CommissionAmount.Fen()
			case "card":
				out.Base.CardPerformance += row.CommissionAmount.Fen()
			}
		}
	}
	if e.Kind == "item" {
		out.Base.LinePrice, out.Base.LinePaid = f.price, f.paid
		var denominator money.Total
		out.Base.LinePriceError = denominator.Scan(f.paid)
		if out.Base.LinePriceError == nil {
			share, err := money.FromFen(out.Base.Paid)
			out.Base.LinePriceError = err
			if err == nil {
				out.Base.ProratedLinePrice = f.price.Prorate(share, denominator).Fen()
			}
		}
	}
	return out
}

func composeUnits(entries, related []dbgen.PerformanceEntry, facts map[lineKey]lineFact) []Unit {
	all := groupEntries(append(slices.Clone(related), entries...))
	byEntry := map[uuid.UUID]*Unit{}
	refunds := []unit{}
	for _, raw := range all {
		if raw.first.ReversesID != nil {
			if raw.first.AftersaleID != nil {
				refunds = append(refunds, raw)
			}
			continue
		}
		e := raw.first
		u := compose(raw, facts[lineKey{optional(e.OrderItemID), optional(e.CheckoutID), optional(e.StaffChangeID)}])
		for _, e := range raw.entries {
			byEntry[e.ID] = &u
		}
	}
	prior := priorFixedRefunds(refunds, byEntry)
	out := make([]Unit, 0)
	for _, raw := range groupEntries(entries) {
		e := raw.first
		if e.ReversesID == nil {
			out = append(out, *byEntry[e.ID])
			continue
		}
		original := byEntry[*e.ReversesID]
		if original == nil {
			continue
		}
		// 改人冲回记录上的 staff_change_id 是这次变更，分母要取被冲回的那一次分配。
		u := compose(raw, facts[lineKey{optional(e.OrderItemID), optional(e.CheckoutID), optional(original.StaffChangeID)}])
		u.Reverses = original
		u.Base.PriorFixedRefund = prior[e.ID]
		out = append(out, u)
	}
	return out
}

// priorFixedRefunds 按同一原笔的实际冲回顺序累计，只计入审批时勾选了扣提成的退款。
func priorFixedRefunds(refunds []unit, byEntry map[uuid.UUID]*Unit) map[uuid.UUID]int64 {
	slices.SortFunc(refunds, func(a, b unit) int {
		if n := a.createdAt.Compare(b.createdAt); n != 0 {
			return n
		}
		return cmp.Compare(a.first.ID.String(), b.first.ID.String())
	})
	totals := map[uuid.UUID]int64{}
	prior := map[uuid.UUID]int64{}
	for _, r := range refunds {
		original := byEntry[*r.first.ReversesID]
		if original == nil {
			continue
		}
		prior[r.first.ID] = totals[original.ID]
		for _, entry := range r.entries {
			totals[original.ID] += entry.PaidAmount.Fen()
		}
	}
	return prior
}
