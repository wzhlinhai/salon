// Package settings 是门店设置（ADR-0002）：按门店保存，带生效日期，修改留痕，下单时保存快照。
//
// 业务模块不直接读设置表，而是取某个营业日生效的 Rules（Effective），
// 或者下单时用 TakeSnapshot 保存一份、之后用 LoadSnapshot 读回，历史单据因此不随设置变化。
package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inforce"
	"github.com/wzhlinhai/salon/backend/internal/storetime"
)

// Location 是门店所在时区。P0 只服务中国的门店。
var Location = storetime.Location

// DateLayout 是营业日在接口中的格式。
const DateLayout = time.DateOnly

// Rules 是某个营业日生效的全部门店设置。没有设置的项是系统默认做法。
type Rules struct {
	values map[string]json.RawMessage
}

// rulesFrom 用 values 中的值覆盖系统默认做法。values 中不在目录里的项被忽略。
func rulesFrom(values map[string]json.RawMessage) Rules {
	r := Rules{values: make(map[string]json.RawMessage, len(Catalogue))}
	for _, d := range Catalogue {
		if v, ok := values[d.Key]; ok {
			r.values[d.Key] = v
		} else {
			r.values[d.Key] = defaultJSON(d)
		}
	}
	return r
}

func defaultJSON(d Def) json.RawMessage {
	b, err := json.Marshal(d.Default)
	if err != nil {
		panic(fmt.Sprintf("settings: default of %s: %v", d.Key, err))
	}
	return b
}

// DefaultRules 返回全部是系统默认做法的设置，给不读库的调用方（例如只要提示词指纹的评测）用。
func DefaultRules() Rules { return rulesFrom(nil) }

func (r Rules) decode(key string, v any) {
	if err := json.Unmarshal(r.values[key], v); err != nil {
		panic(fmt.Sprintf("settings: stored %s is invalid: %v", key, err))
	}
}

// text 返回设置 key 的文字值。
func (r Rules) text(key string) string {
	var v string
	r.decode(key, &v)
	return v
}

// integer 返回设置 key 的整数值。
func (r Rules) integer(key string) int {
	var v int
	r.decode(key, &v)
	return v
}

// BusinessHours 返回营业时段。
func (r Rules) BusinessHours() TimeRange {
	var v TimeRange
	r.decode(KeyBusinessHours, &v)
	return v
}

// BusinessDayEnd 返回营业日结束时间（"HH:MM"）：次日这个时刻之前发生的业务算前一天。
func (r Rules) BusinessDayEnd() string {
	return r.text(KeyBusinessDayEnd)
}

// MemberPriceRule 返回会员价与级别价的取价做法。
func (r Rules) MemberPriceRule() string {
	return r.text(KeyMemberPriceRule)
}

// PointsPerRechargeYuan 返回每积一分所需充值本金元数，零表示不积分。
func (r Rules) PointsPerRechargeYuan() int {
	return r.integer(KeyPointsPerRechargeYuan)
}

// change 是一次设置修改中选值用到的部分。
type change struct {
	key       string
	value     json.RawMessage
	isDefault bool
}

// history 是门店各项设置的修改历史，按 key 分组。
type history map[string]inforce.Timeline[change]

// loadHistory 读取门店的设置修改历史；key 不为空时只读这一项。
func loadHistory(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, key *string) (history, error) {
	rows, err := q.SettingHistory(ctx, dbgen.SettingHistoryParams{StoreID: storeID, Key: key})
	if err != nil {
		return nil, err
	}
	changes := make([]inforce.Change[change], 0, len(rows))
	for _, row := range rows {
		changes = append(changes, inforce.Change[change]{
			From: row.EffectiveFrom.Time, SavedAt: row.ChangedAt.Time, ID: row.ID,
			Value: change{key: row.Key, value: row.Value, isDefault: row.IsDefault},
		})
	}
	return inforce.Group(changes, func(c inforce.Change[change]) string { return c.Value.key }), nil
}

// inForce 是一项设置从某一天起执行的值。
type inForce struct {
	value     json.RawMessage
	isDefault bool
	// from 是这次修改的生效日期；没有修改时为零值。
	from time.Time
}

