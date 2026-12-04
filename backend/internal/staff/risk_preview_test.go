package staff_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestSetStaffRolesPreview(t *testing.T) {
	s := open(t)
	id, _ := s.Hire("小李", "002", "stylist", s.Role("发型师"))
	p, perr := s.DraftPreview(t, s.Owner, "set_staff_roles", map[string]any{"staff_id": id, "role_ids": []any{s.Role("前台"), s.Role("发型师")}})
	if perr != nil || p["title"] != "修改 小李 的角色" || optest.PreviewRow(p, "员工") != "小李" || optest.PreviewRow(p, "角色") != "发型师 → 前台、发型师" {
		t.Fatal(p, perr)
	}
	if p, perr = s.DraftPreview(t, s.Owner, "set_staff_roles", map[string]any{"staff_id": id, "role_ids": []any{}}); perr != nil || optest.PreviewRow(p, "角色") != "发型师 → 无角色" {
		t.Fatal(p, perr)
	}
	// 老板底线：唯一在职老板去掉老板角色，预览就不通过。
	p, perr = s.DraftPreview(t, s.Owner, "set_staff_roles", map[string]any{"staff_id": s.Res.OwnerID, "role_ids": []any{}})
	if p != nil || perr == nil || !strings.Contains(perr.(string), "至少要保留一名在职老板") {
		t.Fatal(p, perr)
	}
	// 老板自己改成「老板 + 前台」仍是在职老板，预览通过。
	if p, perr = s.DraftPreview(t, s.Owner, "set_staff_roles", map[string]any{"staff_id": s.Res.OwnerID, "role_ids": []any{s.Role("老板"), s.Role("前台")}}); perr != nil || optest.PreviewRow(p, "角色") != "老板 → 老板、前台" {
		t.Fatal(p, perr)
	}
	// 再有一位老板后，去掉其中一位的老板角色就能通过预览。
	second, _ := s.Hire("二老板", "003", "boss2", s.Role("老板"))
	if p, perr = s.DraftPreview(t, s.Owner, "set_staff_roles", map[string]any{"staff_id": second, "role_ids": []any{}}); perr != nil || optest.PreviewRow(p, "角色") != "老板 → 无角色" {
		t.Fatal(p, perr)
	}
}
