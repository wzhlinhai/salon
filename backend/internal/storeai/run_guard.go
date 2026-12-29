package storeai

import (
	"errors"
	"fmt"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 运行的结束原因（ai_sessions.end_reason）：自然结束、进了软收尾后正常结束（按进收尾的原因）、撞上运行期限、其他失败。
const (
	EndNatural        = "natural"
	EndWrapUpTime     = "wrap_up_time"
	EndWrapUpLoop     = "wrap_up_loop"
	EndWrapUpBudget   = "wrap_up_budget"
	EndDeadline       = "deadline"
	EndFailed         = "failed"
	endWrapUpPrefix   = "wrap_up_"
	delegateHintStart = "要查的多，派子运行去查"
)

// failedEndReason 是失败的运行的结束原因：运行期限到了是 deadline，其余（重复调用、额度、模型出错等）是 failed。
func failedEndReason(err error) string {
	var limit *RunLimitError
	if errors.As(err, &limit) && limit.Detail == runTimeoutDetail {
		return EndDeadline
	}
	return EndFailed
}

// endReason 是正常结束的运行的结束原因：进过软收尾就是 wrap_up_<原因>，否则 natural。
func (rc *runContext) endReason() string {
	if reason := rc.guard.Reason(); reason != "" {
		return endWrapUpPrefix + reason
	}
	return EndNatural
}

// newGuard 按门店设置建这次运行的护栏：收尾余量（最多取运行期限的四分之一，免得期限很短时一开始就收尾）、本类运行的花费预算（分）、单价（没配单价时不查预算）和时钟。
func (rc *runContext) newGuard() *ai.Guard {
	rules := rc.rules
	cents := rules.AIBudgetStaffRunCents()
	if rc.kind == RunStore {
		cents = rules.AIBudgetStoreRunCents()
	}
	return ai.NewGuard(ai.GuardConfig{
		Margin: min(time.Duration(rules.AIWrapUpMarginSeconds())*time.Second, RunTimeout/4),
		Budget: int64(cents) * aiusage.CostPerCent, Cost: rc.runner.Limit.Cost, Clock: rc.runner.Clock,
		ReadOnly: rc.readOnly, Mutates: rc.mutates,
		NoLoopCheck: rc.runner != nil && rc.runner.ConstraintsOff.Has(ai.ConstraintLoopGuard),
	})
}

// subRunGuard 是子运行自己的护栏参数：预算按「子运行预算」设置。
func (rc *runContext) subRunGuard() ai.GuardConfig {
	return ai.GuardConfig{
		Budget: int64(rc.rules.AIBudgetSubRunCents()) * aiusage.CostPerCent, Cost: rc.runner.Limit.Cost, Clock: rc.runner.Clock,
	}
}

// readOnly 报告一个工具是不是只读：注册表里 Read + AIDirect 的读工具、记忆的读、技能和存档重读。
// 这些调用在同一次运行里重复时返回上次的结果（见 ai.Guard）。
func (rc *runContext) readOnly(name string) bool {
	switch name {
	case "memory_list", "memory_read", aimemory.SearchKnowledgeName, ai.LoadSkillName, ai.ReadToolResultName:
		return true
	}
	return rc.runner.Registry.IsReadTool(name)
}

// mutates 报告一个工具成功后会不会改变之后读到的数据：业务写、起草、写记忆。
func (rc *runContext) mutates(name string) bool {
	if isWriteTool(name) || name == "memory_write" || name == "memory_delete" {
		return true
	}
	return rc.employeeDrafting() && rc.runner.Registry.DraftTool(name)
}

// endingTools 是进软收尾后还留给模型的工具：能让这次运行结束或交还给人的。
// 门店运行 finish 和 hand_over；员工运行 finish 和 remind_me（把没办完的事写成提醒交给本人）；汇总运行 finish 和 send_digest。
func (rc *runContext) endingTools() map[string]bool {
	// #711：收尾工具由运行内置工具表 builtinTools 的 ending 属性按运行种类得到；汇总运行自己的 finish/send_digest 也是表里的 ending。
	return endingToolsFor(rc.kind)
}

// modelTools 是 Loop.ModelTools：进软收尾后只发收尾工具。
func (rc *runContext) modelTools(tools []ops.Tool) []ops.Tool {
	if rc.guard.Reason() == "" {
		return tools
	}
	return ai.EndingFilter(tools, rc.endingTools())
}

// wrapUpNotice 是进软收尾后追加给模型的提醒；开头随原因变，后面讲怎么收尾：办完就 finish，没办完就交还给人并写清卡在哪。
func (rc *runContext) wrapUpNotice(reason string) string {
	how := "办完了就 finish；没办完就 hand_over 交给人，或 finish waiting 并在 waiting_for 写清卡在哪。"
	switch {
	case rc.kind == RunDigest:
		how = "已经写好的汇总发出去（send_digest），然后 finish。"
	case rc.kind != RunStore:
		how = "办完了就 finish；没办完就 remind_me 给本人写清卡在哪，再 finish waiting。"
	}
	return ai.NoticePrefix + ai.WrapUpReasonText(reason) + "，现在收尾：不要再查新东西。" + how
}

// delegateHint 在门店运行直接查的次数超过设置、还没提醒过、也没进软收尾时，给出一次派子运行的提醒；只是提醒，不限次数。
func (rc *runContext) delegateHint() (ai.Message, bool) {
	if rc.kind != RunStore || rc.delegateHinted || rc.guard.Reason() != "" || rc.directReads <= rc.rules.AIDelegateHintReads() {
		return ai.Message{}, false
	}
	rc.delegateHinted = true
	return ai.Message{Role: ai.RoleUser, Content: fmt.Sprintf("%s这次已经直接查了 %d 次数据：%s，自己只看结论。", ai.NoticePrefix, rc.directReads, delegateHintStart)}, true
}

// endingTool 报告软收尾后这个工具还能不能用。
func (rc *runContext) endingTool(name string) bool { return rc.endingTools()[name] }
