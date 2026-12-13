package trends_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/trends"
)

// fixture 是一家装好假来源的店。
type fixture struct {
	*optest.Shop
	t   *testing.T
	xhs *trends.FakeKeywordSource
	dy  *trends.FakeKeywordSource
	wx  *trends.FakeArticleSource
	svc *trends.Service
	// lastCollect 是最近一次采集的时刻：看总览时把业务时钟拨到这里，「近 7 天」「本月」才不随真实日期漂走。
	lastCollect time.Time
}

func open(t *testing.T, monthly int) *fixture {
	t.Helper()
	f := &fixture{Shop: optest.OpenShop(t), t: t}
	f.xhs = trends.NewFakeKeywordSource(trends.Xiaohongshu)
	f.dy = trends.NewFakeKeywordSource(trends.Douyin)
	f.wx = trends.NewFakeArticleSource()
	f.svc = &trends.Service{Keyword: []trends.KeywordSource{f.xhs, f.dy}, Articles: f.wx, MonthlyCalls: monthly}
	f.SetTrends(f.svc)
	return f
}

func (f *fixture) call(op string, in any, want int) map[string]any {
	f.t.Helper()
	return f.Call(f.t, f.Owner, op, in, want).Body
}

func names(body map[string]any, field string) []string {
	var out []string
	for _, it := range body["items"].([]any) {
		out = append(out, it.(map[string]any)[field].(string))
	}
	return out
}

func numbered(prefix string, n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = prefix + string(rune('A'+i))
	}
	return out
}

func TestKeywordListRoundTripOnBothChannels(t *testing.T) {
	s := open(t, 0)
	got := s.call("add_trend_keywords", map[string]any{"keywords": []any{"  挑染 ", "发际线", "挑染"}}, 200)
	if strings.Join(names(got, "keyword"), ",") != "发际线,挑染" && strings.Join(names(got, "keyword"), ",") != "挑染,发际线" {
		t.Fatalf("after add = %v", got)
	}
	if got["limit"] != float64(trends.MaxKeywords) {
		t.Fatalf("limit = %v", got["limit"])
	}
	again := s.call("add_trend_keywords", map[string]any{"keywords": []any{"挑染"}}, 200)
	if len(names(again, "keyword")) != 2 {
		t.Fatalf("duplicate was added: %v", again)
	}
	for _, ch := range s.Channels() {
		r := ch.Call(t, s.MustCaller(s.Owner), "list_trend_keywords", map[string]any{})
		if r.Status != 200 || len(names(r.Body, "keyword")) != 2 {
			t.Fatal(ch.Name, r)
		}
	}
	id := got["items"].([]any)[0].(map[string]any)["id"]
	left := s.call("delete_trend_keyword", map[string]any{"id": id}, 200)
	if len(names(left, "keyword")) != 1 {
		t.Fatalf("after delete = %v", left)
	}
	r := s.Call(t, s.Owner, "delete_trend_keyword", map[string]any{"id": id}, 404)
	if r.Detail() == "" {
		t.Fatal(r)
	}
}

func TestKeywordListCap(t *testing.T) {
	s := open(t, 0)
	s.call("add_trend_keywords", map[string]any{"keywords": numbered("词", trends.MaxKeywords-1)}, 200)
	r := s.Call(t, s.Owner, "add_trend_keywords", map[string]any{"keywords": []any{"新词甲", "新词乙"}}, 409)
	if r.Detail() != "关键词名单最多 20 个，先删掉不用的再加" {
		t.Fatal(r)
	}
	// 被拒的一次整笔回滚：名单还是 19 个，不会塞进一个就停。
	if got := s.call("list_trend_keywords", map[string]any{}, 200); len(names(got, "keyword")) != trends.MaxKeywords-1 {
		t.Fatalf("rejected call left %v", got)
	}
	s.call("add_trend_keywords", map[string]any{"keywords": []any{"新词甲"}}, 200)
	// 满员后再加已有的词不算超，加新词才拒。
	s.call("add_trend_keywords", map[string]any{"keywords": []any{"新词甲"}}, 200)
	r = s.Call(t, s.Owner, "add_trend_keywords", map[string]any{"keywords": []any{"新词乙"}}, 409)
	if r.Detail() != "关键词名单最多 20 个，先删掉不用的再加" {
		t.Fatal(r)
	}
}

