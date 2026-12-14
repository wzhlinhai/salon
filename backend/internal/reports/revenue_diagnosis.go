package reports

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/paymethod"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

const (
	diagnosisTopLimit          = 5
	diagnosisAftersaleRowLimit = 1000
	uncategorizedLabel         = "未分类"
)

// RevenueDiagnosisInput 是营业额变化因果归因诊断的查询参数。
type RevenueDiagnosisInput struct {
	From         string  `json:"from" format:"date" doc:"目标期开始营业日 YYYY-MM-DD（最多 92 天）"`
	To           string  `json:"to" format:"date" doc:"目标期结束营业日 YYYY-MM-DD（最多 92 天）"`
	BaselineFrom *string `json:"baseline_from,omitempty" format:"date" doc:"对比基期开始营业日 YYYY-MM-DD；与 baseline_to 同时省略时自动取紧邻目标期之前等长营业日区间"`
	BaselineTo   *string `json:"baseline_to,omitempty" format:"date" doc:"对比基期结束营业日 YYYY-MM-DD；与 baseline_from 同时省略时自动取紧邻目标期之前等长营业日区间"`
}

// DiagnosisPeriod 表示一次诊断中的营业日区间。
type DiagnosisPeriod struct {
	From         string `json:"from" format:"date"`
	To           string `json:"to" format:"date"`
	Days         int    `json:"days"`
	AutoComputed bool   `json:"auto_computed,omitempty" doc:"基期是否由系统按目标期长度自动向前推算"`
}

// VolumeVsTicketBreakdown 是单量与客单价拆解，以及现收与耗卡构成。
type VolumeVsTicketBreakdown struct {
	BaselineOrders          int64        `json:"baseline_orders" doc:"基期净结账单数（结账减撤单）"`
	TargetOrders            int64        `json:"target_orders" doc:"目标期净结账单数（结账减撤单）"`
	OrdersDelta             int64        `json:"orders_delta" doc:"净结账单数变化"`
	BaselineCheckouts       int64        `json:"baseline_checkouts"`
	TargetCheckouts         int64        `json:"target_checkouts"`
	BaselineVoids           int64        `json:"baseline_voids"`
	TargetVoids             int64        `json:"target_voids"`
	VoidsDelta              int64        `json:"voids_delta"`
	BaselineRevenue         money.Change `json:"baseline_revenue" doc:"基期服务单净实收合计"`
	TargetRevenue           money.Change `json:"target_revenue" doc:"目标期服务单净实收合计"`
	RevenueDelta            money.Change `json:"revenue_delta" doc:"服务单净实收变化"`
	RevenueDeltaPct         *string      `json:"revenue_delta_pct" nullable:"true" doc:"营收变化百分比（基期为零时为空）"`
	BaselineAOV             money.Change `json:"baseline_aov" doc:"基期客单价"`
	TargetAOV               money.Change `json:"target_aov" doc:"目标期客单价"`
	AOVDelta                money.Change `json:"aov_delta" doc:"客单价变化"`
	VolumeEffect            money.Change `json:"volume_effect" doc:"单量变化对营收的贡献额"`
	TicketEffect            money.Change `json:"ticket_effect" doc:"客单价变化对营收的贡献额（与 volume_effect 之和等于 revenue_delta）"`
	BaselineCashDigital     money.Change `json:"baseline_cash_digital" doc:"基期现场收款净额（现金/银联/微信/支付宝）"`
	TargetCashDigital       money.Change `json:"target_cash_digital" doc:"目标期现场收款净额（现金/银联/微信/支付宝）"`
	CashDigitalDelta        money.Change `json:"cash_digital_delta" doc:"现场收款净额变化"`
	BaselineCardConsumption money.Change `json:"baseline_card_consumption" doc:"基期耗卡与扣次合计"`
	TargetCardConsumption   money.Change `json:"target_card_consumption" doc:"目标期耗卡与扣次合计"`
	CardConsumptionDelta    money.Change `json:"card_consumption_delta" doc:"耗卡与扣次合计变化"`
	BaselineCardSales       money.Change `json:"baseline_card_sales" doc:"基期售卡与卖红包收款"`
	TargetCardSales         money.Change `json:"target_card_sales" doc:"目标期售卡与卖红包收款"`
	CardSalesDelta          money.Change `json:"card_sales_delta" doc:"售卡与卖红包收款变化"`
}

// DecliningItem 是一个营收下滑的服务项目或商品。
type DecliningItem struct {
	ItemID          uuid.UUID    `json:"item_id"`
	ItemName        string       `json:"item_name"`
	ItemKind        string       `json:"item_kind" enum:"service,goods"`
	CategoryName    string       `json:"category_name"`
	BaselineTimes   int64        `json:"baseline_times"`
	TargetTimes     int64        `json:"target_times"`
	TimesDelta      int64        `json:"times_delta"`
	BaselineRevenue money.Change `json:"baseline_revenue"`
	TargetRevenue   money.Change `json:"target_revenue"`
	RevenueDelta    money.Change `json:"revenue_delta"`
	ShareOfDropPct  *string      `json:"share_of_drop_pct" nullable:"true" doc:"占全店营收下滑额的百分比（未下滑时为空）"`
}

// DecliningCategory 是一个营收下滑的项目类别。
type DecliningCategory struct {
	CategoryID      *uuid.UUID   `json:"category_id" nullable:"true"`
	CategoryName    string       `json:"category_name"`
	BaselineTimes   int64        `json:"baseline_times"`
	TargetTimes     int64        `json:"target_times"`
	TimesDelta      int64        `json:"times_delta"`
	BaselineRevenue money.Change `json:"baseline_revenue"`
	TargetRevenue   money.Change `json:"target_revenue"`
	RevenueDelta    money.Change `json:"revenue_delta"`
	ShareOfDropPct  *string      `json:"share_of_drop_pct" nullable:"true" doc:"占全店营收下滑额的百分比（未下滑时为空）"`
}

// ItemCategoryAttribution 是按项目和类别汇总的下滑归因。
type ItemCategoryAttribution struct {
	TopDecliningItems      []DecliningItem     `json:"top_declining_items"`
	TopDecliningCategories []DecliningCategory `json:"top_declining_categories"`
}

// DecliningStylist 是一位业绩下滑的员工汇总（仅含员工姓名与编号，不含顾客信息）。
type DecliningStylist struct {
	StaffID             uuid.UUID    `json:"staff_id"`
	StaffName           string       `json:"staff_name"`
	Active              bool         `json:"active"`
	BaselinePerformance money.Change `json:"baseline_performance"`
	TargetPerformance   money.Change `json:"target_performance"`
	PerformanceDelta    money.Change `json:"performance_delta"`
	BaselinePunchDays   int64        `json:"baseline_punch_days"`
	TargetPunchDays     int64        `json:"target_punch_days"`
	PunchDaysDelta      int64        `json:"punch_days_delta"`
	BaselineGuests      string       `json:"baseline_guests"`
	TargetGuests        string       `json:"target_guests"`
}

