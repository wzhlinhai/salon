package filler_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

func (s *fillShop) saved(token string, card any, picks map[string]string) map[string]any {
	s.t.Helper()
	raw, err := json.Marshal(card)
	if err != nil {
		s.t.Fatal(err)
	}
	msg := s.SaveAnswer(s.t, s.MustCaller(token), ai.Answer{Reply: "请点选", Choices: []json.RawMessage{raw}})
	return map[string]any{"message_id": msg.ID, "tool_call_id": "tc", "selections": picks}
}

func (s *fillShop) pick(body map[string]any, path, id string) map[string]any {
	s.t.Helper()
	card := body["choices"].(map[string]any)
	card["tool_call_id"] = "tc"
	return s.saved(s.Owner, card, map[string]string{path: id})
}

func (s *fillShop) orderArgs(token, name string) map[string]any {
	return s.saved(token, map[string]any{"op": "fill_order", "tool_call_id": "tc", "fields": []any{map[string]any{"path": "gender", "candidates": []any{map[string]string{"id": "male"}}}},
		"payload": map[string]any{"customer": ref(name), "items": []any{cutBy("剪发", "阿峰")}}}, map[string]string{"gender": "male"})
}

func (s *fillShop) chooseStaff(token string, hour int) map[string]any {
	return s.saved(token, map[string]any{"op": "fill_appointment", "tool_call_id": "tc", "fields": []any{map[string]any{"path": "customer", "candidates": []any{map[string]any{"id": s.zhang}}}},
		"payload": map[string]any{"customer": ref("张先生"), "starts_at": s.at(1, hour, 0)}}, map[string]string{"customer": s.zhang.String()})
}

func assertPublic(t *testing.T, card map[string]any) {
	t.Helper()
	for key := range card {
		switch key {
		case "op", "fields", "ask", "draft_id", "tool_call_id":
		default:
			t.Fatalf("unexpected card key %s", key)
		}
	}
}

// 同一张真实工具卡分别按新旧格式入库，点选后都应只留下新载荷和同一张草稿的编号。
func (s *fillShop) submitBoth(body map[string]any, legacy, path, id, operation string) {
	t := s.t
	t.Helper()
	if body["status"] != "choose" {
		t.Fatal(body)
	}
	card := body["choices"].(map[string]any)
	for _, old := range []bool{false, true} {
		card["tool_call_id"] = "tc"
		if old {
			card["slots"] = map[string]any{}
			card[legacy] = card["payload"]
			delete(card, "payload")
		}
		args := s.saved(s.Owner, card, map[string]string{path: id})
		result := s.Call(t, s.Owner, "submit_fill", args, 200).Body
		draft := drafted(t, result, operation)
		var raw []byte
		if err := s.Pool.QueryRow(t.Context(), "SELECT choices FROM ai_conversation_messages WHERE id=$1", args["message_id"]).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var cards []map[string]any
		if err := json.Unmarshal(raw, &cards); err != nil || len(cards) != 1 {
			t.Fatalf("stored %s", raw)
		}
		stored := cards[0]
		if stored["draft_id"] != draft["id"] || stored["tool_call_id"] != "tc" || stored[legacy] != nil || stored["slots"] != nil {
			t.Fatal(stored)
		}
		payload := stored["payload"].(map[string]any)
		got := payload[path]
		if path != "order_id" {
			got = got.(map[string]any)["id"]
		}
		if got != id {
			t.Fatal(stored)
		}
	}
}

