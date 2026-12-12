package ai

import (
	"bytes"
	"encoding/json"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// ResultCard 是员工对话里一次只读工具调用的结果卡片（工单 #616，ADR-0020）：只带操作名和参数，不带结果。
// 前端用员工本人的权限按 op 和 params 再取一次，显示真名和全部数字；工具没调成功（没权限、查不到）就没有卡片。
// params 是工具实际执行时的参数：顾客代号已经换回真实编号和姓名（去标识只在发往模型的那一份上）。
type ResultCard struct {
	ToolCallID string          `json:"tool_call_id"`
	Kind       string          `json:"kind" enum:"report,customer,customer_list"`
	Op         string          `json:"op" doc:"出卡片的只读操作名，前端按它决定怎么取数、怎么显示"`
	Params     json.RawMessage `json:"params" doc:"调这个操作的参数（JSON 对象），前端原样再调一次"`
}

// CardNoteField 是只读结果上放 CardNote 的字段名，不和任何操作结果的字段重名（顾客档案自带 note）。
const CardNoteField = "card_note"

// CardNote 是出了卡片的工具结果上给模型的说明：员工已经看到卡片上的真名和全部数字，回答只做解读。
const CardNote = "员工那边已经显示了这份结果的卡片，上面有真名和全部数字：回答只说结论和值得注意的地方，不要逐个复述数字和名单。"

// resultCard 在工具 name 登记了卡片（ops.CardOf）时返回这次调用的卡片；args 不是 JSON 对象时不出卡片。
func resultCard(name, callID string, args string) *ResultCard {
	kind := ops.CardOf(name)
	if kind == "" {
		return nil
	}
	params := json.RawMessage(args)
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(params, &object) != nil || object == nil {
		return nil
	}
	return &ResultCard{ToolCallID: callID, Kind: kind, Op: name, Params: params}
}

// sameCard 报告 cards 里是否已经有同一操作、同样参数的卡片：同一轮里重复查同样的东西只显示一张。
func sameCard(cards []ResultCard, card ResultCard) bool {
	for _, c := range cards {
		if c.Op == card.Op && compactEqual(c.Params, card.Params) {
			return true
		}
	}
	return false
}

func compactEqual(a, b json.RawMessage) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return bytes.Equal(a, b)
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}