// StylistCapacityAttribution 是发型师产能与考勤出勤归因。
type StylistCapacityAttribution struct {
	CurrentActiveStaff   int64              `json:"current_active_staff" doc:"当前在职员工总数"`
	BaselineWorkingStaff int64              `json:"baseline_working_staff" doc:"基期有出勤或有业绩的员工数"`
	TargetWorkingStaff   int64              `json:"target_working_staff" doc:"目标期有出勤或有业绩的员工数"`
	WorkingStaffDelta    int64              `json:"working_staff_delta"`
	BaselinePunchDays    int64              `json:"baseline_punch_days" doc:"基期有效打卡人天数"`
	TargetPunchDays      int64              `json:"target_punch_days" doc:"目标期有效打卡人天数"`
	PunchDaysDelta       int64              `json:"punch_days_delta"`
	BaselinePunchHours   string             `json:"baseline_punch_hours" doc:"基期打卡跨度总小时数（一位小数）"`
	TargetPunchHours     string             `json:"target_punch_hours" doc:"目标期打卡跨度总小时数（一位小数）"`
	PunchHoursDelta      string             `json:"punch_hours_delta" doc:"打卡跨度小时数变化"`
	TopDecliningStylists []DecliningStylist `json:"top_declining_stylists"`
}

// ChannelRefundShock 是团购渠道核销与售后退款/返工冲击归因。
type ChannelRefundShock struct {
	BaselineGroupbuyRevenue     money.Change `json:"baseline_groupbuy_revenue"`
	TargetGroupbuyRevenue       money.Change `json:"target_groupbuy_revenue"`
	GroupbuyRevenueDelta        money.Change `json:"groupbuy_revenue_delta"`
	BaselineRedeemedCoupons     int64        `json:"baseline_redeemed_coupons"`
	TargetRedeemedCoupons       int64        `json:"target_redeemed_coupons"`
	RedeemedCouponsDelta        int64        `json:"redeemed_coupons_delta"`
	BaselineUnlinkedCoupons     int64        `json:"baseline_unlinked_coupons" doc:"基期已核销但未关联单据的团购券数"`
	TargetUnlinkedCoupons       int64        `json:"target_unlinked_coupons" doc:"目标期已核销但未关联单据的团购券数"`
	BaselineAftersaleRefundAmt  money.Change `json:"baseline_aftersale_refund_amount"`
	TargetAftersaleRefundAmt    money.Change `json:"target_aftersale_refund_amount"`
	AftersaleRefundAmtDelta     money.Change `json:"aftersale_refund_amount_delta"`
	BaselineAftersaleRefundCnt  int64        `json:"baseline_aftersale_refund_count"`
	TargetAftersaleRefundCnt    int64        `json:"target_aftersale_refund_count"`
	AftersaleRefundCntDelta     int64        `json:"aftersale_refund_count_delta"`
	BaselineAftersaleRedoCount  int64        `json:"baseline_aftersale_redo_count" doc:"基期已通过的返工与补修次数"`
	TargetAftersaleRedoCount    int64        `json:"target_aftersale_redo_count" doc:"目标期已通过的返工与补修次数"`
	AftersaleRedoCountDelta     int64        `json:"aftersale_redo_count_delta"`
	TargetPendingAftersaleCount int64        `json:"target_pending_aftersale_count"`
}

// CustomerCohortRetention 是新老客群拆分与预付卡池拖累归因（不含顾客个人隐私）。
type CustomerCohortRetention struct {
	BaselineNewCustomers       int64        `json:"baseline_new_customers"`
	TargetNewCustomers         int64        `json:"target_new_customers"`
	NewCustomersDelta          int64        `json:"new_customers_delta"`
	BaselineNewCustomerRevenue money.Change `json:"baseline_new_customer_revenue"`
	TargetNewCustomerRevenue   money.Change `json:"target_new_customer_revenue"`
	NewCustomerRevenueDelta    money.Change `json:"new_customer_revenue_delta"`
	BaselineReturningRevenue   money.Change `json:"baseline_returning_revenue" doc:"基期老客与散客服务营收"`
	TargetReturningRevenue     money.Change `json:"target_returning_revenue" doc:"目标期老客与散客服务营收"`
	ReturningRevenueDelta      money.Change `json:"returning_revenue_delta"`
	BaselineUnidentifiedOrders int64        `json:"baseline_unidentified_orders"`
	TargetUnidentifiedOrders   int64        `json:"target_unidentified_orders"`
	UnidentifiedOrdersDelta    int64        `json:"unidentified_orders_delta"`
	ActivePrepaidCards         int64        `json:"active_prepaid_cards" doc:"当前仍有余额或次数的活跃卡张数"`
	ExpiringCardsIn30Days      int64        `json:"expiring_cards_in_30_days" doc:"当前起 30 天内到期的活跃卡张数"`
	BaselineCardRefundCount    int64        `json:"baseline_card_refund_count" doc:"基期退卡清零张数"`
	TargetCardRefundCount      int64        `json:"target_card_refund_count" doc:"目标期退卡清零张数"`
	CardRefundCountDelta       int64        `json:"card_refund_count_delta"`
	BaselineCardRefundAmount   money.Change `json:"baseline_card_refund_amount"`
	TargetCardRefundAmount     money.Change `json:"target_card_refund_amount"`
	CardRefundAmountDelta      money.Change `json:"card_refund_amount_delta"`
	BaselineOpeningStoredValue money.Change `json:"baseline_opening_stored_value" doc:"基期期初全店储值余额池（本金加赠送金）"`
	TargetOpeningStoredValue   money.Change `json:"target_opening_stored_value" doc:"目标期期初全店储值余额池（本金加赠送金）"`
	OpeningStoredValueDelta    money.Change `json:"opening_stored_value_delta"`
}

// RevenueDriver 是按影响程度排序的确定性归因结论条目。
type RevenueDriver struct {
	Rank         int           `json:"rank"`
	Dimension    string        `json:"dimension"`
	Title        string        `json:"title"`
	ImpactAmount *money.Change `json:"impact_amount" nullable:"true"`
	Summary      string        `json:"summary"`
}

// DiagnosisFollowup 是建议的后续排查动作。
type DiagnosisFollowup struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
}

// RevenueDiagnosis 是营业额变化的五维确定性因果归因诊断结果。
type RevenueDiagnosis struct {
	Period             DiagnosisPeriod            `json:"period"`
	Baseline           DiagnosisPeriod            `json:"baseline"`
	VolumeVsTicket     VolumeVsTicketBreakdown    `json:"volume_vs_ticket"`
	Items              ItemCategoryAttribution    `json:"items"`
	Stylists           StylistCapacityAttribution `json:"stylists"`
	ChannelAndRefunds  ChannelRefundShock         `json:"channel_and_refunds"`
	CustomerCohort     CustomerCohortRetention    `json:"customer_cohort"`
	PrimaryDrivers     []RevenueDriver            `json:"primary_drivers"`
	SuggestedFollowups []DiagnosisFollowup        `json:"suggested_followups"`
}