// resolve 把"没有修改"和"恢复默认"都换成目录默认值。
func resolve(d Def, c inforce.Change[change], ok bool) inForce {
	if !ok || c.Value.isDefault {
		return inForce{value: defaultJSON(d), isDefault: true, from: c.From}
	}
	return inForce{value: c.Value.value, from: c.From}
}

// at 返回设置 d 在营业日 day 执行的值。
func (h history) at(d Def, day time.Time) inForce {
	c, ok := h[d.Key].At(day)
	return resolve(d, c, ok)
}

// upcoming 返回设置 d 在营业日 day 之后安排好的值，每个生效日期一条，按日期升序。
func (h history) upcoming(d Def, day time.Time) []inForce {
	var out []inForce
	for _, c := range h[d.Key].After(day) {
		out = append(out, resolve(d, c, true))
	}
	return out
}

// Effective 返回门店在营业日 day 生效的设置。
func Effective(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, day time.Time) (Rules, error) {
	rules, err := EffectiveDays(ctx, q, storeID, []time.Time{day})
	if err != nil {
		return Rules{}, err
	}
	return rules[0], nil
}

// BusinessDate 返回时刻 t 属于哪一个营业日。
// 营业日 D 的结束时间取 D 那天生效的设置：次日结束时间之前的时刻仍属于 D。
func BusinessDate(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, t time.Time) (time.Time, error) {
	days, err := BusinessDates(ctx, q, storeID, []time.Time{t})
	if err != nil {
		return time.Time{}, err
	}
	return days[0], nil
}

// CurrentRules 返回时刻 t 所属营业日和该营业日执行的设置，只读取一次设置历史。
func CurrentRules(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, t time.Time) (time.Time, Rules, error) {
	h, err := loadHistory(ctx, q, storeID, nil)
	if err != nil {
		return time.Time{}, Rules{}, err
	}
	end, err := businessDayEnd(h, t)
	if err != nil {
		return time.Time{}, Rules{}, err
	}
	day := businessDate(t, end)
	return day, rulesAt(h, day), nil
}

func businessDate(t time.Time, end string) time.Time {
	local := t.In(Location)
	today := Date(local)
	prev := today.AddDate(0, 0, -1)
	if local.Format("15:04") < end {
		return prev
	}
	return today
}

