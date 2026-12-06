package settings

import (
	"encoding/json"
	"fmt"
)

// 门店 AI 运行的三项设置（ADR-0015）。放在单独文件里，原有设置项的顺序不变。
const (
	// KeyAICouponLinkWaitMinutes 是团购券核销后多久检查是否已关联单据。
	KeyAICouponLinkWaitMinutes = "ai_coupon_link_wait_minutes"
	// KeyAIHandoverRemindMinutes 是交办后多久再提醒、再过同样时间改交。
	KeyAIHandoverRemindMinutes = "ai_handover_remind_minutes"
	// KeyAIHandoverManagerMarginMinutes 是交办离时限不到多少分钟时直接交店长。
	KeyAIHandoverManagerMarginMinutes = "ai_handover_manager_margin_minutes"
	// KeyAIHandoverMaxReminders 是没有时限的交办最多提醒几次。
	KeyAIHandoverMaxReminders = "ai_handover_max_reminders"
	// KeyAIDailyDigestAt 是当日汇总每天发出的时刻。
	KeyAIDailyDigestAt = "ai_daily_digest_at"
	// KeyAIWeeklyDigestWeekday 是每周汇总在星期几发出。
	KeyAIWeeklyDigestWeekday = "ai_weekly_digest_weekday"
	// KeyAIWeeklyDigestAt 是每周汇总发出的时刻。
	KeyAIWeeklyDigestAt = "ai_weekly_digest_at"
	// KeyAIOffDutyNowRedirect 是不在班的收件人的「立即」通知另抄送给谁。
	KeyAIOffDutyNowRedirect = "ai_off_duty_now_redirect"
	// KeyAIRevisitListAt 是每天出回访清单的时刻。
	KeyAIRevisitListAt = "ai_revisit_list_at"
	// KeyAIRevisitLapsedDays 是多少天没来算「好久没来」。
	KeyAIRevisitLapsedDays = "ai_revisit_lapsed_days"
	// KeyAIRevisitCardIdleDays 是卡里有余量的顾客多少天没来才进回访清单。
	KeyAIRevisitCardIdleDays = "ai_revisit_card_idle_days"
	// KeyAIRevisitCooldownDays 是同一位顾客列进回访清单后多少天内不再列。
	KeyAIRevisitCooldownDays = "ai_revisit_cooldown_days"
	// KeyAIRevisitPerStaff 是每位员工每天最多回访几位顾客。
	KeyAIRevisitPerStaff = "ai_revisit_per_staff"
	// KeyAIPayrollPrecheckAt 是每天判断要不要做工资锁定前检查的时刻。
	KeyAIPayrollPrecheckAt = "ai_payroll_precheck_at"
	// KeyAIPayrollPrecheckDays 是工资自动锁定前几天开始提醒检查。
	KeyAIPayrollPrecheckDays = "ai_payroll_precheck_days"
	// KeyAIDailyCostLimitYuan 是本店每个营业日 AI 估算花费的上限（元），0 为不限。
	KeyAIDailyCostLimitYuan = "ai_daily_cost_limit_yuan"
	// KeyAIWrapUpMarginSeconds 是 AI 运行离期限还剩多少秒时开始收尾。
	KeyAIWrapUpMarginSeconds = "ai_wrap_up_margin_seconds"
	// KeyAIBudgetStoreRunCents 是门店 AI 一次运行的花费预算（分），0 为不限。
	KeyAIBudgetStoreRunCents = "ai_budget_store_run_cents"
	// KeyAIBudgetStaffRunCents 是员工 AI 一次后台运行的花费预算（分），0 为不限。
	KeyAIBudgetStaffRunCents = "ai_budget_staff_run_cents"
	// KeyAIBudgetConversationCents 是员工 AI 对话每回答一次的花费预算（分），0 为不限。
	KeyAIBudgetConversationCents = "ai_budget_conversation_cents"
	// KeyAIBudgetSubRunCents 是一个子运行的花费预算（分），0 为不限。
	KeyAIBudgetSubRunCents = "ai_budget_subrun_cents"
	// KeyAIDelegateHintReads 是门店 AI 一次运行直接查了多少次数据后提醒它派子运行去查。
	KeyAIDelegateHintReads = "ai_delegate_hint_reads"
	// KeyAIBrowseDailyPages 是 AI 每个营业日最多打开多少个商家后台页面（ADR-0017）。
	KeyAIBrowseDailyPages = "ai_browse_daily_pages"
)