func TestKeywordLengthRule(t *testing.T) {
	s := open(t, 0)
	r := s.Call(t, s.Owner, "add_trend_keywords", map[string]any{"keywords": []any{strings.Repeat("长", 21)}}, 409)
	if r.Detail() != "关键词不能超过 20 字" {
		t.Fatal(r)
	}
	r = s.Call(t, s.Owner, "add_trend_keywords", map[string]any{"keywords": []any{"   "}}, 409)
	if r.Detail() != "关键词不能为空" {
		t.Fatal(r)
	}
}

func TestAccountListRoundTripAndCap(t *testing.T) {
	s := open(t, 0)
	got := s.call("add_trend_accounts", map[string]any{"names": []any{"美发观察", "美发观察", "染发笔记"}}, 200)
	if len(names(got, "name")) != 2 || got["limit"] != float64(trends.MaxAccounts) {
		t.Fatal(got)
	}
	for _, ch := range s.Channels() {
		r := ch.Call(t, s.MustCaller(s.Owner), "list_trend_accounts", map[string]any{})
		if r.Status != 200 || len(names(r.Body, "name")) != 2 {
			t.Fatal(ch.Name, r)
		}
	}
	s.call("add_trend_accounts", map[string]any{"names": numbered("号", trends.MaxAccounts-2)}, 200)
	r := s.Call(t, s.Owner, "add_trend_accounts", map[string]any{"names": []any{"多出来的号"}}, 409)
	if r.Detail() != "公众号名单最多 20 个，先删掉不用的再加" {
		t.Fatal(r)
	}
	r = s.Call(t, s.Owner, "add_trend_accounts", map[string]any{"names": []any{strings.Repeat("长", 41)}}, 409)
	if r.Detail() != "公众号名字不能超过 40 字" {
		t.Fatal(r)
	}
	id := got["items"].([]any)[0].(map[string]any)["id"]
	if left := s.call("delete_trend_account", map[string]any{"id": id}, 200); len(names(left, "name")) != trends.MaxAccounts-1 {
		t.Fatal(left)
	}
	s.Call(t, s.Owner, "delete_trend_account", map[string]any{"id": uuid.New()}, 404)
}

// otherStore 在同一租户下开第二家门店，返回那边老板的登录凭证。
func (s *fixture) otherStore() string {
	s.t.Helper()
	staffID, token := s.Hire("二店老板", "002", "second", s.Role("老板"))
	tx := dbtest.AppTx(s.t, s.Pool, s.Res.TenantID)
	var store uuid.UUID
	if err := tx.QueryRow(s.t.Context(), "INSERT INTO stores (tenant_id,name) VALUES ($1,'二店') RETURNING id", s.Res.TenantID).Scan(&store); err != nil {
		s.t.Fatal(err)
	}
	dbtest.Exec(s.t, tx, "UPDATE staff SET store_id=$2 WHERE id=$1", staffID, store)
	dbtest.Commit(s.t, tx)
	return token
}

