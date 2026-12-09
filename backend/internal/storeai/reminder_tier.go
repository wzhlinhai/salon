package storeai

import (
	"encoding/json"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// reminderNowWindow 是离时限多近算“立即”：交办的 due_at（团购券是撤销时限）离现在不到这么久，提醒就用 now 档。
const reminderNowWindow = time.Hour

// moneyLossSubjects 是办晚了会直接损失钱的对象类型，提醒一律用 now 档。
// 未关联的团购券过了撤销时限就撤不回来，这笔券款只能由门店认下；售后单和工资结算月办晚了不直接丢钱，照时限走。
var moneyLossSubjects = map[string]bool{SubjectCouponRedemption: true}

// ReminderTier 由代码算 remind_me 提醒的档位，模型不参与：对象类型会损失钱，或离时限不到 reminderNowWindow（含已过时限），用 now；否则 daily。
func ReminderTier(now time.Time, subjectKind string, dueAt *time.Time) string {
	if moneyLossSubjects[subjectKind] {
		return "now"
	}
	if dueAt != nil && dueAt.Sub(now) < reminderNowWindow {
		return "now"
	}
	return "daily"
}

// withoutReminderTier 去掉模型（旧调用、录像）可能还带着的 tier：档位以 ReminderTier 为准，也不给分类器看见一个不作数的档位。
func withoutReminderTier(args string) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(args), &fields); err != nil {
		return nil, ops.Rule("工具参数不是 JSON 对象")
	}
	delete(fields, "tier")
	return json.Marshal(fields)
}
