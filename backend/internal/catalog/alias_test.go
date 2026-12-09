package catalog_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

func names(body map[string]any) []any {
	var out []any
	for _, item := range body["items"].([]any) {
		out = append(out, item.(map[string]any)["name"])
	}
	return out
}

func TestItemAliasesSearchUniqueAndDraft(t *testing.T) {
	s := open(t)
	perm := s.call("create_item", input("测试烫发"), 200)
	cut := s.call("create_item", input("测试剪发"), 200)
	got := s.call("set_item_aliases", map[string]any{"id": perm["id"], "aliases": []string{"大波浪", "测试烫发", "卷发"}}, 200)
	if strings.Join(toStrings(got["aliases"]), "|") != "大波浪|卷发" {
		t.Fatalf("aliases = %v", got["aliases"])
	}
	if list := s.call("list_items", map[string]any{"query": "波浪"}, 200); len(names(list)) != 1 || names(list)[0] != "测试烫发" {
		t.Fatalf("search by alias: %v", names(list))
	}
	if list := s.call("list_items", map[string]any{"query": "剪"}, 200); len(names(list)) != 1 || names(list)[0] != "测试剪发" {
		t.Fatalf("search by name: %v", names(list))
	}
	if list := s.call("list_items", map[string]any{}, 200); len(names(list)) != 2 {
		t.Fatalf("no query lists all: %v", names(list))
	}
	if r := s.call("set_item_aliases", map[string]any{"id": cut["id"], "aliases": []string{"大波浪"}}, 409); !strings.Contains(r["detail"].(string), "已被另一个项目用了") {
		t.Fatal(r)
	}
	// 记为别名只起草，确认后才生效。
	d := s.AI(t, s.MustCaller(s.Owner), "add_item_alias", map[string]any{"id": cut["id"], "alias": "剪头", "summary": "把「剪头」记为测试剪发的别名", "utterance": "剪头就是剪发"})
	if d.Status != 200 {
		t.Fatalf("%+v", d)
	}
	if list := s.call("list_items", map[string]any{"query": "剪头"}, 200); len(names(list)) != 0 {
		t.Fatalf("unconfirmed alias found: %v", names(list))
	}
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": d.Body["id"], "version": d.Body["version"]}, 200)
	if list := s.call("list_items", map[string]any{"query": "剪头"}, 200); len(names(list)) != 1 {
		t.Fatalf("confirmed alias not found: %v", names(list))
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// 按叫法找人或项目只在本店里找：别的门店同租户的名称和别名都不命中，在别的门店里照常命中。
func TestItemResolveStaysInOwnStore(t *testing.T) {
	s := open(t)
	var otherStore, otherID uuid.UUID
	if err := s.Pool.QueryRow(t.Context(), `INSERT INTO stores(tenant_id,name) VALUES($1,'别店') RETURNING id`, s.Res.TenantID).Scan(&otherStore); err != nil {
		t.Fatal(err)
	}
	if err := s.Pool.QueryRow(t.Context(), `INSERT INTO items(tenant_id,store_id,name,kind,price) VALUES($1,$2,'外店烫发','service',1) RETURNING id`, s.Res.TenantID, otherStore).Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(t.Context(), `INSERT INTO aliases (tenant_id, store_id, kind, item_id, alias) VALUES ($1,$2,'item',$3,'外店波浪')`, s.Res.TenantID, otherStore, otherID); err != nil {
		t.Fatal(err)
	}
	resolve := func(store uuid.UUID, term string) []alias.Match {
		var found []alias.Match
		err := db.InTenant(t.Context(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
			var err error
			found, err = alias.Resolve(t.Context(), q, store, alias.KindItem, term)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	for _, term := range []string{"外店烫发", "外店波浪"} {
		if found := resolve(s.Res.StoreID, term); len(found) != 0 {
			t.Errorf("%q found in another store: %+v", term, found)
		}
		if found := resolve(otherStore, term); len(found) != 1 || found[0].ID != otherID {
			t.Errorf("%q not found in its own store: %+v", term, found)
		}
	}
}