func TestListsAreStoreScoped(t *testing.T) {
	s := open(t, 0)
	added := s.call("add_trend_keywords", map[string]any{"keywords": []any{"挑染"}}, 200)
	acct := s.call("add_trend_accounts", map[string]any{"names": []any{"美发观察"}}, 200)
	other := s.otherStore()
	if got := s.Call(t, other, "list_trend_keywords", map[string]any{}, 200).Body; len(got["items"].([]any)) != 0 {
		t.Fatalf("other store sees %v", got)
	}
	if got := s.Call(t, other, "list_trend_accounts", map[string]any{}, 200).Body; len(got["items"].([]any)) != 0 {
		t.Fatalf("other store sees %v", got)
	}
	s.Call(t, other, "delete_trend_keyword", map[string]any{"id": added["items"].([]any)[0].(map[string]any)["id"]}, 404)
	s.Call(t, other, "delete_trend_account", map[string]any{"id": acct["items"].([]any)[0].(map[string]any)["id"]}, 404)
	// 二店的名单从零数起，同名的词不挡路。
	s.Call(t, other, "add_trend_keywords", map[string]any{"keywords": []any{"挑染"}}, 200)
	if got := s.call("list_trend_keywords", map[string]any{}, 200); len(names(got, "keyword")) != 1 {
		t.Fatal(got)
	}
}

func TestTrendPermissions(t *testing.T) {
	s := open(t, 0)
	_, token := s.Hire("发型师", "003", "trend-stylist", s.Role("发型师"))
	caller := s.MustCaller(token)
	for _, ch := range s.Channels() {
		for _, op := range []string{"list_trend_keywords", "list_trend_accounts", "get_trend_snapshot", "get_trend_series"} {
			r := ch.Call(t, caller, op, map[string]any{})
			if r.Status != 403 || r.Detail() != "permission denied" {
				t.Errorf("%s %s: %d %s", ch.Name, op, r.Status, r.Detail())
			}
		}
	}
	// 概览只给页面用（不进 AI 工具），人用的路径同样按权限拒绝。
	if r := s.HTTPWithToken(t, token, "get_trend_overview", map[string]any{}); r.Status != 403 || r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	for op, in := range map[string]map[string]any{
		"add_trend_keywords":   {"keywords": []any{"挑染"}},
		"add_trend_accounts":   {"names": []any{"美发观察"}},
		"delete_trend_keyword": {"id": "00000000-0000-0000-0000-000000000001"},
		"delete_trend_account": {"id": "00000000-0000-0000-0000-000000000001"},
	} {
		if r := s.HTTPWithToken(t, token, op, in); r.Status != 403 || r.Detail() != "permission denied" {
			t.Fatalf("%s: %d %s", op, r.Status, r.Detail())
		}
	}
	// 老板能看，也能经 AI 起草。
	for _, ch := range s.Channels() {
		for _, op := range []string{"list_trend_keywords", "get_trend_snapshot", "get_trend_series"} {
			if r := ch.Call(t, s.MustCaller(s.Owner), op, map[string]any{}); r.Status != 200 {
				t.Errorf("%s %s: %v", ch.Name, op, r)
			}
		}
	}
	s.call("get_trend_overview", map[string]any{}, 200)
}

// AI 起草名单：确认之前名单不变，确认后才生效。
func TestAIDraftedListsTakeEffectOnlyAfterConfirmation(t *testing.T) {
	s := open(t, 0)
	owner := s.MustCaller(s.Owner)
	for _, tc := range []struct {
		op, list string
		args     map[string]any
	}{
		{"add_trend_keywords", "list_trend_keywords", map[string]any{"keywords": []any{"挑染"}}},
		{"add_trend_accounts", "list_trend_accounts", map[string]any{"names": []any{"美发观察"}}},
	} {
		before := s.call(tc.list, map[string]any{}, 200)
		draft := optest.RequireDraftCreated(t, s.AI(t, owner, tc.op, tc.args), len(s.call(tc.list, map[string]any{}, 200)["items"].([]any)) == len(before["items"].([]any)))
		s.Call(t, s.Owner, "confirm_draft", map[string]any{"id": draft["id"], "version": draft["version"]}, 200)
		after := s.call(tc.list, map[string]any{}, 200)
		if len(after["items"].([]any)) != 1 {
			t.Fatalf("%s after confirm = %v", tc.op, after)
		}
	}
}