// Date 返回 t 在门店时区的日历日期，表示为 UTC 零点。
func Date(t time.Time) time.Time {
	y, m, d := t.In(Location).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func pgDate(d time.Time) pgtype.Date { return pgtype.Date{Time: d, Valid: true} }

// RotationOrderRule 返回每日轮牌队列的初始顺序规则。
func (r Rules) RotationOrderRule() string {
	return r.text(KeyRotationOrderRule)
}

// RotationDesignatedTakesTurn 返回点客服务结账后是否排到队尾。
func (r Rules) RotationDesignatedTakesTurn() string {
	return r.text(KeyRotationDesignatedTakesTurn)
}

// RotationSkipWhenServingDesignated 返回队首正在服务点客时是否自动跳过。
func (r Rules) RotationSkipWhenServingDesignated() string {
	return r.text(KeyRotationSkipWhenServingDesignated)
}

// RotationSkipPolicy 返回被跳过的员工排到队尾还是保留原位。
func (r Rules) RotationSkipPolicy() string {
	return r.text(KeyRotationSkipPolicy)
}

// RotationHalfRule 返回半轮规则：none、by_price 或 by_item。
func (r Rules) RotationHalfRule() string {
	return r.text(KeyRotationHalfRule)
}

// RotationHalfPriceBelow 返回按价格记半轮的实收上限（元），0 表示不按价格判断。
func (r Rules) RotationHalfPriceBelow() int {
	return r.integer(KeyRotationHalfPriceBelow)
}

// CardDeductionOrder 返回卡余额支付先扣本金还是赠送金。
func (r Rules) CardDeductionOrder() string {
	return r.text(KeyCardDeductionOrder)
}

// OthersCardPayment 返回是否允许用别人的卡余额支付。
func (r Rules) OthersCardPayment() string {
	return r.text(KeyOthersCardPayment)
}

// CardCountOrder 返回扣次时先扣购买次数还是赠送次数。
func (r Rules) CardCountOrder() string {
	return r.text(KeyCardCountOrder)
}

// CardSelection 返回未指定卡余额支付的选卡规则。
func (r Rules) CardSelection() string {
	return r.text(KeyCardSelection)
}

// VoidWindowMinutes 返回撤单授权窗口的分钟数，零表示关闭。
func (r Rules) VoidWindowMinutes() int {
	return r.integer(KeyVoidWindowMinutes)
}

// CardRefundBonus 返回退卡赠送金的处理规则。
func (r Rules) CardRefundBonus() string {
	return r.text(KeyCardRefundBonus)
}

// CardRefundFeePercent 返回退卡手续费百分比。
func (r Rules) CardRefundFeePercent() int {
	return r.integer(KeyCardRefundFeePercent)
}

// PerformanceSplit 返回多人分业绩的做法。
func (r Rules) PerformanceSplit() string {
	return r.text(KeyPerformanceSplit)
}

// CommissionSplit 返回多人做同一个项目时提成的分配做法。
func (r Rules) CommissionSplit() string {
	return r.text(KeyCommissionSplit)
}

// GuestCountSplit 返回每张结账单客次的归属做法。
func (r Rules) GuestCountSplit() string {
	return r.text(KeyGuestCountSplit)
}

// PerformanceRatio 返回设置键对应的业绩比例。
func (r Rules) PerformanceRatio(key string) int {
	return r.integer(key)
}

// BusinessDates 批量按 BusinessDate 的相同规则换算时刻，设置历史只查询一次。
func BusinessDates(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, times []time.Time) ([]time.Time, error) {
	h, err := loadHistory(ctx, q, storeID, new(KeyBusinessDayEnd))
	if err != nil {
		return nil, err
	}
	out := make([]time.Time, 0, len(times))
	for _, t := range times {
		// 营业日 D 的结束时间取 D 那天执行的设置：时刻 t 的日历日前一天执行的值。
		end, err := businessDayEnd(h, t)
		if err != nil {
			return nil, err
		}
		out = append(out, businessDate(t, end))
	}
	return out, nil
}

// businessDayEnd 返回时刻 t 换算营业日时使用的营业日结束时间。
func businessDayEnd(h history, t time.Time) (string, error) {
	def, _ := Lookup(KeyBusinessDayEnd)
	var end string
	err := json.Unmarshal(h.at(def, Date(t).AddDate(0, 0, -1)).value, &end)
	return end, err
}

// PayrollAutoLockDay 返回每月自动锁定上个月工资的日期。
func (r Rules) PayrollAutoLockDay() int {
	return r.integer(KeyPayrollAutoLockDay)
}

// AutoSealDays 返回营业日过完几天后自动封账。
func (r Rules) AutoSealDays() int {
	return r.integer(KeyAutoSealDays)
}

// AttendanceGraceMinutes 返回判断迟到、早退的宽限分钟数。
func (r Rules) AttendanceGraceMinutes() int {
	return r.integer(KeyAttendanceGraceMinutes)
}

// BookingMinLeadMinutes 返回顾客自助预约至少提前的分钟数，0 表示不限制。
func (r Rules) BookingMinLeadMinutes() int {
	return r.integer(KeyBookingMinLeadMinutes)
}

// BookingMaxDaysAhead 返回从今天起最多可以预约的天数，0 表示只能约今天。
func (r Rules) BookingMaxDaysAhead() int {
	return r.integer(KeyBookingMaxDaysAhead)
}

// BookingDefaultMinutes 返回没有选择项目时预约默认占用的分钟数。
func (r Rules) BookingDefaultMinutes() int {
	return r.integer(KeyBookingDefaultMinutes)
}

// AftersaleWindowDays 返回售后期限的营业日天数。
func (r Rules) AftersaleWindowDays() int {
	return r.integer(KeyAftersaleWindowDays)
}

// AftersaleApprovalMode 返回售后审批方式：self 或 other。
func (r Rules) AftersaleApprovalMode() string {
	return r.text(KeyAftersaleApprovalMode)
}

// AftersaleDeductPerformance 返回退款默认是否扣业绩。
func (r Rules) AftersaleDeductPerformance() bool {
	return r.text(KeyAftersaleDeductPerformance) == "on"
}

// AftersaleDeductCommission 返回退款默认是否扣提成。
func (r Rules) AftersaleDeductCommission() bool {
	return r.text(KeyAftersaleDeductCommission) == "on"
}

// EffectiveDays 一次加载设置历史，按输入顺序返回各营业日执行的设置。
func EffectiveDays(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, days []time.Time) ([]Rules, error) {
	h, err := loadHistory(ctx, q, storeID, nil)
	if err != nil {
		return nil, err
	}
	out := make([]Rules, len(days))
	for i, day := range days {
		out[i] = rulesAt(h, day)
	}
	return out, nil
}

// rulesAt 返回营业日 day 执行的全部设置。
func rulesAt(h history, day time.Time) Rules {
	values := make(map[string]json.RawMessage, len(Catalogue))
	for _, d := range Catalogue {
		values[d.Key] = h.at(d, day).value
	}
	return rulesFrom(values)
}

// CollectionChannelEnabled 返回该收款通道是否启用。
func (r Rules) CollectionChannelEnabled(code string) bool {
	return r.text("collection_channel_"+code) == "on"
}

// DraftDualConfirm 返回高风险草稿是否需要另一人确认。
func (r Rules) DraftDualConfirm() bool {
	return r.text(KeyDraftDualConfirm) == "on"
}

// BusinessDayDeadline 返回营业日 day 在次日的结束时刻，使用该营业日执行的设置。
func BusinessDayDeadline(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, day time.Time) (time.Time, error) {
	deadlines, err := BusinessDayDeadlines(ctx, q, storeID, []time.Time{day})
	if err != nil {
		return time.Time{}, err
	}
	return deadlines[0], nil
}

// BusinessDayDeadlines 批量按 BusinessDayDeadline 的相同规则换算，设置历史只查询一次。
// 营业日 D 覆盖从 D-1 的结束时刻起、到 D 的结束时刻止（不含）的时间。
func BusinessDayDeadlines(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, days []time.Time) ([]time.Time, error) {
	rules, err := EffectiveDays(ctx, q, storeID, days)
	if err != nil {
		return nil, err
	}
	out := make([]time.Time, len(days))
	for i, day := range days {
		clock, err := time.Parse("15:04", rules[i].BusinessDayEnd())
		if err != nil {
			return nil, err
		}
		next := day.AddDate(0, 0, 1)
		out[i] = time.Date(next.Year(), next.Month(), next.Day(), clock.Hour(), clock.Minute(), 0, 0, Location)
	}
	return out, nil
}

// BusinessDayRange 返回营业日 from 到 to（含）覆盖的时刻范围 [开始, 结束)。
func BusinessDayRange(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, from, to time.Time) (time.Time, time.Time, error) {
	bounds, err := BusinessDayDeadlines(ctx, q, storeID, []time.Time{from.AddDate(0, 0, -1), to})
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return bounds[0], bounds[1], nil
}

// BackfillMaxDays 返回可补录的营业日天数，0 表示只能补录当天。
func (r Rules) BackfillMaxDays() int {
	return r.integer(KeyBackfillMaxDays)
}

// ReceiptPaperWidth 返回小票纸宽，58mm 或 80mm。
func (r Rules) ReceiptPaperWidth() string {
	return r.text(KeyReceiptPaperWidth)
}

// ReceiptHeader 返回小票抬头文字。
func (r Rules) ReceiptHeader() string {
	return r.text(KeyReceiptHeader)
}

// ReceiptFooter 返回小票页尾文字。
func (r Rules) ReceiptFooter() string {
	return r.text(KeyReceiptFooter)
}

// ReceiptShowCustomerName 返回小票是否显示顾客姓名。
func (r Rules) ReceiptShowCustomerName() bool {
	return r.text(KeyReceiptShowCustomerName) == "show"
}

// ReceiptShowStaff 返回小票是否显示服务员工。
func (r Rules) ReceiptShowStaff() bool {
	return r.text(KeyReceiptShowStaff) == "show"
}

// ReceiptShowPayments 返回小票是否显示支付明细。
func (r Rules) ReceiptShowPayments() bool {
	return r.text(KeyReceiptShowPayments) == "show"
}

// ReceiptShowCardBalance 返回小票是否显示卡余额或剩余次数。
func (r Rules) ReceiptShowCardBalance() bool {
	return r.text(KeyReceiptShowCardBalance) == "show"
}
