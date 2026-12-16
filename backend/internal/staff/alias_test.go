package staff_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestStaffAliasesSearchUniqueAndDraft(t *testing.T) {
	s := optest.OpenShop(t)
	a, _ := s.Hire("测试员工甲", "902", "alias-a", s.Role("发型师"))
	b, _ := s.Hire("测试员工乙", "903", "alias-b", s.Role("发型师"))
	got := s.Call(t, s.Owner, "set_staff_aliases", map[string]any{"id": a, "aliases": []string{"阿峰", "测试员工甲"}}, 200).Body
	if aliases := got["aliases"].([]any); len(aliases) != 1 || aliases[0] != "阿峰" {
		t.Fatalf("aliases = %v", got["aliases"])
	}
	list := s.Call(t, s.Owner, "list_staff_options", map[string]any{"query": "阿峰"}, 200).Body
	if items := list["staff"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != a.String() {
		t.Fatalf("search by alias: %v", list)
	}
	if list = s.Call(t, s.Owner, "list_staff_options", map[string]any{"query": "测试员工"}, 200).Body; len(list["staff"].([]any)) != 2 {
		t.Fatalf("search by name: %v", list)
	}
	r := s.Call(t, s.Owner, "set_staff_aliases", map[string]any{"id": b, "aliases": []string{"阿峰"}}, 409).Body
	if !strings.Contains(r["detail"].(string), "已被另一个员工用了") {
		t.Fatal(r)
	}
	d := s.AI(t, s.MustCaller(s.Owner), "add_staff_alias", map[string]any{"id": b, "alias": "乙哥", "summary": "把「乙哥」记为测试员工乙的别名", "utterance": "乙哥是测试员工乙"})
	if d.Status != 200 {
		t.Fatalf("%+v", d)
	}
	if list = s.Call(t, s.Owner, "list_staff_options", map[string]any{"query": "乙哥"}, 200).Body; len(list["staff"].([]any)) != 0 {
		t.Fatalf("unconfirmed alias found: %v", list)
	}
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": d.Body["id"], "version": d.Body["version"]}, 200)
	if list = s.Call(t, s.Owner, "list_staff_options", map[string]any{"query": "乙哥"}, 200).Body; len(list["staff"].([]any)) != 1 {
		t.Fatalf("confirmed alias not found: %v", list)
	}
	if st := s.Call(t, s.Owner, "list_staff", map[string]any{}, 200).Body["staff"].([]any); len(st) == 0 {
		t.Fatal("list_staff empty")
	}
}

// 按叫法找人或项目只在本店里找：别的门店同租户的名称和别名都不命中，在别的门店里照常命中。
func TestStaffResolveStaysInOwnStore(t *testing.T) {
	s := optest.OpenShop(t)
	var otherStore, otherID uuid.UUID
	if err := s.Pool.QueryRow(t.Context(), `INSERT INTO stores(tenant_id,name) VALUES($1,'别店') RETURNING id`, s.Res.TenantID).Scan(&otherStore); err != nil {
		t.Fatal(err)
	}
	if err := s.Pool.QueryRow(t.Context(), `INSERT INTO staff(tenant_id,store_id,name,number) VALUES($1,$2,'外店员工','999') RETURNING id`, s.Res.TenantID, otherStore).Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(t.Context(), `INSERT INTO aliases (tenant_id, store_id, kind, staff_id, alias) VALUES ($1,$2,'staff',$3,'外店叫法')`, s.Res.TenantID, otherStore, otherID); err != nil {
		t.Fatal(err)
	}
	resolve := func(store uuid.UUID, term string) []alias.Match {
		var found []alias.Match
		err := db.InTenant(t.Context(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
			var err error
			found, err = alias.Resolve(t.Context(), q, store, alias.KindStaff, term)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	for _, term := range []string{"外店员工", "外店叫法"} {
		if found := resolve(s.Res.StoreID, term); len(found) != 0 {
			t.Errorf("%q found in another store: %+v", term, found)
		}
		if found := resolve(otherStore, term); len(found) != 1 || found[0].ID != otherID {
			t.Errorf("%q not found in its own store: %+v", term, found)
		}
	}
}

func TestStaffSaveSavesAliasesAtomically(t *testing.T) {
	s := optest.OpenShop(t)
	a, _ := s.Hire("保存员工甲", "910", "alias-save-a", s.Role("发型师"))
	b, _ := s.Hire("保存员工乙", "911", "alias-save-b", s.Role("发型师"))
	created := s.Call(t, s.Owner, "create_staff", map[string]any{
		"name": "保存员工丙", "number": "912", "role_ids": []any{s.Role("发型师")}, "aliases": []string{"阿丙"},
	}, 200).Body
	if aliases := created["aliases"].([]any); len(aliases) != 1 || aliases[0] != "阿丙" {
		t.Fatalf("create staff aliases = %v", created["aliases"])
	}
	find := func(id uuid.UUID) map[string]any {
		t.Helper()
		for _, raw := range s.Call(t, s.Owner, "list_staff", map[string]any{}, 200).Body["staff"].([]any) {
			staff := raw.(map[string]any)
			if staff["id"] == id.String() {
				return staff
			}
		}
		t.Fatalf("staff %s not found", id)
		return nil
	}

	s.Call(t, s.Owner, "set_staff_aliases", map[string]any{"id": a, "aliases": []string{"阿甲"}}, 200)
	r := s.Call(t, s.Owner, "update_staff", map[string]any{"staff_id": b, "name": "不应保存", "number": "911", "aliases": []string{"阿甲"}}, 409).Body
	if r["detail"] != "别名「阿甲」已被另一个员工用了" {
		t.Fatal(r)
	}
	still := find(b)
	if still["name"] != "保存员工乙" || len(still["aliases"].([]any)) != 0 {
		t.Fatal(still)
	}

	updated := s.Call(t, s.Owner, "update_staff", map[string]any{"staff_id": b, "name": "改名员工乙", "number": "911", "aliases": []string{"阿乙"}}, 200).Body
	if updated["name"] != "改名员工乙" || updated["aliases"].([]any)[0] != "阿乙" {
		t.Fatal(updated)
	}
	// 不传 aliases 时只改档案，不动已有别名。
	kept := s.Call(t, s.Owner, "update_staff", map[string]any{"staff_id": b, "name": "再改名员工乙", "number": "911"}, 200).Body
	if aliases := kept["aliases"].([]any); len(aliases) != 1 || aliases[0] != "阿乙" {
		t.Fatalf("omitted aliases changed them: %v", kept)
	}

	r = s.Call(t, s.Owner, "create_staff", map[string]any{"name": "不应创建", "number": "913", "role_ids": []any{}, "aliases": []string{"阿甲"}}, 409).Body
	if r["detail"] != "别名「阿甲」已被另一个员工用了" {
		t.Fatal(r)
	}
	for _, raw := range s.Call(t, s.Owner, "list_staff", map[string]any{}, 200).Body["staff"].([]any) {
		if raw.(map[string]any)["name"] == "不应创建" {
			t.Fatal("refused create_staff left a row behind")
		}
	}
}
