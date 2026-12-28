package reports

import (
	"context"
	"math"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/daterange"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// 项目用时要反映这个人现在的水平：按单数取最近一批，不按月份，也不拿全部历史去平均。
const (
	timingWindow     = 30  // 最近多少单算现在的水平，再往前同样多单作对比
	timingMinSamples = 20  // 少于这么多单不显示
	timingDays       = 180 // 更早的单不再代表现在
	timingMinMinutes = 5   // 开单就结账的单没有记到真实时间
	timingMaxMinutes = 360 // 忘了结账的单
	timingMinPeople  = 3   // 只有一两个人做过时，全店数会露出另一个人的用时
	regularLimit     = 8
	regularMinVisits = 2
)

// StaffHistoryInput 指定要看哪位员工。
type StaffHistoryInput struct {
	StaffID uuid.UUID `json:"staff_id"`
}

// StaffItemTiming 是一个项目最近的用时，单位分钟；单数不够时各项为空。
type StaffItemTiming struct {
	Samples         int64  `json:"samples" doc:"近 180 天内能算用时的最近几单，最多 30"`
	Minutes         *int64 `json:"minutes" nullable:"true" doc:"最近这些单的中位数；不到 20 单为空"`
	PreviousMinutes *int64 `json:"previous_minutes" nullable:"true" doc:"再往前 30 单的中位数；不到 20 单为空"`
	StoreMinutes    *int64 `json:"store_minutes" nullable:"true" doc:"全店每人最近 30 单合在一起的中位数；不到 3 个人或 20 单为空"`
}

// StaffItemHistory 是员工做过的一个服务项目。
type StaffItemHistory struct {
	ItemID      uuid.UUID       `json:"item_id"`
	ItemName    string          `json:"item_name"`
	LeadCount   int64           `json:"lead_count" doc:"主做（第一个岗位）的次数"`
	AssistCount int64           `json:"assist_count" doc:"在其他岗位协助的次数"`
	Timing      StaffItemTiming `json:"timing"`
}

// StaffCustomerCounts 是员工主做过的顾客人数，不含未识别顾客。
type StaffCustomerCounts struct {
	Served     int64 `json:"served"`
	Designated int64 `json:"designated" doc:"指定过这位员工的人数"`
	Repeat     int64 `json:"repeat" doc:"在两个以上营业日找这位员工做过的人数"`
}

// StaffRegular 是常找这位员工的一位顾客。
type StaffRegular struct {
	CustomerID uuid.UUID `json:"customer_id"`
	Name       *string   `json:"name" nullable:"true"`
	Visits     int64     `json:"visits" doc:"来过的营业日数"`
	LastVisit  string    `json:"last_visit" format:"date"`
}

// StaffHistory 是员工档案里的累计记录：做过的项目和主做过的顾客。
type StaffHistory struct {
	Items     []StaffItemHistory  `json:"items" doc:"做得多的在前，主做和协助都算"`
	Customers StaffCustomerCounts `json:"customers"`
	Regulars  []StaffRegular      `json:"regulars" doc:"来过两次以上的顾客，最多 8 位；只含调用者看得到的顾客"`
}

func getStaffHistory(ctx context.Context, env ops.Env, in *StaffHistoryInput) (*StaffHistory, error) {
	if err := daterange.CheckStaff(env.Caller, perm.PerformanceView, in.StaffID); err != nil {
		return nil, err
	}
	storeID := env.Caller.StoreID
	if _, err := staff.References(ctx, env.Q, storeID, []uuid.UUID{in.StaffID}); err != nil {
		return nil, err
	}
	today, err := settings.BusinessDate(ctx, env.Q, storeID, env.Now)
	if err != nil {
		return nil, err
	}
	items, err := env.Q.StaffItemHistory(ctx, dbgen.StaffItemHistoryParams{
		StoreID: storeID, StaffID: in.StaffID, Since: pgDate(today.AddDate(0, 0, -timingDays)),
		MinMinutes: timingMinMinutes, MaxMinutes: timingMaxMinutes, WindowSize: timingWindow,
	})
	if err != nil {
		return nil, err
	}
	out := &StaffHistory{Items: make([]StaffItemHistory, 0, len(items)), Regulars: []StaffRegular{}}
	for _, row := range items {
		view := StaffItemHistory{ItemID: row.ItemID, ItemName: row.ItemName, LeadCount: row.LeadCount, AssistCount: row.AssistCount}
		view.Timing.Samples = row.Samples
		view.Timing.Minutes = enoughMinutes(row.Samples, row.MedianMinutes)
		view.Timing.PreviousMinutes = enoughMinutes(row.PreviousSamples, row.PreviousMedianMinutes)
		if row.StorePeople >= timingMinPeople {
			view.Timing.StoreMinutes = enoughMinutes(row.StoreSamples, row.StoreMedianMinutes)
		}
		out.Items = append(out.Items, view)
	}

	customers, err := env.Q.StaffCustomerHistory(ctx, dbgen.StaffCustomerHistoryParams{StoreID: storeID, StaffID: in.StaffID})
	if err != nil {
		return nil, err
	}
	// 人数是这位员工自己的成绩，都算；名字按查看顾客的权限和范围给。
	canView, self := env.Caller.ScopeFilter(perm.CustomerView)
	for _, row := range customers {
		out.Customers.Served++
		if row.Designated {
			out.Customers.Designated++
		}
		if row.Visits < regularMinVisits {
			continue
		}
		out.Customers.Repeat++
		visible := canView && (self == nil || (row.ResponsibleStaffID != nil && *row.ResponsibleStaffID == *self))
		if visible && len(out.Regulars) < regularLimit {
			out.Regulars = append(out.Regulars, StaffRegular{CustomerID: row.ID, Name: row.Name, Visits: row.Visits, LastVisit: dayKey(row.LastVisit.Time)})
		}
	}
	return out, nil
}

// enoughMinutes 单数够才给出四舍五入到整分钟的用时。
func enoughMinutes(samples int64, minutes float64) *int64 {
	if samples < timingMinSamples {
		return nil
	}
	rounded := int64(math.Round(minutes))
	return &rounded
}
