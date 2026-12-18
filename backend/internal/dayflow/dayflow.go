// Package dayflow 汇总营业日资金流：按营业日、来源、收款方式记的带符号金额。
// 日结（closing）和营业报表（reports）共用这一份收款口径；客次、单数、服务实收等非资金口径不在这里。
package dayflow

import (
	"context"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/paymethod"
)

// Source 是资金来源。
type Source string

const (
	// SourceCheckout 结账收款，按结账营业日计正。
	SourceCheckout Source = "checkout"
	// SourceDebtRepayment 挂账还款，按还款营业日计正。
	SourceDebtRepayment Source = "debt_repayment"
	// SourceSale 售卡、充值、补差价、卖红包等售卡收款，按收款营业日计正。
	SourceSale Source = "sale"
	// SourceCardRefund 退卡，按退卡营业日记为负。
	SourceCardRefund Source = "card_refund"
	// SourceAftersaleRefund 售后退款，按退款营业日记为负；退回卡本金的记入卡本金（非现场收款），其余按退款方式。
	SourceAftersaleRefund Source = "aftersale_refund"
	// SourceVoid 撤单退回的收款，按撤单营业日记为负。
	SourceVoid Source = "void"
)

// MethodAmount 是一种收款方式的净额。
type MethodAmount struct {
	Method string       `json:"method"`
	Label  string       `json:"label"`
	Amount money.Change `json:"amount"`
}

// Day 是一个营业日的净资金流。
type Day struct {
	Date            string         `json:"date"`
	OnSite          []MethodAmount `json:"on_site"`
	NonSite         []MethodAmount `json:"non_site"`
	SalesRevenue    money.Change   `json:"sales_revenue"`
	DebtRepayment   money.Change   `json:"debt_repayment"`
	AftersaleRefund money.Change   `json:"aftersale_refund"`
}

// Row 是查询返回的一条按来源、营业日、收款方式汇总的原始金额（均为正数，正负号由本包处理）。
type Row struct {
	Source Source
	Day    time.Time
	Method string
	Amount string
}

// LoadRows 在一段营业日范围内按来源、营业日、收款方式查询全部资金流原始行：结账、挂账还款、售卡收款、退卡、已批准售后退款、撤单退回。只读。
func LoadRows(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, from, to time.Time) ([]Row, error) {
	rows, err := q.DayMoneyFlows(ctx, dbgen.DayMoneyFlowsParams{StoreID: storeID, DateFrom: pgtype.Date{Time: from, Valid: true}, DateTo: pgtype.Date{Time: to, Valid: true}})
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, Row{Source: Source(r.Source), Day: r.BusinessDate.Time, Method: r.Method, Amount: r.Amount})
	}
	return out, nil
}

// sign 返回来源对资金流的正负号：结账、挂账还款、售卡为正；撤单、退卡、售后退款为负。
func sign(source Source) int64 {
	switch source {
	case SourceVoid, SourceCardRefund, SourceAftersaleRefund:
		return -1
	default:
		return 1
	}
}

// isKnown 报告收款方式是否在 paymethod 目录里。
func isKnown(code paymethod.Code) bool {
	for _, m := range paymethod.All {
		if m.Code == code {
			return true
		}
	}
	return false
}

// onSite 报告是否属于现场收款方式；不在目录里的收款方式不算现场，统一归到非现场。
func onSite(code paymethod.Code) bool {
	for _, m := range paymethod.OnSite() {
		if m.Code == code {
			return true
		}
	}
	return false
}

// Build 把原始行按营业日分组为净资金流：现场收款按 paymethod.OnSite 顺序，非现场收款按 paymethod.NonSite 顺序、不认识的收款方式按代码排序追加到非现场；
// 每个营业日都有现场与非现场各方式的零值行，空日也返回全零行。售后退回卡本金记在非现场「卡本金」上。
func Build(rows []Row, days []time.Time) ([]Day, error) {
	grouped := map[string][]Row{}
	for _, row := range rows {
		key := row.Day.Format(time.DateOnly)
		grouped[key] = append(grouped[key], row)
	}
	out := make([]Day, 0, len(days))
	seen := map[string]bool{}
	for _, d := range days {
		key := d.Format(time.DateOnly)
		if seen[key] {
			continue
		}
		seen[key] = true
		on := map[paymethod.Code]money.SignedTotal{}
		off := map[paymethod.Code]money.SignedTotal{}
		var sale, repay, aftersale money.SignedTotal
		for _, row := range grouped[key] {
			var delta money.Change
			if err := delta.Scan(row.Amount); err != nil {
				return nil, err
			}
			if sign(row.Source) < 0 {
				delta = delta.Negate()
			}
			code := paymethod.Code(row.Method)
			// 只有不属于卡类来源的现场收款方式才进现场列；即使某个非现场来源的退款方式恰好写成 cash 等现场代码，
			// 卡类来源（结账的卡本金/赠送金、撤单拆卡、退回到卡本金的售后退款）一律归非现场，与卡类来源只按卡列汇总的既有口径一致。
			if onSite(code) {
				on[code] = on[code].Add(delta)
			} else {
				off[code] = off[code].Add(delta)
			}
			switch row.Source {
			case SourceSale:
				// 售卡收款小计等于「售卡收款」来源下进非现场卡列的以外全部方式（售卡记录里可用现金/转账、挂账等；统计口径同原报表：
				// 售卡收款合计对所有 sale 行相加，卡类方式在业务上不会出现在这里）。
				sale = sale.Add(delta)
			case SourceDebtRepayment:
				repay = repay.Add(delta)
			case SourceAftersaleRefund:
				// 售后退款小计记退款金额正数（与营业报表 aftersale_refund 字段一致）。
				aftersale = aftersale.Add(delta.Negate())
			}
		}
		day := Day{Date: key, SalesRevenue: sale.Change(), DebtRepayment: repay.Change(), AftersaleRefund: aftersale.Change(), OnSite: []MethodAmount{}, NonSite: []MethodAmount{}}
		for _, method := range paymethod.OnSite() {
			day.OnSite = append(day.OnSite, MethodAmount{Method: string(method.Code), Label: method.Label, Amount: on[method.Code].Change()})
		}
		for _, method := range paymethod.NonSite() {
			day.NonSite = append(day.NonSite, MethodAmount{Method: string(method.Code), Label: method.Label, Amount: off[method.Code].Change()})
		}
		extra := []paymethod.Code{}
		for code := range off {
			if !isKnown(code) {
				extra = append(extra, code)
			}
		}
		sort.Slice(extra, func(i, j int) bool { return extra[i] < extra[j] })
		for _, code := range extra {
			day.NonSite = append(day.NonSite, MethodAmount{Method: string(code), Label: paymethod.Label(string(code)), Amount: off[code].Change()})
		}
		out = append(out, day)
	}
	return out, nil
}