var aiAgentCatalogue = []Def{
	{
		Group: GroupAI,
		Key:   KeyAICouponLinkWaitMinutes, Label: "团购券核销后多久查关联", Kind: KindInteger, Min: 5, Max: 240, Default: 30,
		Hint: "团购券核销后，过多少分钟还没关联单据就提醒核销的人；单位分钟",
	},
	{
		Group: GroupAI,
		Key:   KeyAIHandoverRemindMinutes, Label: "交办多久没处理再提醒", Kind: KindInteger, Min: 5, Max: 240, Default: 30,
		Hint: "交办给员工后，过多少分钟还没处理就再提醒一次；再过同样时间改交当班同岗位的人；单位分钟",
	},
	{
		Group: GroupAI,
		Key:   KeyAIHandoverManagerMarginMinutes, Label: "交办离时限多久交店长", Kind: KindInteger, Min: 0, Max: 120, Default: 15,
		Hint: "交办的时限还剩不到多少分钟时，直接改交当班店长；单位分钟，0 为不提前交店长",
	},
	{
		Group: GroupAI,
		Key:   KeyAIHandoverMaxReminders, Label: "交办没处理最多提醒几次", Kind: KindInteger, Min: 1, Max: 20, Default: 3,
		Hint: "没有时限的交办，同一位收件人提醒到这个次数还没处理就不再提醒；交办仍留在对方的提醒里；有时限的交办不受此限",
	},
	{
		Group: GroupAI,
		Key:   KeyAIDailyDigestAt, Label: "当日汇总几点发", Kind: KindTime, Default: "09:30",
		Hint: "每天这个时刻把攒下的当日通知和昨日日结合成一条发给员工",
		check: func(raw json.RawMessage) error {
			var s string
			if err := strict(raw, &s); err != nil || !isClock(s) {
				return fmt.Errorf("当日汇总几点的格式是 \"HH:MM\"")
			}
			return nil
		},
	},
	{
		Group: GroupAI,
		Key:   KeyAIWeeklyDigestWeekday, Label: "每周汇总星期几发", Kind: KindChoice, Default: "mon",
		Options: []ChoiceOption{
			{Value: "mon", Label: "周一"}, {Value: "tue", Label: "周二"}, {Value: "wed", Label: "周三"},
			{Value: "thu", Label: "周四"}, {Value: "fri", Label: "周五"}, {Value: "sat", Label: "周六"},
			{Value: "sun", Label: "周日"},
		},
		Hint: "每周汇总在这一天发出",
	},
	{
		Group: GroupAI,
		Key:   KeyAIWeeklyDigestAt, Label: "每周汇总几点发", Kind: KindTime, Default: "09:30",
		Hint: "每周汇总在这一天的这个时刻发出",
		check: func(raw json.RawMessage) error {
			var s string
			if err := strict(raw, &s); err != nil || !isClock(s) {
				return fmt.Errorf("每周汇总几点的格式是 \"HH:MM\"")
			}
			return nil
		},
	},
	{
		Group: GroupAI,
		Key:   KeyAIOffDutyNowRedirect, Label: "不在班的人收到立即通知", Kind: KindChoice, Default: "same_position_then_manager",
		Options: []ChoiceOption{
			{Value: "same_position_then_manager", Label: "当班同岗位，没有就交店长"},
			{Value: "manager", Label: "只交当班店长"},
			{Value: "off", Label: "不改送"},
		},
		Hint: "收件人当时没在上班时，「立即」通知另抄送一份给谁；原收件人照样收到",
	},
	{
		Group: GroupAI,
		Key:   KeyAIRevisitListAt, Label: "回访清单几点出", Kind: KindTime, Default: "09:30",
		Hint: "每天这个时刻 AI 给每位员工挑出今天要回访的顾客，并写好话术",
		check: func(raw json.RawMessage) error {
			var s string
			if err := strict(raw, &s); err != nil || !isClock(s) {
				return fmt.Errorf("回访清单几点出的格式是 \"HH:MM\"")
			}
			return nil
		},
	},
	{
		Group: GroupAI,
		Key:   KeyAIRevisitLapsedDays, Label: "多少天没来算好久没来", Kind: KindInteger, Min: 1, Max: 3650, Default: 60,
		Hint: "顾客超过这么多天没到店，就可能进回访清单；单位天",
	},
	{
		Group: GroupAI,
		Key:   KeyAIRevisitCardIdleDays, Label: "卡里有余量的顾客多少天没来才列", Kind: KindInteger, Min: 0, Max: 365, Default: 14,
		Hint: "有储值或次卡余量的顾客，距上次到店至少这么多天才进回访清单；单位天",
	},
	{
		Group: GroupAI,
		Key:   KeyAIRevisitCooldownDays, Label: "回访过的顾客多久不再列", Kind: KindInteger, Min: 0, Max: 365, Default: 30,
		Hint: "顾客进过回访清单后，这么多天内不再列进；单位天",
	},
	{
		Group: GroupAI,
		Key:   KeyAIRevisitPerStaff, Label: "每位员工每天回访几位", Kind: KindInteger, Min: 0, Max: 20, Default: 3,
		Hint: "每天每位员工的回访清单最多几位顾客；0 为不出回访清单",
	},
	{
		Group: GroupAI,
		Key:   KeyAIPayrollPrecheckAt, Label: "工资锁定前检查几点做", Kind: KindTime, Default: "10:00",
		Hint: "每天这个时刻判断要不要做工资锁定前检查；到了提醒期的第一天才真正检查",
		check: func(raw json.RawMessage) error {
			var s string
			if err := strict(raw, &s); err != nil || !isClock(s) {
				return fmt.Errorf("工资锁定前检查几点做的格式是 \"HH:MM\"")
			}
			return nil
		},
	},
	{
		Group: GroupAI,
		Key:   KeyAIPayrollPrecheckDays, Label: "工资自动锁定前几天提醒检查", Kind: KindInteger, Min: 0, Max: 10, Default: 2,
		Hint: "距工资自动锁定日这么多天内，AI 检查漏打卡、没关联单据的团购券和待审批售后单并提醒；0 为不做",
	},
	{
		Group: GroupAI,
		Key:   KeyAIDailyCostLimitYuan, Label: "AI 每天最多花多少钱", Kind: KindInteger, Min: 0, Max: 1000000, Default: 100,
		Hint: "本店一个营业日里 AI 用掉的估算花费到这个数（元）就不再调用模型：后台运行交还给人，员工对话回复额度用完，并提醒老板一次；按用量页的估算花费算，没配单价的模型不计入；0 为不限；改动最多一分钟后生效",
	},
	{
		Group: GroupAI,
		Key:   KeyAIWrapUpMarginSeconds, Label: "AI 运行离期限多久开始收尾", Kind: KindInteger, Min: 10, Max: 60, Default: 60,
		Hint: "后台运行和员工对话离时限还剩不到这么多秒时，AI 不再查新东西，只做收尾（办完就结束，没办完就写清卡在哪）；后台运行最多按 60 秒算（运行期限的四分之一），员工对话最多按 30 秒算；单位秒",
	},
	{
		Group: GroupAI,
		Key:   KeyAIBudgetStoreRunCents, Label: "门店 AI 一次运行最多花多少钱", Kind: KindInteger, Min: 0, Max: 100000, Default: 300,
		Hint: "门店 AI 一次运行（含它派的子运行）的估算花费到这个数就进入收尾，不再查新东西；按用量页的估算花费算，没配单价的模型不计入；单位分，0 为不限",
	},
	{
		Group: GroupAI,
		Key:   KeyAIBudgetStaffRunCents, Label: "员工 AI 一次运行最多花多少钱", Kind: KindInteger, Min: 0, Max: 100000, Default: 200,
		Hint: "员工 AI 的一次后台运行（含它派的子运行）的估算花费到这个数就进入收尾，不再查新东西；单位分，0 为不限",
	},
	{
		Group: GroupAI,
		Key:   KeyAIBudgetConversationCents, Label: "员工 AI 对话一次回答最多花多少钱", Kind: KindInteger, Min: 0, Max: 100000, Default: 300,
		Hint: "员工对话里 AI 回答一次（含它派的子运行）的估算花费到这个数就收尾，直接说已经查到的；单位分，0 为不限",
	},
	{
		Group: GroupAI,
		Key:   KeyAIBudgetSubRunCents, Label: "AI 一个子运行最多花多少钱", Kind: KindInteger, Min: 0, Max: 100000, Default: 100,
		Hint: "AI 派出的一个子运行的估算花费到这个数，就让它按已经查到的写结论；单位分，0 为不限",
	},
	{
		Group: GroupAI,
		Key:   KeyAIDelegateHintReads, Label: "门店 AI 直接查几次后提醒派子运行", Kind: KindInteger, Min: 1, Max: 50, Default: 5,
		Hint: "门店 AI 一次运行里自己直接查数据超过这个次数，就提醒它要查的多就派子运行去查；只是提醒，不限制次数",
	},
	{
		Group: GroupAI,
		Key:   KeyAIBrowseDailyPages, Label: "AI 每天最多翻多少页商家后台", Kind: KindInteger, Min: 1, Max: 5000, Default: 200,
		Hint: "员工对话里 AI 替你翻美团、点评商家后台，本店一个营业日里最多打开这么多个页面（打开、点链接、后退都算一页），用完当天就不再翻，避免被平台当成异常访问",
	},
}

