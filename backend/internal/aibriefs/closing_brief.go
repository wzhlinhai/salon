package aibriefs

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/closing"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/postingguard"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// SubjectClosingDay 是日结营业日的对象类别。
const SubjectClosingDay = "closing_day"

var closingDayNamespace = uuid.MustParse("c2b7b1f0-8a5c-4b84-9f31-1e6c3f4c82d1")

// ClosingDaySubjectID 按门店与营业日生成稳定的日结对象编号，同一营业日的提醒和交办共用这一个编号。
func ClosingDaySubjectID(storeID uuid.UUID, businessDate time.Time) uuid.UUID {
	return uuid.NewSHA1(closingDayNamespace, []byte(storeID.String()+":"+businessDate.Format("2006-01-02")))
}

// dayText 是给模型看的日期写法，汇总照抄时员工读得顺；内部计算仍用 BusinessDate。
func dayText(day time.Time) string {
	return fmt.Sprintf("%d月%d日", day.Month(), day.Day())
}

// ClosingBriefFacts 是当日汇总里昨日日结部分的事实，全部由代码计算。
// 为零的次数和金额不给模型，免得汇总里写「作废0，未入账0笔」。
type ClosingBriefFacts struct {
	BusinessDate string                   `json:"-"`
	Day          string                   `json:"business_date"`
	HadBusiness  bool                     `json:"had_business"`
	Closed       bool                     `json:"closed"`
	Differences  []ClosingBriefDifference `json:"differences,omitempty"`
	VoidCount    int64                    `json:"void_count,omitempty"`
	Unrecorded   ClosingBriefUnrecorded   `json:"unrecorded,omitzero"`
	Actions      ClosingBriefActionCounts `json:"actions,omitzero"`
}

// ClosingBriefDifference 是一种收款方式的不为零差额。
type ClosingBriefDifference struct {
	Method string       `json:"method"`
	Label  string       `json:"label"`
	Amount money.Change `json:"amount"`
}

// ClosingBriefUnrecorded 是未记收款方式的笔数和金额。
type ClosingBriefUnrecorded struct {
	Count  int64        `json:"count"`
	Amount money.Change `json:"amount"`
}

// IsZero 供 omitzero 判断：没有未记收款方式的就整项不给。
func (u ClosingBriefUnrecorded) IsZero() bool { return u.Count == 0 }

// ClosingBriefActionCounts 是昨天营业日内几类操作日志的次数。
type ClosingBriefActionCounts struct {
	AdjustCard       int `json:"adjust_card,omitempty"`
	RepriceOrderItem int `json:"reprice_order_item,omitempty"`
	RemoveOrderItem  int `json:"remove_order_item,omitempty"`
	SetPaidItemStaff int `json:"set_paid_item_staff,omitempty"`
}

func (c ClosingBriefActionCounts) any() bool {
	return c.AdjustCard > 0 || c.RepriceOrderItem > 0 || c.RemoveOrderItem > 0 || c.SetPaidItemStaff > 0
}

