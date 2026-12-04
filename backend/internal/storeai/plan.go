package storeai

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

const (
	// planUpdateName 是计划清单工具的名字；门店运行、员工运行和员工对话有，汇总运行和子运行没有。
	planUpdateName = "plan_update"
	// maxPlanItems 是计划清单最多几项；maxPlanStepRunes 是每一步最多几个字。
	maxPlanItems     = 12
	maxPlanStepRunes = 60
	// planReminderRounds 是清单还有没做完的步骤时，连续几轮工具调用都没调 plan_update 就提醒一次。
	planReminderRounds = 3
	// planReminderPrefix 是提醒的开头：提醒是追加在最近一批工具结果后面的 user 消息，数轮次和认出它时据此判断。
	planReminderPrefix = ai.NoticePrefix
	planReminderText   = planReminderPrefix + "计划清单已 3 轮没更新：做完的步骤标 done，正在做的标 in_progress。"

	planPending    = "pending"
	planInProgress = "in_progress"
	planDone       = "done"
)

// planGuidePrompt 是后台运行固定说明里关于计划清单的一句。
const planGuidePrompt = "要分几步办的事，或一次来了几件事要逐件办，先用 plan_update 列出步骤，边做边更新；只有一件事、一步就能办完的不用列。\n"

// planItem 是计划清单里的一步。
type planItem struct {
	Step   string `json:"step"`
	Status string `json:"status"`
}

// planUpdateTool 是运行专用的计划清单工具，放在门店运行和员工运行各自运行专用工具里 finish 之前。
var planUpdateTool = ops.Tool{
	Name: planUpdateName, Description: "列出或更新这次运行的计划清单：整份替换；同时最多一步 in_progress。要分几步办的事先列清单，边做边更新。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"items": map[string]any{
				"type": "array", "minItems": 1, "maxItems": maxPlanItems,
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"step":   map[string]any{"type": "string", "minLength": 1, "maxLength": maxPlanStepRunes},
						"status": map[string]any{"type": "string", "enum": []string{planPending, planInProgress, planDone}},
					},
					"required": []string{"step", "status"},
				},
			},
		},
		"required": []string{"items"},
	},
}

// parsePlan 解析并校验 plan_update 的参数：1 到 12 项，每步 1 到 60 字，状态只能是三种，同时最多一个 in_progress。
func parsePlan(args string) ([]planItem, error) {
	var in struct {
		Items []planItem `json:"items"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	if len(in.Items) < 1 || len(in.Items) > maxPlanItems {
		return nil, ops.Rule("计划清单要 1 到 12 项")
	}
	inProgress := 0
	for i := range in.Items {
		step := strings.TrimSpace(in.Items[i].Step)
		if n := utf8.RuneCountInString(step); n < 1 || n > maxPlanStepRunes {
			return nil, ops.Rule("每一步要 1 到 60 字")
		}
		in.Items[i].Step = step
		switch in.Items[i].Status {
		case planPending, planDone:
		case planInProgress:
			inProgress++
		default:
			return nil, ops.Rule("status 只能是 pending、in_progress 或 done")
		}
	}
	if inProgress > 1 {
		return nil, ops.Rule("同时最多一步 in_progress")
	}
	return in.Items, nil
}

// planUpdate 执行 plan_update：校验通过就返回整份清单。清单不另存，它就在会话消息里（调用参数）。
func planUpdate(args string) (json.RawMessage, error) {
	items, err := parsePlan(args)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"items": items})
}

// planFromHistory 取会话里最后一次成功的 plan_update 调用的清单：成功指它的工具结果是 {"items":…}，出错的那次不算；没有就返回空。
// 续跑和收尾核对都用它。
func planFromHistory(history []ai.Message) []planItem {
	results := map[string]string{}
	for _, message := range history {
		if message.Role == ai.RoleTool {
			results[message.ToolCallID] = message.Content
		}
	}
	var plan []planItem
	for _, message := range history {
		for _, call := range message.ToolCalls {
			if call.Name != planUpdateName {
				continue
			}
			var result struct {
				Items json.RawMessage `json:"items"`
			}
			if json.Unmarshal([]byte(results[call.ID]), &result) != nil || result.Items == nil {
				continue
			}
			if items, err := parsePlan(call.Arguments); err == nil {
				plan = items
			}
		}
	}
	return plan
}

// unfinishedSteps 返回清单里还没 done 的步骤文字。
func unfinishedSteps(plan []planItem) []string {
	var steps []string
	for _, item := range plan {
		if item.Status != planDone {
			steps = append(steps, item.Step)
		}
	}
	return steps
}

// beforeModel 是 BeforeModel，按顺序给模型追加提醒（user 消息，都以 ai.NoticePrefix 开头）：
//  1. 先让护栏看时间和预算：进了软收尾就追加一次收尾提醒（之后发给模型的只有收尾工具），这一轮不再追加别的；
//  2. 门店运行直接查数据的次数超过设置，追加一次「要查的多，派子运行去查」；
//  3. 计划清单还有没做完的步骤，而最近连续 planReminderRounds 轮工具调用都没调 plan_update，追加计划提醒。
func (rc *runContext) beforeModel(ctx context.Context, history []ai.Message) ([]ai.Message, error) {
	if rc.guard.Check(ctx) != "" {
		if text, ok := rc.guard.Notice(rc.wrapUpNotice); ok {
			return []ai.Message{{Role: ai.RoleUser, Content: text}}, nil
		}
		return nil, nil
	}
	if hint, ok := rc.delegateHint(); ok {
		return []ai.Message{hint}, nil
	}
	return rc.planReminder(history), nil
}

// planReminder 是计划提醒：清单里还有没做完的步骤，而最近连续 planReminderRounds 轮工具调用都没调 plan_update 时，
// 追加一条提醒；提醒本身也让计数清零，所以再隔 3 轮才会再提醒。没有清单或全部 done 不提醒。
// 清单从整段会话取（等待后接着跑时模型需要它），数轮次只数本次运行（runStart 之后）：上次运行里没更新的轮次不算；续跑（runStart 为 0）照旧数全部。
func (rc *runContext) planReminder(history []ai.Message) []ai.Message {
	if len(unfinishedSteps(planFromHistory(history))) == 0 {
		return nil
	}
	rounds := 0
	for i := len(history) - 1; i >= rc.runStart; i-- {
		message := history[i]
		if message.Role == ai.RoleUser && strings.HasPrefix(message.Content, planReminderPrefix) {
			break
		}
		if message.Role != ai.RoleAssistant || len(message.ToolCalls) == 0 {
			continue
		}
		if calledPlanUpdate(message) {
			break
		}
		rounds++
	}
	if rounds < planReminderRounds {
		return nil
	}
	return []ai.Message{{Role: ai.RoleUser, Content: planReminderText}}
}

// calledPlanUpdate 报告这一轮是否调了 plan_update（成功与否都算：模型确实在更新清单）。
func calledPlanUpdate(message ai.Message) bool {
	for _, call := range message.ToolCalls {
		if call.Name == planUpdateName {
			return true
		}
	}
	return false
}