func diagnoseRevenueDrop(ctx context.Context, env ops.Env, in *RevenueDiagnosisInput) (*RevenueDiagnosis, error) {
	targetRange, err := dateRange(env.Caller, perm.ReportView, in.From, in.To)
	if err != nil {
		return nil, err
	}
	targetDays := daysBetween(targetRange.From, targetRange.To) + 1

	var baseFrom, baseTo time.Time
	autoBaseline := false
	hasBaseFrom := in.BaselineFrom != nil && *in.BaselineFrom != ""
	hasBaseTo := in.BaselineTo != nil && *in.BaselineTo != ""
	switch {
	case hasBaseFrom != hasBaseTo:
		return nil, ops.Rule("对比基期的开始和结束营业日需同时填写")
	case hasBaseFrom && hasBaseTo:
		baseRange, err := dateRange(env.Caller, perm.ReportView, *in.BaselineFrom, *in.BaselineTo)
		if err != nil {
			return nil, err
		}
		baseFrom, baseTo = baseRange.From, baseRange.To
	default:
		autoBaseline = true
		baseTo = targetRange.From.AddDate(0, 0, -1)
		baseFrom = baseTo.AddDate(0, 0, -(targetDays - 1))
	}
	baseDays := daysBetween(baseFrom, baseTo) + 1

	// 分支 1：量价拆解与现金/耗卡构成（复用 loadBusinessDays，恒定查询次数）
	targetBiz, err := aggregateBusiness(ctx, env, targetRange.From, targetRange.To)
	if err != nil {
		return nil, err
	}
	baseBiz, err := aggregateBusiness(ctx, env, baseFrom, baseTo)
	if err != nil {
		return nil, err
	}
	vvt := buildVolumeVsTicket(baseBiz, targetBiz)
	totalDropFen := vvt.RevenueDelta.Fen()

	// 分支 2：服务项目与类别归因
	itemAttr, err := buildItemCategoryAttribution(ctx, env, baseFrom, baseTo, targetRange.From, targetRange.To, totalDropFen)
	if err != nil {
		return nil, err
	}

	// 分支 3：发型师产能与考勤出勤
	stylistAttr, err := buildStylistCapacity(ctx, env, baseFrom, baseTo, targetRange.From, targetRange.To)
	if err != nil {
		return nil, err
	}

	// 分支 4：团购渠道与售后冲击
	channelShock, err := buildChannelAndRefundShock(ctx, env, baseFrom, baseTo, targetRange.From, targetRange.To, baseBiz, targetBiz)
	if err != nil {
		return nil, err
	}

	// 分支 5：新老客群拆分与预付卡池拖累
	cohort, err := buildCustomerCohort(ctx, env, baseFrom, baseTo, targetRange.From, targetRange.To, baseBiz, targetBiz)
	if err != nil {
		return nil, err
	}

	out := &RevenueDiagnosis{
		Period: DiagnosisPeriod{
			From: dayKey(targetRange.From),
			To:   dayKey(targetRange.To),
			Days: targetDays,
		},
		Baseline: DiagnosisPeriod{
			From:         dayKey(baseFrom),
			To:           dayKey(baseTo),
			Days:         baseDays,
			AutoComputed: autoBaseline,
		},
		VolumeVsTicket:    vvt,
		Items:             itemAttr,
		Stylists:          stylistAttr,
		ChannelAndRefunds: channelShock,
		CustomerCohort:    cohort,
	}
	out.PrimaryDrivers = rankPrimaryDrivers(out)
	out.SuggestedFollowups = buildSuggestedFollowups(out)
	return out, nil
}

func aggregateBusiness(ctx context.Context, env ops.Env, from, to time.Time) (*businessAccum, error) {
	days, err := loadBusinessDays(ctx, env, from, to)
	if err != nil {
		return nil, err
	}
	total := newBusinessAccum()
	for _, acc := range days {
		total.add(acc)
	}
	return total, nil
}

func onSiteTotal(acc *businessAccum) money.Change {
	var sum money.SignedTotal
	for _, m := range paymethod.OnSite() {
		sum = sum.Add(acc.values[string(m.Code)].Change())
	}
	return sum.Change()
}

func cardConsumptionTotal(acc *businessAccum) money.Change {
	var sum money.SignedTotal
	sum = sum.Add(acc.cards[string(paymethod.CardPrincipal)].Change())
	sum = sum.Add(acc.cards[string(paymethod.CardBonus)].Change())
	sum = sum.Add(acc.values[string(paymethod.Count)].Change())
	return sum.Change()
}

func buildVolumeVsTicket(base, target *businessAccum) VolumeVsTicketBreakdown {
	baseOrders := base.checkout - base.void
	targetOrders := target.checkout - target.void
	baseRev := base.service.Change()
	targetRev := target.service.Change()
	revDeltaFen := targetRev.Fen() - baseRev.Fen()
	revDelta := money.ChangeFromFen(revDeltaFen)

	baseAOV := computeAOV(baseRev.Fen(), baseOrders)
	targetAOV := computeAOV(targetRev.Fen(), targetOrders)
	aovDelta := money.ChangeFromFen(targetAOV.Fen() - baseAOV.Fen())

	var volumeEffectFen, ticketEffectFen int64
	if baseOrders > 0 && targetOrders > 0 {
		// 精确分解：单量效应 = (N1 - N0) * (R0 / N0) 四舍五入到分，客单价效应 = 总差额 - 单量效应，确保严格加总守恒。
		volumeEffectFen = int64(math.Round(float64(targetOrders-baseOrders) * float64(baseRev.Fen()) / float64(baseOrders)))
		ticketEffectFen = revDeltaFen - volumeEffectFen
	} else {
		volumeEffectFen = revDeltaFen
		ticketEffectFen = 0
	}

	baseCash := onSiteTotal(base)
	targetCash := onSiteTotal(target)
	baseCardCons := cardConsumptionTotal(base)
	targetCardCons := cardConsumptionTotal(target)
	baseSales := base.sales.Change()
	targetSales := target.sales.Change()

	return VolumeVsTicketBreakdown{
		BaselineOrders:          baseOrders,
		TargetOrders:            targetOrders,
		OrdersDelta:             targetOrders - baseOrders,
		BaselineCheckouts:       base.checkout,
		TargetCheckouts:         target.checkout,
		BaselineVoids:           base.void,
		TargetVoids:             target.void,
		VoidsDelta:              target.void - base.void,
		BaselineRevenue:         baseRev,
		TargetRevenue:           targetRev,
		RevenueDelta:            revDelta,
		RevenueDeltaPct:         percentDelta(baseRev.Fen(), revDeltaFen),
		BaselineAOV:             baseAOV,
		TargetAOV:               targetAOV,
		AOVDelta:                aovDelta,
		VolumeEffect:            money.ChangeFromFen(volumeEffectFen),
		TicketEffect:            money.ChangeFromFen(ticketEffectFen),
		BaselineCashDigital:     baseCash,
		TargetCashDigital:       targetCash,
		CashDigitalDelta:        money.ChangeFromFen(targetCash.Fen() - baseCash.Fen()),
		BaselineCardConsumption: baseCardCons,
		TargetCardConsumption:   targetCardCons,
		CardConsumptionDelta:    money.ChangeFromFen(targetCardCons.Fen() - baseCardCons.Fen()),
		BaselineCardSales:       baseSales,
		TargetCardSales:         targetSales,
		CardSalesDelta:          money.ChangeFromFen(targetSales.Fen() - baseSales.Fen()),
	}
}