func TestSubmitStoredCards(t *testing.T) {
	s := newFillShop(t)
	s.submitBoth(callFillTool(t, s, s.Owner, "fill_order", map[string]any{"customer": ref("王姐"), "items": []any{cutBy("剪发", "阿峰")}}), "slots", "customer", s.wangB.String(), "open_order")
	s.submitBoth(s.fillAppt(s.Owner, map[string]any{"customer": ref("王姐"), "staff": ref("阿峰"), "starts_at": s.at(1, 15, 0)}), "booking", "customer", s.wangB.String(), "create_appointment")
	for _, name := range []string{"剪发牌", "洗发牌"} {
		q := s.Call(t, s.Owner, "create_rotation_queue", map[string]any{"name": name}, 200).Body
		s.Call(t, s.Owner, "set_queue_members", map[string]any{"queue_id": q["id"], "staff_ids": []any{s.feng}}, 200)
	}
	rot := callFillTool(t, s, s.Owner, "fill_rotation", map[string]any{"action": "join", "staff": ref("阿峰")})
	queue := rot["choices"].(map[string]any)["fields"].([]any)[0].(map[string]any)["candidates"].([]any)[0].(map[string]any)["id"].(string)
	s.submitBoth(rot, "rotation", "queue", queue, "join_rotation")
	s.Hire("阿明", "008", "aming")
	block := callFillTool(t, s, s.Owner, "fill_block", map[string]any{"action": "create", "staff": ref("阿"), "starts_at": s.at(1, 14, 0), "ends_at": s.at(1, 15, 0)})
	s.submitBoth(block, "block", "staff", s.feng.String(), "create_block")
}

func TestSubmitSelections(t *testing.T) {
	s := newFillShop(t)
	body := callFillTool(t, s, s.Owner, "fill_order", map[string]any{"customer": ref("王姐"), "items": []any{cutBy("剪发", "阿峰")}})
	args := s.pick(body, "customer", s.wangB.String())
	for _, key := range []string{"message_id", "tool_call_id", "selections"} {
		invalid := maps.Clone(args)
		delete(invalid, key)
		if r := s.HTTPWithToken(t, s.Owner, "submit_fill", invalid); r.Status != 422 || r.Detail() != "validation failed" {
			t.Fatal(key, r)
		}
	}
	for _, key := range []string{"op", "slots", "booking", "rotation", "block", "checkout", "order_edit", "card", "groupbuy", "payload"} {
		invalid := maps.Clone(args)
		invalid[key] = map[string]any{}
		if key == "op" {
			invalid[key] = "fill_order"
		}
		if r := s.HTTPWithToken(t, s.Owner, "submit_fill", invalid); r.Status != 422 || r.Detail() != "validation failed" {
			t.Fatal(key, r)
		}
	}
	reject := func(input map[string]any) {
		t.Helper()
		if r := s.HTTPWithToken(t, s.Owner, "submit_fill", input); r.Status != 409 || r.Detail() != "请按卡片上的选项逐项选择，每项选一个" {
			t.Fatal(input, r)
		}
	}
	for _, picks := range []any{
		map[string]string{}, map[string]string{"other": s.wangA.String()},
		map[string]string{"customer": s.wangA.String(), "gender": "female"},
		map[string]string{"customer": s.zhang.String()},
		json.RawMessage(fmt.Sprintf(`{"customer":"%s","customer":"%s"}`, s.wangA, s.wangB)),
	} {
		invalid := maps.Clone(args)
		invalid["selections"] = picks
		reject(invalid)
	}
	card := body["choices"].(map[string]any)
	field := card["fields"].([]any)[0].(map[string]any)
	card["fields"] = []any{field, field}
	reject(s.saved(s.Owner, card, map[string]string{"customer": s.wangA.String(), "extra": "x"}))
	field["path"] = "unexpected"
	card["fields"] = []any{field}
	reject(s.saved(s.Owner, card, map[string]string{"unexpected": s.wangA.String()}))
	drafted(t, s.Call(t, s.Owner, "submit_fill", args, 200).Body, "open_order")
}

func TestFillHTTPPublicCard(t *testing.T) {
	s := newFillShop(t)
	body := s.Call(t, s.Owner, "fill_order", map[string]any{"customer": ref("王姐"), "items": []any{cutBy("剪发", "阿峰")}}, 200).Body
	assertPublic(t, body["choices"].(map[string]any))
}
