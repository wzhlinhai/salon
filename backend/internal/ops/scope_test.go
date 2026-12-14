package ops_test

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// scopedReads 是结果按权限范围收窄的 AI 读工具，及能让它们跑通的参数。
// 增减工具要同时改这里和操作声明的 ScopedBy，TestScopedReadToolsMatchInventory 对账。
func scopedReads() map[string]map[string]any {
	day := map[string]any{"date_from": "2026-01-01", "date_to": "2026-01-02"}
	return map[string]map[string]any{
		"list_performance":        day,
		"list_guest_visits":       day,
		"list_commissions":        day,
		"get_staff_report":        {"from": "2026-01-01", "to": "2026-01-02"},
		"list_appointments":       {"from": "2026-01-01", "to": "2026-01-02"},
		"list_audit_log":          {},
		"get_customers":           {"ids": []string{uuid.NewString()}},
		"search_customers":        {},
		"lookup_customer_context": {"query": "不存在"},
		"list_customer_overview":  {},
		"get_customer_segments":   {},
		"list_outstanding_debts":  {},
		"get_card_balance_report": {},
		"list_revisit_candidates": {},
	}
}

// withScope 返回把 p 的数据范围改成 scope 的调用者副本。
func withScope(c ops.Caller, p ops.Permission, scope ops.Scope) ops.Caller {
	c.Permissions = maps.Clone(c.Permissions)
	g := c.Permissions[p]
	g.Scope = scope
	c.Permissions[p] = g
	return c
}

func callScoped(t *testing.T, s *optest.Shop, c ops.Caller, name string, args map[string]any) map[string]json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Registry.CallReadTool(context.Background(), c, name, raw)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(out, &fields); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return fields
}

// scopeOf 是每个工具按哪项权限收窄。
func scopeOf(name string) ops.Permission {
	switch name {
	case "list_performance", "list_guest_visits", "list_commissions", "get_staff_report":
		return perm.PerformanceView
	case "list_appointments":
		return perm.BookingManage
	}
	return perm.CustomerView
}

// TestScopedReadsSayWhenResultIsOnlyTheCallersOwn 证明只有本人范围的调用者读这些工具时，结果顶层带 scope=self 和说明；全店范围不带。
func TestScopedReadsSayWhenResultIsOnlyTheCallersOwn(t *testing.T) {
	s := optest.OpenShop(t)
	owner := s.MustCaller(s.Owner)
	for name, args := range scopedReads() {
		p := scopeOf(name)
		self := callScoped(t, s, withScope(owner, p, ops.ScopeSelf), name, args)
		var scope, note string
		if err := json.Unmarshal(self["scope"], &scope); err != nil || scope != "self" {
			t.Errorf("%s: scope = %s, want self", name, self["scope"])
		}
		if err := json.Unmarshal(self["scope_note"], &note); err != nil || note != ops.ScopeNote(p) {
			t.Errorf("%s: scope_note = %s, want the shared note", name, self["scope_note"])
		}
		store := callScoped(t, s, withScope(owner, p, ops.ScopeStore), name, args)
		if _, ok := store["scope"]; ok {
			t.Errorf("%s: store-wide result carries scope %s", name, store["scope"])
		}
		if _, ok := store["scope_note"]; ok {
			t.Errorf("%s: store-wide result carries a scope note", name)
		}
	}
}

// TestScopeNotesAreFixedTextPerPermission 证明每项范围权限都有一句固定说明，不含姓名或手机号，也不把别的权限的范围说成这一项的。
func TestScopeNotesAreFixedTextPerPermission(t *testing.T) {
	seen := map[string]ops.Permission{}
	for _, p := range []ops.Permission{perm.PerformanceView, perm.BookingManage, perm.CustomerView} {
		note := ops.ScopeNote(p)
		if note == "" {
			t.Fatalf("no scope note for %s", p)
		}
		if other, dup := seen[note]; dup {
			t.Fatalf("%s and %s share one note", p, other)
		}
		seen[note] = p
		for _, bad := range []string{"王", "138", "手机", "你"} {
			if strings.Contains(note, bad) {
				t.Fatalf("scope note of %s mentions %q", p, bad)
			}
		}
	}
	if n := ops.ScopeNote(perm.PerformanceView); strings.Contains(n, "顾客") || strings.Contains(n, "预约") {
		t.Fatalf("performance note talks about customers or bookings: %s", n)
	}
	if n := ops.ScopeNote(perm.BookingManage); strings.Contains(n, "业绩") || strings.Contains(n, "顾客") {
		t.Fatalf("booking note talks about performance or customers: %s", n)
	}
	if n := ops.ScopeNote(perm.CustomerView); strings.Contains(n, "业绩") || strings.Contains(n, "预约") {
		t.Fatalf("customer note talks about performance or bookings: %s", n)
	}
}

// TestScopedReadToolsMatchInventory 证明工具定义里带范围提示的，恰好是上面清单里的工具，防止新增按范围收窄的工具漏声明。
func TestScopedReadToolsMatchInventory(t *testing.T) {
	s := optest.OpenShop(t)
	var got []string
	for _, tool := range s.Registry.ReadTools(s.MustCaller(s.Owner)) {
		if strings.HasSuffix(tool.Description, ops.ScopeToolNote) {
			got = append(got, tool.Name)
		}
	}
	want := slices.Sorted(maps.Keys(scopedReads()))
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("tools with the scope hint = %v, want %v", got, want)
	}
}