func computeAOV(revFen, orders int64) money.Change {
	if orders <= 0 {
		return money.ChangeFromFen(0)
	}
	return money.ChangeFromFen(int64(math.Round(float64(revFen) / float64(orders))))
}

func percentDelta(baseFen, deltaFen int64) *string {
	if baseFen == 0 {
		return nil
	}
	pct := float64(deltaFen) * 100.0 / float64(baseFen)
	s := strconv.FormatFloat(pct, 'f', 2, 64)
	return &s
}

func shareOfDrop(deltaFen, totalDropFen int64) *string {
	if totalDropFen >= 0 || deltaFen >= 0 {
		return nil
	}
	pct := float64(deltaFen) * 100.0 / float64(totalDropFen)
	s := strconv.FormatFloat(pct, 'f', 2, 64)
	return &s
}

func buildItemCategoryAttribution(
	ctx context.Context,
	env ops.Env,
	baseFrom, baseTo, targetFrom, targetTo time.Time,
	totalDropFen int64,
) (ItemCategoryAttribution, error) {
	storeID := env.Caller.StoreID
	baseRows, err := env.Q.ItemReport(ctx, dbgen.ItemReportParams{StoreID: storeID, DateFrom: pgDate(baseFrom), DateTo: pgDate(baseTo)})
	if err != nil {
		return ItemCategoryAttribution{}, err
	}
	targetRows, err := env.Q.ItemReport(ctx, dbgen.ItemReportParams{StoreID: storeID, DateFrom: pgDate(targetFrom), DateTo: pgDate(targetTo)})
	if err != nil {
		return ItemCategoryAttribution{}, err
	}
	items, err := env.Q.ListItems(ctx, storeID)
	if err != nil {
		return ItemCategoryAttribution{}, err
	}
	categories, err := env.Q.ListItemCategories(ctx, storeID)
	if err != nil {
		return ItemCategoryAttribution{}, err
	}

	catNameByID := make(map[uuid.UUID]string, len(categories))
	for _, c := range categories {
		catNameByID[c.ID] = c.Name
	}
	itemCatID := make(map[uuid.UUID]*uuid.UUID, len(items))
	for _, it := range items {
		itemCatID[it.ID] = it.CategoryID
	}

	type itemState struct {
		id        uuid.UUID
		name      string
		kind      string
		catID     *uuid.UUID
		catName   string
		baseTimes int64
		tgtTimes  int64
		baseFen   int64
		tgtFen    int64
	}
	byItem := map[uuid.UUID]*itemState{}
	ensureItem := func(id uuid.UUID, name, kind string) *itemState {
		st := byItem[id]
		if st == nil {
			cid := itemCatID[id]
			cname := uncategorizedLabel
			if cid != nil {
				if n, ok := catNameByID[*cid]; ok {
					cname = n
				}
			}
			st = &itemState{id: id, name: name, kind: kind, catID: cid, catName: cname}
			byItem[id] = st
		}
		return st
	}

	for _, r := range baseRows {
		paid, err := change(r.Paid)
		if err != nil {
			return ItemCategoryAttribution{}, err
		}
		st := ensureItem(r.ItemID, r.ItemName, r.ItemKind)
		st.baseTimes += r.Times
		st.baseFen += paid.Fen()
	}
	for _, r := range targetRows {
		paid, err := change(r.Paid)
		if err != nil {
			return ItemCategoryAttribution{}, err
		}
		st := ensureItem(r.ItemID, r.ItemName, r.ItemKind)
		st.tgtTimes += r.Times
		st.tgtFen += paid.Fen()
	}

	type catState struct {
		id        *uuid.UUID
		name      string
		baseTimes int64
		tgtTimes  int64
		baseFen   int64
		tgtFen    int64
	}
	byCat := map[string]*catState{}
	decliningItems := make([]DecliningItem, 0)
	for _, st := range byItem {
		catKey := ""
		if st.catID != nil {
			catKey = st.catID.String()
		}
		cs := byCat[catKey]
		if cs == nil {
			cs = &catState{id: st.catID, name: st.catName}
			byCat[catKey] = cs
		}
		cs.baseTimes += st.baseTimes
		cs.tgtTimes += st.tgtTimes
		cs.baseFen += st.baseFen
		cs.tgtFen += st.tgtFen

		deltaFen := st.tgtFen - st.baseFen
		if deltaFen < 0 {
			decliningItems = append(decliningItems, DecliningItem{
				ItemID:          st.id,
				ItemName:        st.name,
				ItemKind:        st.kind,
				CategoryName:    st.catName,
				BaselineTimes:   st.baseTimes,
				TargetTimes:     st.tgtTimes,
				TimesDelta:      st.tgtTimes - st.baseTimes,
				BaselineRevenue: money.ChangeFromFen(st.baseFen),
				TargetRevenue:   money.ChangeFromFen(st.tgtFen),
				RevenueDelta:    money.ChangeFromFen(deltaFen),
				ShareOfDropPct:  shareOfDrop(deltaFen, totalDropFen),
			})
		}
	}

	sort.Slice(decliningItems, func(i, j int) bool {
		di, dj := decliningItems[i].RevenueDelta.Fen(), decliningItems[j].RevenueDelta.Fen()
		if di != dj {
			return di < dj
		}
		if decliningItems[i].ItemName != decliningItems[j].ItemName {
			return decliningItems[i].ItemName < decliningItems[j].ItemName
		}
		return decliningItems[i].ItemID.String() < decliningItems[j].ItemID.String()
	})
	if len(decliningItems) > diagnosisTopLimit {
		decliningItems = decliningItems[:diagnosisTopLimit]
	}

	decliningCats := make([]DecliningCategory, 0)
	for _, cs := range byCat {
		deltaFen := cs.tgtFen - cs.baseFen
		if deltaFen < 0 {
			decliningCats = append(decliningCats, DecliningCategory{
				CategoryID:      cs.id,
				CategoryName:    cs.name,
				BaselineTimes:   cs.baseTimes,
				TargetTimes:     cs.tgtTimes,
				TimesDelta:      cs.tgtTimes - cs.baseTimes,
				BaselineRevenue: money.ChangeFromFen(cs.baseFen),
				TargetRevenue:   money.ChangeFromFen(cs.tgtFen),
				RevenueDelta:    money.ChangeFromFen(deltaFen),
				ShareOfDropPct:  shareOfDrop(deltaFen, totalDropFen),
			})
		}
	}
	sort.Slice(decliningCats, func(i, j int) bool {
		di, dj := decliningCats[i].RevenueDelta.Fen(), decliningCats[j].RevenueDelta.Fen()
		if di != dj {
			return di < dj
		}
		return decliningCats[i].CategoryName < decliningCats[j].CategoryName
	})
	if len(decliningCats) > diagnosisTopLimit {
		decliningCats = decliningCats[:diagnosisTopLimit]
	}

	return ItemCategoryAttribution{
		TopDecliningItems:      decliningItems,
		TopDecliningCategories: decliningCats,
	}, nil
}

