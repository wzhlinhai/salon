package closing

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/collections"
	"github.com/wzhlinhai/salon/backend/internal/dayflow"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/paymethod"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// systemFigures 汇总一个营业日的系统应收：资金部分来自 dayflow，其余（未记收款售卡、客次、单数、渠道）仍由日结自己取。
func systemFigures(ctx context.Context, env ops.Env, day time.Time) (*SystemFigures, error) {
	q := env.Q
	storeID := env.Caller.StoreID

	flows, err := dayflow.LoadRows(ctx, q, storeID, day, day)
	if err != nil {
		return nil, err
	}
	built, err := dayflow.Build(flows, []time.Time{day})
	if err != nil {
		return nil, err
	}
	flow := built[0]
	out := &SystemFigures{BusinessDate: flow.Date, OnSite: []MethodAmount{}, NonSite: []MethodAmount{}}
	for _, m := range flow.OnSite {
		out.OnSite = append(out.OnSite, MethodAmount{Method: m.Method, Label: m.Label, Amount: m.Amount})
	}
	for _, m := range flow.NonSite {
		out.NonSite = append(out.NonSite, MethodAmount{Method: m.Method, Label: m.Label, Amount: m.Amount})
	}

	summary, err := q.DayCloseSummary(ctx, dbgen.DayCloseSummaryParams{StoreID: storeID, Day: pgDate(day)})
	if err != nil {
		return nil, err
	}
	var unrecordedAmount money.Change
	if err := unrecordedAmount.Scan(summary.UnrecordedAmount); err != nil {
		return nil, err
	}
	out.Unrecorded = UnrecordedSales{Count: summary.UnrecordedCount, Amount: unrecordedAmount}
	out.GuestVisits, out.CheckoutCount, out.VoidCount = summary.GuestVisits, summary.CheckoutCount, summary.VoidCount
	summaries, err := collections.ReconcileAll(ctx, env, day)
	if err != nil {
		return nil, err
	}
	out.Channels = make([]ChannelSummary, 0, len(summaries))
	for _, summary := range summaries {
		out.Channels = append(out.Channels, ChannelSummary{BusinessDate: summary.BusinessDate, Channel: summary.Channel, Amounts: summary.Amounts, Counts: summary.Counts})
	}
	return out, nil
}

// SystemFiguresForDay 按日结的系统应收口径汇总一个营业日，供提醒规则等只读使用。
func SystemFiguresForDay(ctx context.Context, env ops.Env, day time.Time) (*SystemFigures, error) {
	return systemFigures(ctx, env, day)
}

// businessDaysIn 返回 [from,to] 内按日结规则有营业的营业日，升序，YYYY-MM-DD。
// 全店的时间戳只读取一次，查询次数不随范围天数增长。
func businessDaysIn(ctx context.Context, env ops.Env, from, to time.Time) ([]string, error) {
	q, storeID := env.Q, env.Caller.StoreID
	// 营业日换算受日界线设置和时区影响，时间戳窗口在日期范围两端各放宽几天，
	// 换算后的营业日仍由下面的循环只取 [from,to]。
	windowFrom := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -2)
	windowTo := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 3)
	marked := map[string]bool{}
	rows, err := q.BusinessDaysInRange(ctx, dbgen.BusinessDaysInRangeParams{StoreID: storeID, DateFrom: pgDate(from), DateTo: pgDate(to)})
	if err != nil {
		return nil, err
	}
	for _, day := range rows {
		marked[day.Time.Format(settings.DateLayout)] = true
	}
	times := []time.Time{}
	explicit := []time.Time{}
	collections, err := q.CollectionCreatedAts(ctx, dbgen.CollectionCreatedAtsParams{
		StoreID: storeID, DateFrom: pgDate(from), DateTo: pgDate(to),
		WindowFrom: pgTimestamp(windowFrom), WindowTo: pgTimestamp(windowTo),
	})
	if err != nil {
		return nil, err
	}
	for _, row := range collections {
		if row.BusinessDate.Valid {
			explicit = append(explicit, row.BusinessDate.Time)
		} else {
			times = append(times, row.CreatedAt.Time)
		}
	}
	events, err := q.CollectionEventAts(ctx, dbgen.CollectionEventAtsParams{StoreID: storeID, WindowFrom: pgTimestamp(windowFrom), WindowTo: pgTimestamp(windowTo)})
	if err != nil {
		return nil, err
	}
	for _, row := range events {
		if row.BusinessDate.Valid && row.Initial {
			continue
		}
		times = append(times, row.At.Time)
	}
	coupons, err := q.CouponRedemptionAts(ctx, dbgen.CouponRedemptionAtsParams{StoreID: storeID, WindowFrom: pgTimestamp(windowFrom), WindowTo: pgTimestamp(windowTo)})
	if err != nil {
		return nil, err
	}
	for _, at := range coupons {
		times = append(times, at.Time)
	}
	days, err := settings.BusinessDates(ctx, q, storeID, times)
	if err != nil {
		return nil, err
	}
	days = append(days, explicit...)
	for _, d := range days {
		marked[d.Format(settings.DateLayout)] = true
	}
	out := []string{}
	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		key := day.Format(settings.DateLayout)
		if marked[key] {
			out = append(out, key)
		}
	}
	return out, nil
}

// BusinessDaysIn 返回 [from,to] 内按日结规则有营业的营业日，供提醒规则等只读使用。
func BusinessDaysIn(ctx context.Context, env ops.Env, from, to time.Time) ([]string, error) {
	return businessDaysIn(ctx, env, from, to)
}

func differences(system *SystemFigures, in *CloseDayInput) []MethodDifference {
	actual := map[string]money.Amount{
		string(paymethod.Cash): in.CashCounted, string(paymethod.Unionpay): in.UnionpayActual,
		string(paymethod.Wechat): in.WechatActual, string(paymethod.Alipay): in.AlipayActual,
	}
	out := []MethodDifference{}
	for _, line := range system.OnSite {
		a := actual[line.Method]
		out = append(out, MethodDifference{Method: line.Method, Label: line.Label, System: line.Amount, Actual: a, Difference: a.SubChange(line.Amount)})
	}
	return out
}

func pgDate(day time.Time) pgtype.Date { return pgtype.Date{Time: day, Valid: true} }

func pgTimestamp(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