func init() {
	Catalogue = append(Catalogue, aiAgentCatalogue...)
}

// AICouponLinkWaitMinutes 返回团购券核销后过多少分钟检查是否已关联单据。
func (r Rules) AICouponLinkWaitMinutes() int {
	return r.integer(KeyAICouponLinkWaitMinutes)
}

// AIHandoverRemindMinutes 返回交办后过多少分钟再提醒、再过同样时间改交。
func (r Rules) AIHandoverRemindMinutes() int {
	return r.integer(KeyAIHandoverRemindMinutes)
}

// AIHandoverManagerMarginMinutes 返回交办离时限不到多少分钟时直接交店长。
func (r Rules) AIHandoverManagerMarginMinutes() int {
	return r.integer(KeyAIHandoverManagerMarginMinutes)
}

// AIHandoverMaxReminders 返回没有时限的交办最多提醒几次。
func (r Rules) AIHandoverMaxReminders() int {
	return r.integer(KeyAIHandoverMaxReminders)
}

// AIDailyDigestAt 返回当日汇总每天发出的时刻 "HH:MM"。
func (r Rules) AIDailyDigestAt() string {
	return r.text(KeyAIDailyDigestAt)
}

// AIWeeklyDigestWeekday 返回每周汇总在星期几发出：mon 到 sun。
func (r Rules) AIWeeklyDigestWeekday() string {
	return r.text(KeyAIWeeklyDigestWeekday)
}

