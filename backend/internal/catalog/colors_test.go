package catalog_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/catalog"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

func TestColorOf(t *testing.T) {
	dye := "dye"
	cases := []struct {
		chosen         *string
		category, name string
		color          string
		sure           bool
	}{
		{nil, "护理区", "修护A", "care", true},
		{nil, "护理区", "烫染精华-隔离", "care", true},
		{nil, "洗剪区", "洗吹", "cut", true},
		{nil, "烫染区", "染发A", "dye", true},
		{nil, "烫染区", "洗色", "dye", true},
		{nil, "烫染区", "蛋白矫正A", "perm", true},
		{nil, "烫染区", "XS-烫染", "perm", false},
		{nil, "烫染区", "打蜡", "perm", false},
		{nil, "接发", "无痕接发A", "cut", false},
		{nil, "", "剪发", "cut", true},
		{nil, "", "全头染发", "dye", true},
		{nil, "", "纹理烫", "perm", true},
		{nil, "", "染后护理", "care", true},
		{nil, "", "烫后发膜", "care", true},
		{nil, "", "头皮spa", "care", true},
		{&dye, "护理区", "剪发", "dye", true},
	}
	for _, c := range cases {
		color, sure := catalog.ColorOf(c.chosen, c.category, c.name)
		if color != c.color || sure != c.sure {
			t.Errorf("%q/%q: got %s,%v want %s,%v", c.category, c.name, color, sure, c.color, c.sure)
		}
	}
}

func colorMap(t *testing.T, body map[string]any) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, it := range body["items"].([]any) {
		m := it.(map[string]any)
		out[m["item_id"].(string)] = m
	}
	return out
}

func TestItemColorsRoundTrip(t *testing.T) {
	s := open(t)
	cut := s.call("create_item", input("剪发"), 200)
	goods := input("洗发水")
	goods["kind"] = "goods"
	g := s.call("create_item", goods, 200)
	dyed := s.call("create_item", input("全头染发"), 200)
	listed := colorMap(t, s.call("list_item_colors", map[string]any{}, 200))
	if len(listed) != 2 || listed[g["id"].(string)] != nil || listed[cut["id"].(string)]["color"] != "cut" || listed[dyed["id"].(string)]["color"] != "dye" {
		t.Fatal(listed)
	}
	// 不填不改；改了之后返回全量。
	r := s.call("set_item_basics", map[string]any{"items": []any{
		map[string]any{"id": cut["id"], "duration_minutes": 45},
		map[string]any{"id": dyed["id"], "color": "perm"},
	}}, 200)
	got := colorMap(t, r)
	if got[dyed["id"].(string)]["color"] != "perm" || got[dyed["id"].(string)]["sure"] != true || got[cut["id"].(string)]["color"] != "cut" {
		t.Fatal(got)
	}
	items := s.call("list_items", map[string]any{}, 200)["items"].([]any)
	for _, it := range items {
		m := it.(map[string]any)
		switch m["id"] {
		case cut["id"]:
			if m["duration_minutes"] != float64(45) {
				t.Fatal(m)
			}
		case dyed["id"]:
			if m["duration_minutes"] != float64(0) {
				t.Fatal(m)
			}
			if _, has := m["color"]; has {
				t.Fatal("item view exposes color")
			}
		}
	}
	// update_item 保留颜色。
	s.call("update_item", update(input("全头染发"), dyed["id"]), 200)
	if colorMap(t, s.call("list_item_colors", map[string]any{}, 200))[dyed["id"].(string)]["color"] != "perm" {
		t.Fatal("update_item cleared color")
	}
}

func auditCount(t *testing.T, s *fixture, action string) int {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	var n int
	if err := tx.QueryRow(context.Background(), "SELECT count(*) FROM audit_log WHERE action=$1", action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSetItemBasicsAuditOnlyOnChange(t *testing.T) {
	s := open(t)
	a := s.call("create_item", input("剪发"), 200)
	b := s.call("create_item", input("染发"), 200)
	s.call("set_item_basics", map[string]any{"items": []any{map[string]any{"id": a["id"], "duration_minutes": 30, "color": "cut"}}}, 200)
	if n := auditCount(t, s, "set_item_basics"); n != 1 {
		t.Fatal(n)
	}
	s.call("set_item_basics", map[string]any{"items": []any{
		map[string]any{"id": a["id"], "duration_minutes": 30, "color": "cut"},
		map[string]any{"id": b["id"]},
	}}, 200)
	if n := auditCount(t, s, "set_item_basics"); n != 1 {
		t.Fatal("no-change wrote audit", n)
	}
}

func TestSetItemBasicsAllOrNothing(t *testing.T) {
	s := open(t)
	a := s.call("create_item", input("剪发"), 200)
	goods := input("洗发水")
	goods["kind"] = "goods"
	g := s.call("create_item", goods, 200)
	other := s.OtherStore(t, "别家店")
	foreign := uuid.New()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if err := tx.QueryRow(context.Background(), "INSERT INTO items (tenant_id,store_id,name,price) VALUES ($1,$2,'外店项目',1) RETURNING id", s.Res.TenantID, other).Scan(&foreign); err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	change := map[string]any{"id": a["id"], "duration_minutes": 60}
	bad := []map[string]any{
		{"id": foreign, "duration_minutes": 10},
		{"id": uuid.New(), "duration_minutes": 10},
		{"id": g["id"], "color": "cut"},
		{"id": a["id"], "duration_minutes": 5},
	}
	for _, b := range bad {
		want := 404
		if b["id"] == g["id"] || b["id"] == a["id"] {
			want = 409
		}
		r := s.call("set_item_basics", map[string]any{"items": []any{change, b}}, want)
		switch b["id"] {
		case g["id"]:
			if r["detail"] != "只有服务项目能设置颜色类别：洗发水" {
				t.Fatal(r)
			}
		case a["id"]:
			if r["detail"] != "项目重复" {
				t.Fatal(r)
			}
		}
		for _, it := range s.call("list_items", map[string]any{}, 200)["items"].([]any) {
			if it.(map[string]any)["id"] == a["id"] && it.(map[string]any)["duration_minutes"] != float64(0) {
				t.Fatal("batch partially applied", b)
			}
		}
	}
	if n := auditCount(t, s, "set_item_basics"); n != 0 {
		t.Fatal(n)
	}
	for _, m := range colorMap(t, s.call("list_item_colors", map[string]any{}, 200)) {
		if m["item_id"] == foreign.String() {
			t.Fatal("foreign item listed")
		}
	}
	// 商品只改时长是允许的。
	s.call("set_item_basics", map[string]any{"items": []any{map[string]any{"id": g["id"], "duration_minutes": 5}}}, 200)
}

func TestSetItemBasicsPermission(t *testing.T) {
	s := open(t)
	a := s.call("create_item", input("剪发"), 200)
	_, token := s.Hire("发型师", "002", "stylist", s.Role("发型师"))
	r := s.HTTPWithToken(t, token, "set_item_basics", map[string]any{"items": []any{map[string]any{"id": a["id"], "color": "cut"}}})
	if r.Status != 403 || r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	if r := s.HTTPWithToken(t, token, "list_item_colors", map[string]any{}); r.Status != 200 {
		t.Fatal(r)
	}
}
