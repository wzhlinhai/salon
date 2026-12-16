package redpackets_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestIssueRedPacketPreview(t *testing.T) {
	s := open(t)
	p, perr := s.DraftPreview(t, s.Owner, "issue_red_packet", s.input("sold"))
	if perr != nil || p["title"] != "卖给红包顾客一个面额 ¥100.00 的红包，售价 ¥80.00" || optest.PreviewRow(p, "红包面额") != "¥100.00" || optest.PreviewRow(p, "售价（实收）") != "¥80.00" || optest.PreviewRow(p, "有效期至") != "2999-01-01" {
		t.Fatal(p, perr)
	}
	p, perr = s.DraftPreview(t, s.Owner, "issue_red_packet", s.input("gift"))
	if perr != nil || p["title"] != "送给红包顾客一个面额 ¥100.00 的红包" || optest.PreviewRow(p, "收款") != "不收款（赠送）" {
		t.Fatal(p, perr)
	}
	bad := s.input("gift")
	bad["face_value"] = "0"
	if p, perr = s.DraftPreview(t, s.Owner, "issue_red_packet", bad); p != nil || perr != "面额须大于零" {
		t.Fatal(p, perr)
	}
}

func TestRevokeRedPacketPreview(t *testing.T) {
	s := open(t)
	packet := s.packet("gift")
	p, perr := s.DraftPreview(t, s.Owner, "revoke_red_packet", revoke(packet))
	if perr != nil || p["title"] != "撤回红包顾客的一个面额 ¥100.00 的未用红包" || optest.PreviewRow(p, "红包状态") != "未用 → 已撤回" || optest.PreviewRow(p, "原因") != "发错了" {
		t.Fatal(p, perr)
	}
	s.call("revoke_red_packet", revoke(packet), 200)
	if p, perr = s.DraftPreview(t, s.Owner, "revoke_red_packet", revoke(packet)); p != nil || perr != "红包已撤回" {
		t.Fatal(p, perr)
	}
}
