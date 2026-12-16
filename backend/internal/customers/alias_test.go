package customers_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

func (s *shop) setAliases(id any, aliases ...string) map[string]any {
	s.t.Helper()
	return s.call("set_customer_aliases", map[string]any{"id": id, "aliases": aliases}, 200)
}

func (s *shop) searchIDs(ch string, query string) []any {
	s.t.Helper()
	for _, c := range s.Channels() {
		if c.Name == ch {
			r := c.Call(s.t, s.MustCaller(s.Owner), "search_customers", map[string]any{"query": query})
			assertEqual(s.t, r.Status, 200)
			return itemIDs(s.t, r)
		}
	}
	s.t.Fatalf("no channel %q", ch)
	return nil
}

func TestSearchCustomersMatchesAliasAndName(t *testing.T) {
	s := open(t)
	a := s.create(map[string]any{"phone": "13800131234", "name": "测试顾客甲"})
	b := s.create(map[string]any{"phone": "13900135678", "name": "测试顾客乙"})
	got := s.setAliases(a["id"], "张姐", " 大波浪 ", "")
	assertEqual(t, got["aliases"], []any{"张姐", "大波浪"})
	assertEqual(t, s.get(a["id"])["aliases"], []any{"张姐", "大波浪"})
	assertEqual(t, s.get(b["id"])["aliases"], []any{})
	for _, ch := range s.Channels() {
		assertEqual(t, s.searchIDs(ch.Name, "张姐"), []any{a["id"]})
		assertEqual(t, s.searchIDs(ch.Name, "波浪"), []any{a["id"]})
		assertEqual(t, s.searchIDs(ch.Name, "测试顾客乙"), []any{b["id"]})
		assertEqual(t, len(s.searchIDs(ch.Name, "李姐")), 0)
	}
	// 整组替换：去掉的别名搜不到了。
	s.setAliases(a["id"], "大波浪")
	assertEqual(t, len(s.searchIDs("http", "张姐")), 0)
}