// AIWeeklyDigestAt 返回每周汇总发出的时刻 "HH:MM"。
func (r Rules) AIWeeklyDigestAt() string {
	return r.text(KeyAIWeeklyDigestAt)
}

// AIOffDutyNowRedirect 返回不在班的收件人收到「立即」通知时另抄送给谁：
// same_position_then_manager、manager 或 off。
func (r Rules) AIOffDutyNowRedirect() string {
	return r.text(KeyAIOffDutyNowRedirect)
}

// AIRevisitListAt 返回每天出回访清单的时刻 "HH:MM"。
func (r Rules) AIRevisitListAt() string {
	return r.text(KeyAIRevisitListAt)
}

// AIRevisitLapsedDays 返回超过多少天没到店算「好久没来」。
func (r Rules) AIRevisitLapsedDays() int {
	return r.integer(KeyAIRevisitLapsedDays)
}

// AIRevisitCardIdleDays 返回卡里有余量的顾客至少多少天没到店才列进回访清单。
func (r Rules) AIRevisitCardIdleDays() int {
	return r.integer(KeyAIRevisitCardIdleDays)
}

// AIRevisitCooldownDays 返回顾客进过回访清单后多少天内不再列进。
func (r Rules) AIRevisitCooldownDays() int {
	return r.integer(KeyAIRevisitCooldownDays)
}

// AIRevisitPerStaff 返回每位员工每天最多回访几位顾客；0 为不出回访清单。
func (r Rules) AIRevisitPerStaff() int {
	return r.integer(KeyAIRevisitPerStaff)
}

// AIPayrollPrecheckAt 返回每天判断要不要做工资锁定前检查的时刻 "HH:MM"。
func (r Rules) AIPayrollPrecheckAt() string {
	return r.text(KeyAIPayrollPrecheckAt)
}

// AIPayrollPrecheckDays 返回工资自动锁定前几天开始提醒检查；0 为不做。
func (r Rules) AIPayrollPrecheckDays() int {
	return r.integer(KeyAIPayrollPrecheckDays)
}

// AIDailyCostLimitYuan 返回本店每个营业日 AI 估算花费的上限（元）；0 为不限。
func (r Rules) AIDailyCostLimitYuan() int {
	return r.integer(KeyAIDailyCostLimitYuan)
}

// AIWrapUpMarginSeconds 返回 AI 运行离期限还剩多少秒时开始收尾。
func (r Rules) AIWrapUpMarginSeconds() int {
	return r.integer(KeyAIWrapUpMarginSeconds)
}

// AIBudgetStoreRunCents 返回门店 AI 一次运行的花费预算（分）；0 为不限。
func (r Rules) AIBudgetStoreRunCents() int {
	return r.integer(KeyAIBudgetStoreRunCents)
}

// AIBudgetStaffRunCents 返回员工 AI 一次后台运行的花费预算（分）；0 为不限。
func (r Rules) AIBudgetStaffRunCents() int {
	return r.integer(KeyAIBudgetStaffRunCents)
}

// AIBudgetConversationCents 返回员工 AI 对话每回答一次的花费预算（分）；0 为不限。
func (r Rules) AIBudgetConversationCents() int {
	return r.integer(KeyAIBudgetConversationCents)
}

// AIBudgetSubRunCents 返回一个子运行的花费预算（分）；0 为不限。
func (r Rules) AIBudgetSubRunCents() int {
	return r.integer(KeyAIBudgetSubRunCents)
}

// AIDelegateHintReads 返回门店 AI 一次运行直接查了多少次数据后提醒它派子运行去查。
func (r Rules) AIDelegateHintReads() int {
	return r.integer(KeyAIDelegateHintReads)
}

// AIBrowseDailyPages 返回 AI 每个营业日最多打开多少个商家后台页面。
func (r Rules) AIBrowseDailyPages() int {
	return r.integer(KeyAIBrowseDailyPages)
}
