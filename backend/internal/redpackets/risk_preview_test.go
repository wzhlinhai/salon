package redpackets_test

import "testing"

// preview 起草一份草稿再读 get_draft，返回代码预览和预览错误。
func (s *fixture) preview(op string, params any) (map[string]any, any) {
	s.t.Helper()
	d := s.call("create_draft", map[string]any{"operation": op, "params": params, "summary": "", "utterance": ""}, 200)
	got := s.call("get_draft", map[string]any{"id": d["id"]}, 200)
	p, _ := got["preview"].(map[string]any)
	return p, got["preview_error"]
}

func rowValue(p map[string]any, label string) string {
	for _, raw := range p["rows"].([]any) {
		r := raw.(map[string]any)
		if r["label"] == label {
			return r["value"].(string)
		}
	}
	return ""
}

func TestIssueRedPacketPreview(t *testing.T) {
	s := open(t)
	p, perr := s.preview("issue_red_packet", s.input("sold"))
	if perr != nil || p["title"] != "卖给红包顾客一个面额 ¥100.00 的红包，售价 ¥80.00" || rowValue(p, "红包面额") != "¥100.00" || rowValue(p, "售价（实收）") != "¥80.00" || rowValue(p, "有效期至") != "2999-01-01" {
		t.Fatal(p, perr)
	}
	p, perr = s.preview("issue_red_packet", s.input("gift"))
	if perr != nil || p["title"] != "送给红包顾客一个面额 ¥100.00 的红包" || rowValue(p, "收款") != "不收款（赠送）" {
		t.Fatal(p, perr)
	}
	bad := s.input("gift")
	bad["face_value"] = "0"
	if p, perr = s.preview("issue_red_packet", bad); p != nil || perr != "面额须大于零" {
		t.Fatal(p, perr)
	}
}

func TestRevokeRedPacketPreview(t *testing.T) {
	s := open(t)
	packet := s.packet("gift")
	p, perr := s.preview("revoke_red_packet", revoke(packet))
	if perr != nil || p["title"] != "撤回红包顾客的一个面额 ¥100.00 的未用红包" || rowValue(p, "红包状态") != "未用 → 已撤回" || rowValue(p, "原因") != "发错了" {
		t.Fatal(p, perr)
	}
	s.call("revoke_red_packet", revoke(packet), 200)
	if p, perr = s.preview("revoke_red_packet", revoke(packet)); p != nil || perr != "红包已撤回" {
		t.Fatal(p, perr)
	}
}