func TestAliasesStayInTheirOwnStore(t *testing.T) {
	s := open(t)
	own := s.create(map[string]any{"phone": "13800131234", "name": "测试顾客甲"})
	foreign := foreignCustomer(t, s)
	if _, err := s.Pool.Exec(context.Background(),
		`INSERT INTO aliases (tenant_id, store_id, kind, customer_id, alias) VALUES ($1,$2,'customer',$3,'张姐')`,
		s.Res.TenantID, foreign.StoreID, foreign.ID); err != nil {
		t.Fatal(err)
	}
	// 别的门店的别名搜不到，也不占本店的别名。
	assertEqual(t, len(s.searchIDs("http", "张姐")), 0)
	// 顾客是租户内共用的：别的门店给本店这位顾客记的别名，本店也搜不到。
	if _, err := s.Pool.Exec(context.Background(),
		`INSERT INTO aliases (tenant_id, store_id, kind, customer_id, alias) VALUES ($1,$2,'customer',$3,'李姐')`,
		s.Res.TenantID, foreign.StoreID, own["id"]); err != nil {
		t.Fatal(err)
	}
	assertEqual(t, len(s.searchIDs("http", "李姐")), 0)
	s.setAliases(own["id"], "张姐")
	assertEqual(t, s.searchIDs("http", "张姐"), []any{own["id"]})
	err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		found, err := alias.Resolve(context.Background(), q, foreign.StoreID, alias.KindCustomer, "张姐")
		assertEqual(t, len(found), 1)
		assertEqual(t, found[0].ID, foreign.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAliasUniqueSameAsNameAndLimits(t *testing.T) {
	s := open(t)
	a := s.create(map[string]any{"phone": "13800131234", "name": "测试顾客甲"})
	b := s.create(map[string]any{"phone": "13900135678", "name": "测试顾客乙"})
	// 和姓名一样的、重复的不存。
	got := s.setAliases(a["id"], "测试顾客甲", "张姐", "张姐", "ZHANG姐", "zhang姐")
	assertEqual(t, got["aliases"], []any{"张姐", "ZHANG姐"})
	// 同一门店的顾客之间别名唯一，不分大小写。
	for _, dup := range []string{"张姐", "zhang姐"} {
		r := s.call("set_customer_aliases", map[string]any{"id": b["id"], "aliases": []string{dup}}, 409)
		if !strings.Contains(r["detail"].(string), "已被另一个顾客用了") {
			t.Fatal(r)
		}
	}
	assertEqual(t, s.get(b["id"])["aliases"], []any{})
	if r := s.call("set_customer_aliases", map[string]any{"id": b["id"], "aliases": []string{strings.Repeat("长", 21)}}, 409); r["detail"] != "别名最多 20 个字" {
		t.Fatal(r)
	}
	// 追加到第 11 个被拒。
	ten := []string{"甲一", "甲二", "甲三", "甲四", "甲五", "甲六", "甲七", "甲八", "甲九", "甲十"}
	s.setAliases(b["id"], ten...)
	s.call("set_customer_aliases", map[string]any{"id": b["id"], "aliases": append(ten, "甲十一")}, 422)
	d := s.AI(t, s.MustCaller(s.Owner), "add_customer_alias", map[string]any{"id": b["id"], "alias": "甲十一", "summary": "记别名", "utterance": "他们都叫他甲十一"})
	if d.Status != http.StatusConflict || d.Err == nil || !strings.Contains(d.Err.Error(), "一个对象最多 10 个别名") {
		t.Fatalf("%+v", d)
	}
	assertEqual(t, len(s.get(b["id"])["aliases"].([]any)), 10)
	// 没有姓名的顾客也能有别名。
	nameless := s.create(map[string]any{"phone": "13700139999"})
	assertEqual(t, s.setAliases(nameless["id"], "卷发妹")["aliases"], []any{"卷发妹"})
}

func TestAddAliasIsADraftUntilConfirmed(t *testing.T) {
	s := open(t)
	a := s.create(map[string]any{"phone": "13800131234", "name": "测试顾客甲"})
	c := s.MustCaller(s.Owner)
	d := s.AI(t, c, "add_customer_alias", map[string]any{"id": a["id"], "alias": "张姐", "summary": "把「张姐」记为测试顾客甲的别名", "utterance": "张姐就是测试顾客甲"})
	if d.Status != http.StatusOK || d.Body["status"] != "pending" {
		t.Fatal(d)
	}
	assertEqual(t, len(s.searchIDs("http", "张姐")), 0)
	assertEqual(t, s.get(a["id"])["aliases"], []any{})
	s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": d.Body["id"], "version": d.Body["version"]}, 200)
	assertEqual(t, s.searchIDs("http", "张姐"), []any{a["id"]})
	assertEqual(t, s.get(a["id"])["aliases"], []any{"张姐"})
}

func TestMergeMovesAliasesToTheKeptCustomer(t *testing.T) {
	s := open(t)
	keep := s.create(map[string]any{"phone": "13800131234", "name": "测试顾客甲"})
	gone := s.create(map[string]any{"phone": "13900135678", "name": "测试顾客乙"})
	s.setAliases(gone["id"], "张姐")
	s.call("merge_customers", map[string]any{"keep_id": keep["id"], "merged_id": gone["id"]}, 200)
	assertEqual(t, s.get(keep["id"])["aliases"], []any{"张姐"})
	assertEqual(t, s.searchIDs("http", "张姐"), []any{keep["id"]})
}

func TestMergeAliasLimitPreservesBothProfiles(t *testing.T) {
	s := open(t)
	keep := s.create(map[string]any{"phone": "13800131234", "name": "顾客甲"})
	merged := s.create(map[string]any{"phone": "13900135678", "name": "顾客乙"})
	left := []string{"甲一", "甲二", "甲三", "甲四", "甲五", "甲六"}
	right := []string{"乙一", "乙二", "乙三", "乙四", "乙五", "乙六"}
	s.setAliases(keep["id"], left...)
	in := map[string]any{"keep_id": keep["id"], "merged_id": merged["id"]}
	for _, n := range []int{6, 5} {
		s.setAliases(merged["id"], right[:n]...)
		beforeLeft, beforeRight := s.get(keep["id"]), s.get(merged["id"])
		const detail = "合并后别名超过 10 个，请先整理别名"
		if got := s.call("merge_customers", in, 409); got["detail"] != detail {
			t.Fatal(got)
		}
		if p, err := s.DraftPreview(t, s.Owner, "merge_customers", in); p != nil || err == nil || !strings.Contains(err.(string), detail) {
			t.Fatal(p, err)
		}
		assertEqual(t, s.get(keep["id"]), beforeLeft)
		assertEqual(t, s.get(merged["id"]), beforeRight)
	}
	// 本店正好 10 个时可以合并，其他门店的叫法不占本店名额。
	s.setAliases(merged["id"], right[:4]...)
	foreign := foreignCustomer(t, s)
	if _, err := s.Pool.Exec(context.Background(),
		"INSERT INTO aliases (tenant_id, store_id, kind, customer_id, alias) VALUES ($1,$2,'customer',$3,'外店称呼')",
		s.Res.TenantID, foreign.StoreID, merged["id"]); err != nil {
		t.Fatal(err)
	}
	s.call("merge_customers", in, 200)
	assertEqual(t, len(s.get(keep["id"])["aliases"].([]any)), 10)
	assertEqual(t, s.searchIDs("http", "乙四"), []any{keep["id"]})
}

func TestMergeEnforcesLimitInOtherStoresWithoutExposingAliases(t *testing.T) {
	s := open(t)
	keep := s.create(map[string]any{"name": "顾客甲"})
	merged := s.create(map[string]any{"name": "顾客乙"})
	foreign := foreignCustomer(t, s)
	if _, err := s.Pool.Exec(context.Background(), `INSERT INTO aliases (tenant_id, store_id, kind, customer_id, alias)
        SELECT $1, $2, 'customer', CASE WHEN n <= 6 THEN $3::uuid ELSE $4::uuid END, '外店称呼' || n
        FROM generate_series(1, 11) AS n`,
		s.Res.TenantID, foreign.StoreID, keep["id"], merged["id"]); err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"keep_id": keep["id"], "merged_id": merged["id"]}
	if got := s.call("merge_customers", in, 409); got["detail"] != "合并后别名超过 10 个，请先整理别名" {
		t.Fatal(got)
	}
	assertEqual(t, s.get(keep["id"])["aliases"], []any{})
	assertEqual(t, s.get(merged["id"])["aliases"], []any{})
}

func TestResolveRanksExactThenNameThenAlias(t *testing.T) {
	s := open(t)
	byName := s.create(map[string]any{"phone": "13800131234", "name": "张姐发型"})
	byAlias := s.create(map[string]any{"phone": "13900135678", "name": "测试顾客乙"})
	exact := s.create(map[string]any{"phone": "13700139999", "name": "测试顾客丙"})
	s.setAliases(byAlias["id"], "老张姐")
	s.setAliases(exact["id"], "张姐")
	err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		found, err := alias.Resolve(context.Background(), q, s.Res.StoreID, alias.KindCustomer, "张姐")
		if err != nil {
			return err
		}
		var ids []any
		for _, m := range found {
			ids = append(ids, m.ID.String())
		}
		assertEqual(t, ids, []any{exact["id"], byName["id"], byAlias["id"]})
		assertEqual(t, found[0].Exact, true)
		assertEqual(t, found[0].Alias, "张姐")
		assertEqual(t, found[1].Alias, "")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 顾客概览（列表和分组人数）按名称和别名搜索，只认本店的别名：别的门店给同一位顾客记的别名搜不到。
func TestOverviewSearchMatchesOwnStoreAliasesOnly(t *testing.T) {
	s := open(t)
	own := s.create(map[string]any{"phone": "13800131234", "name": "测试顾客甲"})
	s.create(map[string]any{"phone": "13900135678", "name": "测试顾客乙"})
	s.setAliases(own["id"], "张姐")
	foreign := foreignCustomer(t, s)
	if _, err := s.Pool.Exec(context.Background(),
		`INSERT INTO aliases (tenant_id, store_id, kind, customer_id, alias) VALUES ($1,$2,'customer',$3,'李姐')`,
		s.Res.TenantID, foreign.StoreID, own["id"]); err != nil {
		t.Fatal(err)
	}
	listed := func(query string) []any {
		var ids []any
		for _, item := range s.call("list_customer_overview", map[string]any{"query": query}, 200)["items"].([]any) {
			ids = append(ids, item.(map[string]any)["customer"].(map[string]any)["id"])
		}
		return ids
	}
	assertEqual(t, listed("张姐"), []any{own["id"]})
	assertEqual(t, len(listed("李姐")), 0)
	assertEqual(t, len(listed("测试顾客")), 2)
	// 分组人数的查询带同一套搜索条件（操作暂不传搜索词，这里直接调查询）。
	segmentCount := func(query string) int64 {
		var n int64
		now := time.Now()
		err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
			row, err := q.CustomerOverviewSegments(context.Background(), dbgen.CustomerOverviewSegmentsParams{
				StoreID: s.Res.StoreID, Query: query, StaleDays: 90, NewDays: 30,
				Today: pgtype.Date{Time: now, Valid: true}, Now: pgtype.Timestamptz{Time: now, Valid: true},
				TodayStart: pgtype.Timestamptz{Time: now, Valid: true}, TodayEnd: pgtype.Timestamptz{Time: now.Add(24 * time.Hour), Valid: true},
			})
			n = row.AllCount
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	assertEqual(t, segmentCount("张姐"), int64(1))
	assertEqual(t, segmentCount("李姐"), int64(0))
	assertEqual(t, segmentCount("测试顾客"), int64(2))
}

func TestUpdateCustomerProfileSavesAliasesAtomically(t *testing.T) {
	s := open(t)
	a := s.create(map[string]any{"phone": "13800131234", "name": "顾客甲"})
	b := s.create(map[string]any{"phone": "13900135678", "name": "顾客乙"})
	s.setAliases(b["id"], "已占名")

	saved := s.call("update_customer_profile", map[string]any{"id": a["id"], "name": "改名甲", "aliases": []string{"张姐"}}, 200)
	assertEqual(t, saved["name"], "改名甲")
	assertEqual(t, saved["aliases"], []any{"张姐"})
	// 不传 aliases 时只改资料，不动已有别名。
	kept := s.call("update_customer_profile", map[string]any{"id": a["id"], "name": "再改名甲"}, 200)
	assertEqual(t, kept["aliases"], []any{"张姐"})

	r := s.call("update_customer_profile", map[string]any{"id": a["id"], "name": "不应保存", "aliases": []string{"已占名"}}, 409)
	if r["detail"] != "别名「已占名」已被另一个顾客用了" {
		t.Fatal(r)
	}
	still := s.get(a["id"])
	assertEqual(t, still["name"], "再改名甲")
	assertEqual(t, still["aliases"], []any{"张姐"})
}
