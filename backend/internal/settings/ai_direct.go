package settings

// AI 直接执行低风险操作的开关（#644，ADR-0014）：每个名单里的操作一项，默认开；关了就和以前一样，AI 只起草、等人确认。

// AIDirectKeyPrefix 是开关设置项的前缀，后面接操作名。
const AIDirectKeyPrefix = "ai_direct_"

// AIDirectOperations 是能让 AI 直接执行的低风险操作和给人看的说明，顺序就是设置页里的顺序。
// 它必须和操作注册表里标了 LowRisk 的操作一致，有测试对照；新增或去掉一个操作，两边一起改。
var AIDirectOperations = []struct{ Operation, Label, Hint string }{
	{"join_rotation", "让员工入轮牌", "员工让 AI 帮他入轮牌（排班上岗）时，AI 直接办，办完告诉他可以撤回"},
	{"leave_rotation", "让员工离开轮牌", "员工让 AI 帮他离开轮牌时，AI 直接办；员工不在等待状态时仍然起草"},
	{"rest_staff", "让员工休息", "员工说某人先休息几分钟时，AI 直接把他排进休息"},
	{"end_rest", "让员工结束休息", "员工说某人休息完了时，AI 直接让他回到等待"},
	{"create_block", "设置预约占位", "员工说某人某段时间不接预约时，AI 直接建占位"},
	{"cancel_block", "取消预约占位", "员工说取消某个占位时，AI 直接取消"},
	{"create_appointment", "代顾客建预约", "员工说帮已有顾客约时间时，AI 直接建预约；没指定已有顾客时仍然起草"},
	{"reschedule_appointment", "改预约时间", "员工说把某个预约改到另一个时间时，AI 直接改"},
	{"add_safety_label", "给顾客加安全标签", "员工说某位顾客对什么过敏、要注意什么时，AI 直接加标签"},
}

func init() {
	for _, o := range AIDirectOperations {
		Declare(Def{
			Group: GroupAI, Key: AIDirectKeyPrefix + o.Operation, Label: "AI 直接执行：" + o.Label, Kind: KindChoice, Default: "on",
			Options: []ChoiceOption{{Value: "on", Label: "AI 直接办"}, {Value: "off", Label: "只起草，等人确认"}},
			Hint:    o.Hint + "。只在员工自己的对话里生效，办完 AI 会告诉员工可以撤回；关闭后 AI 只起草，由人确认。",
		})
	}
}

// AIDirect 返回名单里的操作是否开着 AI 直接执行；不在名单里的操作一律为 false。
func (r Rules) AIDirect(operation string) bool {
	for _, o := range AIDirectOperations {
		if o.Operation == operation {
			return r.text(AIDirectKeyPrefix+operation) != "off"
		}
	}
	return false
}