type punchSummary struct {
	daysByStaff map[uuid.UUID]int64
	totalDays   int64
	totalHours  float64
}

func summarizePunches(punches []dbgen.Punch) punchSummary {
	type daySpan struct {
		first, last time.Time
		count       int
	}
	type staffDay struct {
		staffID uuid.UUID
		day     string
	}
	spans := map[staffDay]*daySpan{}
	for _, p := range punches {
		if p.VoidedAt.Valid {
			continue
		}
		key := staffDay{staffID: p.StaffID, day: dayKey(p.BusinessDate.Time)}
		sp := spans[key]
		if sp == nil {
			spans[key] = &daySpan{first: p.At.Time, last: p.At.Time, count: 1}
			continue
		}
		if p.At.Time.Before(sp.first) {
			sp.first = p.At.Time
		}
		if p.At.Time.After(sp.last) {
			sp.last = p.At.Time
		}
		sp.count++
	}
	out := punchSummary{daysByStaff: map[uuid.UUID]int64{}}
	for key, sp := range spans {
		out.daysByStaff[key.staffID]++
		out.totalDays++
		if sp.count >= 2 && sp.last.After(sp.first) {
			out.totalHours += sp.last.Sub(sp.first).Hours()
		}
	}
	return out
}

func buildStylistCapacity(
	ctx context.Context,
	env ops.Env,
	baseFrom, baseTo, targetFrom, targetTo time.Time,
) (StylistCapacityAttribution, error) {
	storeID := env.Caller.StoreID
	staffRows, err := env.Q.ListStaff(ctx, storeID)
	if err != nil {
		return StylistCapacityAttribution{}, err
	}
	basePerf, err := env.Q.StaffPerformance(ctx, dbgen.StaffPerformanceParams{StoreID: storeID, DateFrom: pgDate(baseFrom), DateTo: pgDate(baseTo)})
	if err != nil {
		return StylistCapacityAttribution{}, err
	}
	targetPerf, err := env.Q.StaffPerformance(ctx, dbgen.StaffPerformanceParams{StoreID: storeID, DateFrom: pgDate(targetFrom), DateTo: pgDate(targetTo)})
	if err != nil {
		return StylistCapacityAttribution{}, err
	}
	baseGuests, err := env.Q.StaffGuestVisits(ctx, dbgen.StaffGuestVisitsParams{StoreID: storeID, DateFrom: pgDate(baseFrom), DateTo: pgDate(baseTo)})
	if err != nil {
		return StylistCapacityAttribution{}, err
	}
	targetGuests, err := env.Q.StaffGuestVisits(ctx, dbgen.StaffGuestVisitsParams{StoreID: storeID, DateFrom: pgDate(targetFrom), DateTo: pgDate(targetTo)})
	if err != nil {
		return StylistCapacityAttribution{}, err
	}
	basePunchRows, err := env.Q.AttendancePunches(ctx, dbgen.AttendancePunchesParams{StoreID: storeID, FirstDay: pgDate(baseFrom), LastDay: pgDate(baseTo)})
	if err != nil {
		return StylistCapacityAttribution{}, err
	}
	targetPunchRows, err := env.Q.AttendancePunches(ctx, dbgen.AttendancePunchesParams{StoreID: storeID, FirstDay: pgDate(targetFrom), LastDay: pgDate(targetTo)})
	if err != nil {
		return StylistCapacityAttribution{}, err
	}

	staffMeta := make(map[uuid.UUID]dbgen.Staff, len(staffRows))
	var currentActive int64
	for _, s := range staffRows {
		staffMeta[s.ID] = s
		if s.Active {
			currentActive++
		}
	}

	basePunch := summarizePunches(basePunchRows)
	targetPunch := summarizePunches(targetPunchRows)

	type stylistState struct {
		id         uuid.UUID
		baseFen    int64
		tgtFen     int64
		baseGuests int64
		tgtGuests  int64
	}
	byStaff := map[uuid.UUID]*stylistState{}
	baseWorking := map[uuid.UUID]bool{}
	targetWorking := map[uuid.UUID]bool{}

	for id := range basePunch.daysByStaff {
		baseWorking[id] = true
	}
	for id := range targetPunch.daysByStaff {
		targetWorking[id] = true
	}
	ensureStaff := func(id uuid.UUID) *stylistState {
		st := byStaff[id]
		if st == nil {
			st = &stylistState{id: id}
			byStaff[id] = st
		}
		return st
	}
	for _, r := range basePerf {
		if r.StaffID == nil || r.Kind != "item" {
			continue
		}
		amt, err := change(r.Amount)
		if err != nil {
			return StylistCapacityAttribution{}, err
		}
		ensureStaff(*r.StaffID).baseFen += amt.Fen()
		if amt.Fen() != 0 {
			baseWorking[*r.StaffID] = true
		}
	}
	for _, r := range targetPerf {
		if r.StaffID == nil || r.Kind != "item" {
			continue
		}
		amt, err := change(r.Amount)
		if err != nil {
			return StylistCapacityAttribution{}, err
		}
		ensureStaff(*r.StaffID).tgtFen += amt.Fen()
		if amt.Fen() != 0 {
			targetWorking[*r.StaffID] = true
		}
	}
	for _, r := range baseGuests {
		if r.StaffID == nil {
			continue
		}
		g, err := parseShare(r.Total)
		if err != nil {
			return StylistCapacityAttribution{}, err
		}
		ensureStaff(*r.StaffID).baseGuests += g
	}
	for _, r := range targetGuests {
		if r.StaffID == nil {
			continue
		}
		g, err := parseShare(r.Total)
		if err != nil {
			return StylistCapacityAttribution{}, err
		}
		ensureStaff(*r.StaffID).tgtGuests += g
	}

	declining := make([]DecliningStylist, 0)
	for id, st := range byStaff {
		deltaFen := st.tgtFen - st.baseFen
		if deltaFen >= 0 {
			continue
		}
		meta := staffMeta[id]
		bDays := basePunch.daysByStaff[id]
		tDays := targetPunch.daysByStaff[id]
		declining = append(declining, DecliningStylist{
			StaffID:             id,
			StaffName:           meta.Name,
			Active:              meta.Active,
			BaselinePerformance: money.ChangeFromFen(st.baseFen),
			TargetPerformance:   money.ChangeFromFen(st.tgtFen),
			PerformanceDelta:    money.ChangeFromFen(deltaFen),
			BaselinePunchDays:   bDays,
			TargetPunchDays:     tDays,
			PunchDaysDelta:      tDays - bDays,
			BaselineGuests:      formatShare(st.baseGuests),
			TargetGuests:        formatShare(st.tgtGuests),
		})
	}
	sort.Slice(declining, func(i, j int) bool {
		di, dj := declining[i].PerformanceDelta.Fen(), declining[j].PerformanceDelta.Fen()
		if di != dj {
			return di < dj
		}
		if declining[i].StaffName != declining[j].StaffName {
			return declining[i].StaffName < declining[j].StaffName
		}
		return declining[i].StaffID.String() < declining[j].StaffID.String()
	})
	if len(declining) > diagnosisTopLimit {
		declining = declining[:diagnosisTopLimit]
	}

	baseHours := math.Round(basePunch.totalHours*10) / 10
	targetHours := math.Round(targetPunch.totalHours*10) / 10
	deltaHours := math.Round((targetHours-baseHours)*10) / 10

	return StylistCapacityAttribution{
		CurrentActiveStaff:   currentActive,
		BaselineWorkingStaff: int64(len(baseWorking)),
		TargetWorkingStaff:   int64(len(targetWorking)),
		WorkingStaffDelta:    int64(len(targetWorking)) - int64(len(baseWorking)),
		BaselinePunchDays:    basePunch.totalDays,
		TargetPunchDays:      targetPunch.totalDays,
		PunchDaysDelta:       targetPunch.totalDays - basePunch.totalDays,
		BaselinePunchHours:   strconv.FormatFloat(baseHours, 'f', 1, 64),
		TargetPunchHours:     strconv.FormatFloat(targetHours, 'f', 1, 64),
		PunchHoursDelta:      strconv.FormatFloat(deltaHours, 'f', 1, 64),
		TopDecliningStylists: declining,
	}, nil
}

