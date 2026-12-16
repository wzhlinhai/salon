package ai

import (
	"encoding/json"

	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

// takeChoices 从填槽位工具的结果里取出点选卡片（顶层的 choices），记上出卡的 tool_call_id，返回去掉卡片后给模型的结果、入库卡片和流式公共卡片。
// 卡片上有候选顾客的姓名和打码手机号，只给人看；模型从结果里只看到状态、要点选的槽位和一句提示。
// 结果不是对象或没有卡片时原样返回、卡片为 nil。
func takeChoices(raw json.RawMessage, callID string) (json.RawMessage, json.RawMessage, json.RawMessage) {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return raw, nil, nil
	}
	cardRaw, ok := top["choices"]
	if !ok {
		return raw, nil, nil
	}
	delete(top, "choices")
	stripped, err := json.Marshal(top)
	if err != nil {
		return raw, nil, nil
	}
	var card map[string]json.RawMessage
	if json.Unmarshal(cardRaw, &card) != nil || card == nil {
		return stripped, nil, nil
	}
	id, err := json.Marshal(callID)
	if err != nil {
		return stripped, nil, nil
	}
	card["tool_call_id"] = id
	out, err := json.Marshal(card)
	if err != nil {
		return stripped, nil, nil
	}
	var public slotfill.FillCard
	if json.Unmarshal(out, &public) != nil {
		return stripped, nil, nil
	}
	view, err := json.Marshal(public)
	if err != nil {
		return stripped, nil, nil
	}
	return stripped, out, view
}