// scopeExempt 是能设本人范围的权限下、有意不声明 ScopedBy 的 AI 读工具，每条写理由。
// 新增这类读工具要么声明 ScopedBy，要么在这里写理由，否则 TestEveryScopeNarrowedReadIsDeclaredOrExempt 红。
var scopeExempt = map[string]string{
	"get_customer":              "按 ID 查单个顾客，本人范围外按「不存在」处理，不返回被收窄的集合",
	"list_customer_cards":       "按顾客 ID 查，范围外的顾客按「不存在」处理",
	"list_card_points":          "按卡 ID 查，卡主在范围外按「不存在」处理",
	"list_card_counts":          "按卡 ID 查，卡主在范围外按「不存在」处理",
	"list_card_adjustments":     "按卡 ID 查，卡主在范围外按「不存在」处理",
	"list_card_ledger":          "按卡 ID 查，卡主在范围外按「不存在」处理",
	"list_card_upgrades":        "按卡 ID 查，卡主在范围外按「不存在」处理",
	"list_customer_debts":       "按顾客 ID 查，范围外的顾客按「不存在」处理",
	"list_customer_red_packets": "按顾客 ID 查，范围外的顾客按「不存在」处理",
	"list_service_history":      "按顾客 ID 查，范围外的顾客按「不存在」处理",
	"get_appointment":           "按预约 ID 查单条，范围外按「不存在」处理",
	"explain_commission":        "按提成 ID 查单笔，范围外按「不存在」处理",
}

// TestEveryScopeNarrowedReadIsDeclaredOrExempt 对账：所有 Read + AIDirect 操作，权限或 AlsoRequires 含能设本人范围的权限（取自 perm.Catalogue）的，
// 必须声明 ScopedBy 或写进 scopeExempt（带理由）；豁免表里不能留已声明的或已不存在的工具。
func TestEveryScopeNarrowedReadIsDeclaredOrExempt(t *testing.T) {
	s := optest.OpenShop(t)
	scoped := map[ops.Permission]bool{}
	for _, d := range perm.Catalogue {
		if d.Scoped {
			scoped[d.Name] = true
		}
	}
	listed := map[string]bool{}
	for _, info := range s.Registry.Operations() {
		listed[info.Name] = true
		if info.Kind != ops.Read || info.AI != ops.AIDirect {
			continue
		}
		narrowed := scoped[info.Permission]
		for _, p := range info.AlsoRequires {
			narrowed = narrowed || scoped[p]
		}
		reason, exempt := scopeExempt[info.Name]
		switch {
		case !narrowed && !scoped[info.ScopedBy] && (info.ScopedBy != "" || exempt):
			t.Errorf("%s is not behind a scoped permission but is declared or exempt", info.Name)
		case info.ScopedBy != "" && !scoped[info.ScopedBy]:
			t.Errorf("%s declares ScopedBy %s, which cannot be set to the caller's own scope", info.Name, info.ScopedBy)
		case narrowed && info.ScopedBy == "" && !exempt:
			t.Errorf("%s reads behind a scoped permission: declare ScopedBy or add it to scopeExempt with a reason", info.Name)
		case info.ScopedBy != "" && exempt:
			t.Errorf("%s is both declared and exempt", info.Name)
		case exempt && strings.TrimSpace(reason) == "":
			t.Errorf("%s is exempt without a reason", info.Name)
		}
	}
	for name := range scopeExempt {
		if !listed[name] {
			t.Errorf("scopeExempt lists %s, which is not a registered operation", name)
		}
	}
}

// TestScopeFieldsRejectBadResults 证明 withScope 的分支：结果不是对象、已有 scope 或 scope_note 时报错；空对象加字段后仍是合法 JSON。
func TestScopeFieldsRejectBadResults(t *testing.T) {
	s := optest.OpenShop(t)
	self := withScope(s.MustCaller(s.Owner), perm.PerformanceView, ops.ScopeSelf)
	probe := func(name string, result string) (json.RawMessage, error) {
		ops.Register(s.Registry, ops.Operation[in, json.RawMessage]{Name: name, Summary: "测试", Kind: ops.Read, Permission: ops.LoggedIn, ScopedBy: perm.PerformanceView, AI: ops.AIDirect,
			Handle: func(context.Context, ops.Env, *in) (*json.RawMessage, error) {
				raw := json.RawMessage(result)
				return &raw, nil
			}})
		return s.Registry.CallReadTool(context.Background(), self, name, []byte("{}"))
	}
	for name, result := range map[string]string{"scope_probe_array": `[1]`, "scope_probe_null": `null`, "scope_probe_scope": `{"scope":"x"}`, "scope_probe_note": `{"scope_note":"x"}`} {
		if _, err := probe(name, result); err == nil {
			t.Errorf("%s: result %s was accepted", name, result)
		}
	}
	out, err := probe("scope_probe_empty", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(out, &fields); err != nil || len(fields) != 2 || string(fields["scope"]) != `"self"` {
		t.Fatalf("empty object result = %s (%v)", out, err)
	}
}
