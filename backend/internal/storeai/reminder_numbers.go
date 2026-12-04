package storeai

import (
	"strings"
	"unicode/utf8"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 员工运行里 remind_me 正文是人要读的文字：正文里的阿拉伯数字必须能在这次运行的事件、排队输入、工具结果或系统提示里找到
// （数字核对的规则、豁免和中文数字的限制见 ai/numbers.go）。门店运行没有 remind_me，汇总运行有自己的核对（digest.go）。

// maxReminderNumberRefusals 是一次运行里提醒正文因数字核对不过最多被拒绝几次；再有核对不过的正文就放行并在末尾标注。
const maxReminderNumberRefusals = ai.MaxNumberBounces

// numberEchoTools 是结果里会原样回显模型自己写的内容的工具：它们的结果不算事实。
var numberEchoTools = map[string]bool{"remind_me": true, "finish": true, planUpdateName: true}

// seedNumberFacts 用系统提示和已有的会话（事件、排队输入、工具结果、压缩摘要）建立提醒正文的事实；之前的 assistant 文字不算。
func (rc *runContext) seedNumberFacts(system string, history []ai.Message) {
	rc.numberFacts = ai.NewNumberFacts()
	rc.numberFacts.AddText(system)
	rc.numberFacts.AddHistory(history, false, numberEchoTools)
}

// addFactNumbers 把新接进会话的事件和排队输入的数字加进事实；不是员工运行（没有事实表）时什么都不做。
func (rc *runContext) addFactNumbers(text string) {
	if rc.numberFacts != nil {
		rc.numberFacts.AddText(text)
	}
}

// addToolNumbers 把一次工具调用的结果文字加进事实；回显模型自己内容的工具除外。
func (rc *runContext) addToolNumbers(tool, text string) {
	if rc.numberFacts != nil && !numberEchoTools[tool] {
		rc.numberFacts.AddTool(text)
	}
}

// checkReminderNumbers 核对 remind_me 的正文，返回要存的正文。核对不过的数字前两次返回规则错误（模型当作工具错误，可以改了重试）；
// 之后放行，在末尾标注 ai.UnverifiedMarker；标注后超过 200 字时继续拒绝（长度规则），不截断。
func (rc *runContext) checkReminderNumbers(body string) (string, error) {
	if rc.numberFacts == nil {
		rc.numberFacts = ai.NewNumberFacts()
	}
	problems := rc.numberFacts.Check(body)
	unchecked := problems.Numbers()
	if len(unchecked) == 0 {
		return body, nil
	}
	if rc.numberRefusals < maxReminderNumberRefusals {
		rc.numberRefusals++
		return "", ops.Rule(reminderNumberRefusal(problems))
	}
	body = ai.AppendUnverified(body, unchecked)
	if utf8.RuneCountInString(body) > 200 {
		return "", ops.Rule("提醒正文须为 1 到 200 字")
	}
	return body, nil
}

func reminderNumberRefusal(problems ai.NumberProblems) string {
	text := "提醒里的数字 " + strings.Join(problems.Missing, "、") + " 没有在事件、工具结果里找到：请只用它们给出的数字，或者去掉这些数字"
	if len(problems.Missing) == 0 {
		text = strings.Join(problems.Notes, "；") + "：请按工具结果里的字段改正，或者去掉这些数字"
	} else if len(problems.Notes) > 0 {
		text += "；" + strings.Join(problems.Notes, "；")
	}
	return text
}