func countRedemptions(rows []dbgen.CouponRedemption) (redeemed, unlinked int64) {
	for _, r := range rows {
		if r.Status == "redeemed" {
			redeemed++
			if r.OrderID == nil {
				unlinked++
			}
		}
	}
	return redeemed, unlinked
}

func countAftersales(rows []dbgen.Aftersale) (refunds, redos, pending int64) {
	for _, a := range rows {
		switch a.Status {
		case "pending":
			pending++
		case "approved":
			switch a.Type {
			case "partial_refund", "full_refund":
				refunds++
			case "redo", "repair":
				redos++
			}
		}
	}
	return refunds, redos, pending
}

func buildChannelAndRefundShock(
	ctx context.Context,
	env ops.Env,
	baseFrom, baseTo, targetFrom, targetTo time.Time,
	baseBiz, targetBiz *businessAccum,
) (ChannelRefundShock, error) {
	storeID := env.Caller.StoreID
	bounds, err := settings.BusinessDayDeadlines(ctx, env.Q, storeID, []time.Time{
		baseFrom.AddDate(0, 0, -1), baseTo,
		targetFrom.AddDate(0, 0, -1), targetTo,
	})
	if err != nil {
		return ChannelRefundShock{}, err
	}
	baseRedRows, err := env.Q.ListRedemptions(ctx, dbgen.ListRedemptionsParams{
		StoreID:  storeID,
		FromTime: pgtype.Timestamptz{Time: bounds[0], Valid: true},
		ToTime:   pgtype.Timestamptz{Time: bounds[1], Valid: true},
	})
	if err != nil {
		return ChannelRefundShock{}, err
	}
	targetRedRows, err := env.Q.ListRedemptions(ctx, dbgen.ListRedemptionsParams{
		StoreID:  storeID,
		FromTime: pgtype.Timestamptz{Time: bounds[2], Valid: true},
		ToTime:   pgtype.Timestamptz{Time: bounds[3], Valid: true},
	})
	if err != nil {
		return ChannelRefundShock{}, err
	}
	baseAftersales, err := env.Q.ListAftersales(ctx, dbgen.ListAftersalesParams{
		StoreID:  storeID,
		DateFrom: pgDate(baseFrom),
		DateTo:   pgDate(baseTo),
		RowLimit: diagnosisAftersaleRowLimit,
	})
	if err != nil {
		return ChannelRefundShock{}, err
	}
	targetAftersales, err := env.Q.ListAftersales(ctx, dbgen.ListAftersalesParams{
		StoreID:  storeID,
		DateFrom: pgDate(targetFrom),
		DateTo:   pgDate(targetTo),
		RowLimit: diagnosisAftersaleRowLimit,
	})
	if err != nil {
		return ChannelRefundShock{}, err
	}

	baseRed, baseUnlinked := countRedemptions(baseRedRows)
	targetRed, targetUnlinked := countRedemptions(targetRedRows)
	baseRefCnt, baseRedoCnt, _ := countAftersales(baseAftersales)
	targetRefCnt, targetRedoCnt, targetPending := countAftersales(targetAftersales)

	baseGB := baseBiz.values[string(paymethod.Groupbuy)].Change()
	targetGB := targetBiz.values[string(paymethod.Groupbuy)].Change()
	baseRefAmt := baseBiz.aftersale.Change()
	targetRefAmt := targetBiz.aftersale.Change()

	return ChannelRefundShock{
		BaselineGroupbuyRevenue:     baseGB,
		TargetGroupbuyRevenue:       targetGB,
		GroupbuyRevenueDelta:        money.ChangeFromFen(targetGB.Fen() - baseGB.Fen()),
		BaselineRedeemedCoupons:     baseRed,
		TargetRedeemedCoupons:       targetRed,
		RedeemedCouponsDelta:        targetRed - baseRed,
		BaselineUnlinkedCoupons:     baseUnlinked,
		TargetUnlinkedCoupons:       targetUnlinked,
		BaselineAftersaleRefundAmt:  baseRefAmt,
		TargetAftersaleRefundAmt:    targetRefAmt,
		AftersaleRefundAmtDelta:     money.ChangeFromFen(targetRefAmt.Fen() - baseRefAmt.Fen()),
		BaselineAftersaleRefundCnt:  baseRefCnt,
		TargetAftersaleRefundCnt:    targetRefCnt,
		AftersaleRefundCntDelta:     targetRefCnt - baseRefCnt,
		BaselineAftersaleRedoCount:  baseRedoCnt,
		TargetAftersaleRedoCount:    targetRedoCnt,
		AftersaleRedoCountDelta:     targetRedoCnt - baseRedoCnt,
		TargetPendingAftersaleCount: targetPending,
	}, nil
}

func summarizeCustomerSource(rows []dbgen.CustomerSourceReportRow) (newCount int64, newRev money.Change, err error) {
	var total money.SignedTotal
	for _, r := range rows {
		newCount += r.NewCustomers
		v, err := change(r.Revenue)
		if err != nil {
			return 0, money.Change{}, err
		}
		total = total.Add(v)
	}
	return newCount, total.Change(), nil
}

func summarizeCardRefunds(rows []dbgen.ReportCardRefundsRow) (count int64, amount money.Change, err error) {
	var total money.SignedTotal
	for _, r := range rows {
		count += r.RefundCount
		v, err := change(r.RefundAmount)
		if err != nil {
			return 0, money.Change{}, err
		}
		total = total.Add(v)
	}
	return count, total.Change(), nil
}

func sumOpeningStoredValue(row dbgen.ReportStoredValueOpeningRow) (money.Change, error) {
	p, err := change(row.Principal)
	if err != nil {
		return money.Change{}, err
	}
	b, err := change(row.Bonus)
	if err != nil {
		return money.Change{}, err
	}
	return money.ChangeFromFen(p.Fen() + b.Fen()), nil
}

