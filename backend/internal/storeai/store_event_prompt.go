package storeai

import (
	"log/slog"
	"strings"

	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
)

const (
	couponEventPrompt    = "团购券：收到 coupon_redeemed 或 coupon_unlinked → 按门店设置定跟进；跟进定好即办完本事件，到点会有新事件。券自己的跟进到点（payload.payload 没有 request_id）→ 用 get_redemption 或 list_redemptions（按营业日范围、unlinked_only=true）查这张券，未关联就给 redeemed_by 建 inform 交办，due_at 用撤销时限（抖音为 redeemed_at + 1 小时）；coupon_linked 或 coupon_revoked → finish closed。\n"
	handoverEventPrompt  = "跟进到点且事件 payload.payload 带 request_id → 用这个编号调 hand_over，不另开 create_request。\n"
	aftersaleEventPrompt = "售后单：收到 aftersale_created 且仍待审批时，用 list_roles 和 list_staff 查有 aftersales.manage 的在职员工，排除 created_by，优先在班，建 review 交办，options 为 approved 和 rejected；找不到人就挂起。收到 aftersale_resolved 时按事件 payload 的 status 和 type 办：approved 的 redo 或 repair 给 service_staff_ids 中在职的员工建 inform 交办，退款类或被拒绝不通知。用事件的 subject。交办提交成功即办完本事件；整批办完就 finish closed，后续跟进到点或交办结果会有新事件。\n"
	payrollEventPrompt   = "工资锁定前检查：用 payload.payload.month 调 payroll_precheck_facts；已锁定或漏打卡、未关联券、待审批售后三项全 0 时 finish closed；否则给有 payroll.manage 的在职员工和漏打卡员工各建一条 inform 交办，subject_kind 为 payroll_month，subject_id 用事实里的编号，全部办完 finish closed。\n"
	revisitEventPrompt   = "回访清单：调 list_revisit_candidates，沿返回顺序按每人 per_staff 位，按原因调 assign_revisit。script 用「{称呼}」作称呼，说明卡里有余量或好久没来，邀请预约，不写价格承诺、优惠和手机号，不超过 120 字。同一批一次发出全部分配调用；more 为 true 就继续取下一批。没有候选或全部分完时 finish closed。\n"
)

// storeEventPrompt 只选本轮事件用得到的流程，同类事件的固定段顺序始终相同。
func storeEventPrompt(events []dbgen.AiInboxEvent) string {
	var coupon, handover, aftersale, payroll, revisit, trend, trendDraft bool
	for _, event := range events {
		switch event.Kind {
		case EventCouponRedeemed, EventCouponUnlinked, EventCouponLinked, EventCouponRevoked:
			coupon = true
		case EventFollowUpDue:
			handover = true
			coupon = coupon || (event.SubjectKind != nil && *event.SubjectKind == SubjectCouponRedemption)
		case EventAftersaleCreated, EventAftersaleResolved:
			aftersale = true
		case EventPeriodicDue:
			payload, err := inboxevent.DecodePayload[inboxevent.PeriodicDuePayload](event.Payload)
			if err != nil {
				slog.Error("invalid periodic_due event payload", "event_id", event.ID, "err", err)
				continue
			}
			payroll = payroll || payload.PeriodicKey == aibriefs.PayrollPrecheck
			revisit = revisit || payload.PeriodicKey == RevisitList
			trend = trend || payload.PeriodicKey == TrendBrief
			trendDraft = trendDraft || payload.PeriodicKey == TrendDraft
		}
	}
	var prompt strings.Builder
	for _, block := range []struct {
		needed bool
		text   string
	}{
		{coupon, couponEventPrompt},
		{handover, handoverEventPrompt},
		{aftersale, aftersaleEventPrompt},
		{payroll, payrollEventPrompt},
		{revisit, revisitEventPrompt},
		{trend, trendEventPrompt},
		{trendDraft, trendDraftEventPrompt},
	} {
		if block.needed {
			prompt.WriteString(block.text)
		}
	}
	return prompt.String()
}