// BuildClosingBriefFacts 计算昨日日结简报的事实；没有值得说的事时返回 nil。
// 口径沿用旧 closing_yesterday_brief：没日结、有对账差额、有删单/调卡/改价/删项目/结账后改做。
func BuildClosingBriefFacts(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, businessDate, now time.Time) (*ClosingBriefFacts, error) {
	businessDate = settings.Date(businessDate)
	yesterday := businessDate.AddDate(0, 0, -1)
	env := ops.Env{Now: now, Caller: ops.Caller{StoreID: storeID}, Q: q}
	days, err := closing.BusinessDaysIn(ctx, env, yesterday, yesterday)
	if err != nil {
		return nil, err
	}
	hadBusiness := len(days) > 0
	system, err := closing.SystemFiguresForDay(ctx, env, yesterday)
	if err != nil {
		return nil, err
	}
	current, closed, err := closing.CurrentDayClose(ctx, env, yesterday)
	if err != nil {
		return nil, err
	}
	var differences []ClosingBriefDifference
	if closed {
		for _, line := range current.Differences {
			if line.Difference.IsZero() {
				continue
			}
			differences = append(differences, ClosingBriefDifference{Method: line.Method, Label: line.Label, Amount: line.Difference})
		}
	}
	actions, err := closingActionCounts(ctx, q, storeID, yesterday)
	if err != nil {
		return nil, err
	}
	selected := (hadBusiness && !closed) || len(differences) > 0 || system.VoidCount > 0 || system.Unrecorded.Count > 0 || actions.any()
	if !selected {
		return nil, nil
	}
	return &ClosingBriefFacts{
		BusinessDate: yesterday.Format(settings.DateLayout),
		Day:          dayText(yesterday),
		HadBusiness:  hadBusiness,
		Closed:       closed,
		Differences:  differences,
		VoidCount:    system.VoidCount,
		Unrecorded:   ClosingBriefUnrecorded{Count: system.Unrecorded.Count, Amount: system.Unrecorded.Amount},
		Actions:      actions,
	}, nil
}

func closingActionCounts(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, yesterday time.Time) (ClosingBriefActionCounts, error) {
	var out ClosingBriefActionCounts
	actions := []string{"adjust_card", "reprice_order_item", "remove_order_item", "set_paid_item_staff"}
	// 时间窗在自然日两端各放宽两天，换算后的营业日仍只取 yesterday。
	windowFrom := time.Date(yesterday.Year(), yesterday.Month(), yesterday.Day(), 0, 0, 0, 0, settings.Location).AddDate(0, 0, -2)
	windowTo := windowFrom.AddDate(0, 0, 5)
	rows, err := q.ClosingAuditActions(ctx, dbgen.ClosingAuditActionsParams{
		StoreID: storeID, Actions: actions,
		WindowFrom: pgtype.Timestamptz{Time: windowFrom, Valid: true},
		WindowTo:   pgtype.Timestamptz{Time: windowTo, Valid: true},
	})
	if err != nil {
		return out, err
	}
	if len(rows) == 0 {
		return out, nil
	}
	times := make([]time.Time, len(rows))
	for i, row := range rows {
		times[i] = row.At.Time
	}
	days, err := settings.BusinessDates(ctx, q, storeID, times)
	if err != nil {
		return out, err
	}
	for i, row := range rows {
		if !days[i].Equal(yesterday) {
			continue
		}
		switch row.Action {
		case "adjust_card":
			out.AdjustCard++
		case "reprice_order_item":
			out.RepriceOrderItem++
		case "remove_order_item":
			out.RemoveOrderItem++
		case "set_paid_item_staff":
			out.SetPaidItemStaff++
		}
	}
	return out, nil
}

// ClosingDayBySubject 按门店和对象编号反查近 31 个营业日内的日结状态；对不上返回 found=false。
func ClosingDayBySubject(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, subjectID uuid.UUID) (day time.Time, closed bool, found bool, err error) {
	today, err := settings.BusinessDate(ctx, q, storeID, now)
	if err != nil {
		return time.Time{}, false, false, err
	}
	sealed, err := postingguard.SealedThrough(ctx, q, storeID)
	if err != nil {
		return time.Time{}, false, false, err
	}
	for offset := 0; offset <= 31; offset++ {
		cand := today.AddDate(0, 0, -offset)
		if ClosingDaySubjectID(storeID, cand) != subjectID {
			continue
		}
		env := ops.Env{Now: now, Caller: ops.Caller{StoreID: storeID}, Q: q}
		_, isClosed, err := closing.CurrentDayClose(ctx, env, cand)
		if err != nil {
			return time.Time{}, false, false, err
		}
		// 自动封账不要求先日结；封了的日子不能再日结，和日结过一样不用再跟。
		return cand, isClosed || (sealed != nil && !cand.After(*sealed)), true, nil
	}
	return time.Time{}, false, false, nil
}