func buildCustomerCohort(
	ctx context.Context,
	env ops.Env,
	baseFrom, baseTo, targetFrom, targetTo time.Time,
	baseBiz, targetBiz *businessAccum,
) (CustomerCohortRetention, error) {
	storeID := env.Caller.StoreID
	baseSrcRows, err := env.Q.CustomerSourceReport(ctx, dbgen.CustomerSourceReportParams{StoreID: storeID, DateFrom: pgDate(baseFrom), DateTo: pgDate(baseTo)})
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	targetSrcRows, err := env.Q.CustomerSourceReport(ctx, dbgen.CustomerSourceReportParams{StoreID: storeID, DateFrom: pgDate(targetFrom), DateTo: pgDate(targetTo)})
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	baseUnid, err := env.Q.UnidentifiedCheckoutOrders(ctx, dbgen.UnidentifiedCheckoutOrdersParams{StoreID: storeID, DateFrom: pgDate(baseFrom), DateTo: pgDate(baseTo)})
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	targetUnid, err := env.Q.UnidentifiedCheckoutOrders(ctx, dbgen.UnidentifiedCheckoutOrdersParams{StoreID: storeID, DateFrom: pgDate(targetFrom), DateTo: pgDate(targetTo)})
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	today, err := settings.BusinessDate(ctx, env.Q, storeID, env.Now)
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	cardTotals, err := env.Q.ReportCardBalanceTotals(ctx, dbgen.ReportCardBalanceTotalsParams{StoreID: storeID, Today: pgDate(today)})
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	baseCardRefRows, err := env.Q.ReportCardRefunds(ctx, dbgen.ReportCardRefundsParams{StoreID: storeID, DateFrom: pgDate(baseFrom), DateTo: pgDate(baseTo)})
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	targetCardRefRows, err := env.Q.ReportCardRefunds(ctx, dbgen.ReportCardRefundsParams{StoreID: storeID, DateFrom: pgDate(targetFrom), DateTo: pgDate(targetTo)})
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	baseOpenRow, err := env.Q.ReportStoredValueOpening(ctx, dbgen.ReportStoredValueOpeningParams{StoreID: storeID, DateFrom: pgDate(baseFrom)})
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	targetOpenRow, err := env.Q.ReportStoredValueOpening(ctx, dbgen.ReportStoredValueOpeningParams{StoreID: storeID, DateFrom: pgDate(targetFrom)})
	if err != nil {
		return CustomerCohortRetention{}, err
	}

	baseNewCnt, baseNewRev, err := summarizeCustomerSource(baseSrcRows)
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	targetNewCnt, targetNewRev, err := summarizeCustomerSource(targetSrcRows)
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	baseCardRefCnt, baseCardRefAmt, err := summarizeCardRefunds(baseCardRefRows)
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	targetCardRefCnt, targetCardRefAmt, err := summarizeCardRefunds(targetCardRefRows)
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	baseOpenVal, err := sumOpeningStoredValue(baseOpenRow)
	if err != nil {
		return CustomerCohortRetention{}, err
	}
	targetOpenVal, err := sumOpeningStoredValue(targetOpenRow)
	if err != nil {
		return CustomerCohortRetention{}, err
	}

	baseRetRev := money.ChangeFromFen(baseBiz.service.Change().Fen() - baseNewRev.Fen())
	targetRetRev := money.ChangeFromFen(targetBiz.service.Change().Fen() - targetNewRev.Fen())

	return CustomerCohortRetention{
		BaselineNewCustomers:       baseNewCnt,
		TargetNewCustomers:         targetNewCnt,
		NewCustomersDelta:          targetNewCnt - baseNewCnt,
		BaselineNewCustomerRevenue: baseNewRev,
		TargetNewCustomerRevenue:   targetNewRev,
		NewCustomerRevenueDelta:    money.ChangeFromFen(targetNewRev.Fen() - baseNewRev.Fen()),
		BaselineReturningRevenue:   baseRetRev,
		TargetReturningRevenue:     targetRetRev,
		ReturningRevenueDelta:      money.ChangeFromFen(targetRetRev.Fen() - baseRetRev.Fen()),
		BaselineUnidentifiedOrders: baseUnid,
		TargetUnidentifiedOrders:   targetUnid,
		UnidentifiedOrdersDelta:    targetUnid - baseUnid,
		ActivePrepaidCards:         cardTotals.Cards,
		ExpiringCardsIn30Days:      cardTotals.ExpiringIn30Days,
		BaselineCardRefundCount:    baseCardRefCnt,
		TargetCardRefundCount:      targetCardRefCnt,
		CardRefundCountDelta:       targetCardRefCnt - baseCardRefCnt,
		BaselineCardRefundAmount:   baseCardRefAmt,
		TargetCardRefundAmount:     targetCardRefAmt,
		CardRefundAmountDelta:      money.ChangeFromFen(targetCardRefAmt.Fen() - baseCardRefAmt.Fen()),
		BaselineOpeningStoredValue: baseOpenVal,
		TargetOpeningStoredValue:   targetOpenVal,
		OpeningStoredValueDelta:    money.ChangeFromFen(targetOpenVal.Fen() - baseOpenVal.Fen()),
	}, nil
}

type scoredDriver struct {
	score  int64
	driver RevenueDriver
}

func changePtr(c money.Change) *money.Change { return &c }

