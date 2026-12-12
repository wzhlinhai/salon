package ai

import (
	"bytes"
	"encoding/json"
	"reflect"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// ResultCard 是员工对话里一次只读工具调用的结果卡片（工单 #616，ADR-0020）：只带操作名和参数，不带结果。
// 前端用员工本人的权限按 op 和 params 再取一次，显示真名和卡片上的几项数；工具没调成功（没权限、查不到）就没有卡片。
// params 是工具实际执行时的参数：顾客代号已经换回真实编号和姓名（去标识只在发往模型的那一份上）。
type ResultCard struct {
	ToolCallID string          `json:"tool_call_id"`
	Kind       string          `json:"kind" enum:"report,customer,customer_list"`
	Op         string          `json:"op" doc:"出卡片的只读操作名，前端按它决定怎么取数、怎么显示"`
	Params     json.RawMessage `json:"params" doc:"调这个操作的参数（JSON 对象），前端原样再调一次"`
}

// ResultCardNoteField 是只读结果上放 ResultCardNote 的字段名，不和任何操作结果的字段重名（顾客档案自带 note）。
const ResultCardNoteField = "card_note"

// ResultCardNote 是出了卡片的工具结果上给模型的说明：卡片上有什么、员工能点开看全部，模型照样回答员工问的那个数，只是不再逐个念名单和明细。
// 卡片可能因为取不到而不显示，所以员工问到的数仍要答出来。
const ResultCardNote = "员工那边另显示了一张卡片（营业报表是合计和走势，顾客是档案小卡，查找是名单），能点开看全部。员工问到的那个数或那位顾客照样直接答；名单和明细不要逐条复述，只说结论和值得注意的地方。"

// resultCard 在工具 name 登记了卡片（ops.ResultCardOf）时返回这次调用的卡片；args 不是 JSON 对象时不出卡片。
func resultCard(name, callID string, args string) *ResultCard {
	kind := ops.ResultCardOf(name)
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
		if c.Op == card.Op && sameParams(c.Params, card.Params) {
			return true
		}
	}
	return false
}

// sameParams 按 JSON 的值比较两组参数：键的顺序、空白不同算同一组。
func sameParams(a, b json.RawMessage) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(va, vb)
}