func rankPrimaryDrivers(d *RevenueDiagnosis) []RevenueDriver {
	var candidates []scoredDriver

	vvt := d.VolumeVsTicket
	if vvt.VolumeEffect.Fen() < 0 {
		candidates = append(candidates, scoredDriver{
			score: -vvt.VolumeEffect.Fen(),
			driver: RevenueDriver{
				Dimension:    "volume",
				Title:        "客单量下滑",
				ImpactAmount: changePtr(vvt.VolumeEffect),
				Summary:      fmt.Sprintf("净结账单数从 %d 单降至 %d 单（变化 %d 单），拉低营收 %s 元", vvt.BaselineOrders, vvt.TargetOrders, vvt.OrdersDelta, vvt.VolumeEffect.Format()),
			},
		})
	}
	if vvt.TicketEffect.Fen() < 0 {
		candidates = append(candidates, scoredDriver{
			score: -vvt.TicketEffect.Fen(),
			driver: RevenueDriver{
				Dimension:    "ticket",
				Title:        "客单价下滑",
				ImpactAmount: changePtr(vvt.TicketEffect),
				Summary:      fmt.Sprintf("客单价从 %s 元降至 %s 元（变化 %s 元），拉低营收 %s 元", vvt.BaselineAOV.Format(), vvt.TargetAOV.Format(), vvt.AOVDelta.Format(), vvt.TicketEffect.Format()),
			},
		})
	}
	if len(d.Items.TopDecliningItems) > 0 {
		top := d.Items.TopDecliningItems[0]
		candidates = append(candidates, scoredDriver{
			score: -top.RevenueDelta.Fen(),
			driver: RevenueDriver{
				Dimension:    "item",
				Title:        fmt.Sprintf("核心项目「%s」下滑", top.ItemName),
				ImpactAmount: changePtr(top.RevenueDelta),
				Summary:      fmt.Sprintf("项目「%s」营收变化 %s 元（从 %s 元至 %s 元，次/件数从 %d 至 %d）", top.ItemName, top.RevenueDelta.Format(), top.BaselineRevenue.Format(), top.TargetRevenue.Format(), top.BaselineTimes, top.TargetTimes),
			},
		})
	}
	if len(d.Stylists.TopDecliningStylists) > 0 {
		top := d.Stylists.TopDecliningStylists[0]
		candidates = append(candidates, scoredDriver{
			score: -top.PerformanceDelta.Fen(),
			driver: RevenueDriver{
				Dimension:    "stylist",
				Title:        fmt.Sprintf("发型师「%s」业绩下滑", top.StaffName),
				ImpactAmount: changePtr(top.PerformanceDelta),
				Summary:      fmt.Sprintf("员工「%s」项目业绩变化 %s 元（从 %s 元至 %s 元，出勤打卡人天从 %d 至 %d）", top.StaffName, top.PerformanceDelta.Format(), top.BaselinePerformance.Format(), top.TargetPerformance.Format(), top.BaselinePunchDays, top.TargetPunchDays),
			},
		})
	}
	if d.ChannelAndRefunds.GroupbuyRevenueDelta.Fen() < 0 {
		delta := d.ChannelAndRefunds.GroupbuyRevenueDelta
		candidates = append(candidates, scoredDriver{
			score: -delta.Fen(),
			driver: RevenueDriver{
				Dimension:    "groupbuy",
				Title:        "团购核销抵扣减少",
				ImpactAmount: changePtr(delta),
				Summary:      fmt.Sprintf("团购抵扣从 %s 元降至 %s 元（变化 %s 元）", d.ChannelAndRefunds.BaselineGroupbuyRevenue.Format(), d.ChannelAndRefunds.TargetGroupbuyRevenue.Format(), delta.Format()),
			},
		})
	}
	if d.ChannelAndRefunds.AftersaleRefundAmtDelta.Fen() > 0 {
		impact := money.ChangeFromFen(-d.ChannelAndRefunds.AftersaleRefundAmtDelta.Fen())
		candidates = append(candidates, scoredDriver{
			score: d.ChannelAndRefunds.AftersaleRefundAmtDelta.Fen(),
			driver: RevenueDriver{
				Dimension:    "aftersale",
				Title:        "售后退款增加",
				ImpactAmount: changePtr(impact),
				Summary:      fmt.Sprintf("售后退款额从 %s 元升至 %s 元（增加 %s 元，退款笔数从 %d 至 %d）", d.ChannelAndRefunds.BaselineAftersaleRefundAmt.Format(), d.ChannelAndRefunds.TargetAftersaleRefundAmt.Format(), d.ChannelAndRefunds.AftersaleRefundAmtDelta.Format(), d.ChannelAndRefunds.BaselineAftersaleRefundCnt, d.ChannelAndRefunds.TargetAftersaleRefundCnt),
			},
		})
	}
	if d.CustomerCohort.NewCustomerRevenueDelta.Fen() < 0 {
		delta := d.CustomerCohort.NewCustomerRevenueDelta
		candidates = append(candidates, scoredDriver{
			score: -delta.Fen(),
			driver: RevenueDriver{
				Dimension:    "new_customers",
				Title:        "新客拉新营收下滑",
				ImpactAmount: changePtr(delta),
				Summary:      fmt.Sprintf("新客数从 %d 人降至 %d 人，新客营收变化 %s 元", d.CustomerCohort.BaselineNewCustomers, d.CustomerCohort.TargetNewCustomers, delta.Format()),
			},
		})
	}
	if d.CustomerCohort.ReturningRevenueDelta.Fen() < 0 {
		delta := d.CustomerCohort.ReturningRevenueDelta
		candidates = append(candidates, scoredDriver{
			score: -delta.Fen(),
			driver: RevenueDriver{
				Dimension:    "returning_customers",
				Title:        "老客与散客复购下滑",
				ImpactAmount: changePtr(delta),
				Summary:      fmt.Sprintf("老客与散客服务营收从 %s 元降至 %s 元（变化 %s 元）", d.CustomerCohort.BaselineReturningRevenue.Format(), d.CustomerCohort.TargetReturningRevenue.Format(), delta.Format()),
			},
		})
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].driver.Dimension < candidates[j].driver.Dimension
	})

	if len(candidates) == 0 {
		title := "营业额保持稳定或增长"
		summary := fmt.Sprintf("服务单净实收从 %s 元变化至 %s 元（变化 %s 元），未发现明显下滑驱动项", vvt.BaselineRevenue.Format(), vvt.TargetRevenue.Format(), vvt.RevenueDelta.Format())
		return []RevenueDriver{{
			Rank:         1,
			Dimension:    "stable",
			Title:        title,
			ImpactAmount: changePtr(vvt.RevenueDelta),
			Summary:      summary,
		}}
	}

	limit := min(len(candidates), diagnosisTopLimit)
	drivers := make([]RevenueDriver, 0, limit)
	for i := range limit {
		drv := candidates[i].driver
		drv.Rank = i + 1
		drivers = append(drivers, drv)
	}
	return drivers
}

func buildSuggestedFollowups(d *RevenueDiagnosis) []DiagnosisFollowup {
	followups := make([]DiagnosisFollowup, 0, 4)
	if d.ChannelAndRefunds.TargetUnlinkedCoupons > 0 {
		followups = append(followups, DiagnosisFollowup{
			Action: "排查未关联单据的团购券",
			Reason: fmt.Sprintf("目标期有 %d 张已核销团购券未关联单据，可能低估了实际团购营收或漏开单", d.ChannelAndRefunds.TargetUnlinkedCoupons),
		})
	}
	if d.CustomerCohort.ExpiringCardsIn30Days > 0 {
		followups = append(followups, DiagnosisFollowup{
			Action: "调 get_card_balance_report 跟进即将到期卡",
			Reason: fmt.Sprintf("当前有 %d 张活跃预付卡将在 30 天内到期，适合安排老客回访促活", d.CustomerCohort.ExpiringCardsIn30Days),
		})
	}
	if d.ChannelAndRefunds.TargetAftersaleRedoCount > d.ChannelAndRefunds.BaselineAftersaleRedoCount || d.ChannelAndRefunds.AftersaleRefundAmtDelta.Fen() > 0 {
		followups = append(followups, DiagnosisFollowup{
			Action: "调 list_aftersales 复盘售后与返工明细",
			Reason: fmt.Sprintf("目标期售后退款 %s 元、返工补修 %d 次，建议核对服务质量与客诉原因", d.ChannelAndRefunds.TargetAftersaleRefundAmt.Format(), d.ChannelAndRefunds.TargetAftersaleRedoCount),
		})
	}
	if d.VolumeVsTicket.RevenueDelta.Fen() < 0 {
		followups = append(followups, DiagnosisFollowup{
			Action: "如需超过 92 天的长期走势对比，可使用数据分析工具（analyze_data）进一步分析",
			Reason: fmt.Sprintf("目标期较基期营收变化 %s 元，长周期同比有助于区分季节性波动与结构性下滑", d.VolumeVsTicket.RevenueDelta.Format()),
		})
	}
	return followups
}
