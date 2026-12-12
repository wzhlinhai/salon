package ops_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// TestEveryAIWriteDeclaresChanges 扫描全部 AI 能起草或直接办的写操作：每个都要在 ops/domains.go 登记改动的数据域，
// 否则 AI 改完数据页面不会刷新（工单 #616）；登记了的也必须是真实存在的写操作，数据域必须在 ops.Domains 里。
func TestEveryAIWriteDeclaresChanges(t *testing.T) {
	s := optest.OpenShop(t)
	writes := map[string]bool{}
	for _, info := range s.Registry.Operations() {
		if info.Kind != ops.Write || info.AI != ops.AIDraft {
			continue
		}
		writes[info.Name] = true
		if !ops.ChangesDeclared(info.Name) {
			t.Errorf("%s is an AI write without changes; add it to ops/domains.go", info.Name)
		}
	}
	for _, name := range ops.DeclaredChanges() {
		if !writes[name] {
			t.Errorf("ops/domains.go declares %s, which is not an AI write", name)
		}
		domains := ops.ChangesOf(name)
		if len(domains) == 0 {
			t.Errorf("%s declares no domain", name)
		}
		for _, d := range domains {
			if !slices.Contains(ops.Domains, d) {
				t.Errorf("%s declares unknown domain %q", name, d)
			}
		}
	}
}

// TestChangesEnumMatchesDomains 核对草稿和直接执行记录上 changes 字段的 OpenAPI 枚举就是 ops.Domains：新增数据域时两处一起改。
func TestChangesEnumMatchesDomains(t *testing.T) {
	want := strings.Join(ops.Domains, ",")
	for _, typ := range []reflect.Type{reflect.TypeFor[drafts.Draft](), reflect.TypeFor[aidirect.ActionView]()} {
		field, ok := typ.FieldByName("Changes")
		if !ok || field.Tag.Get("enum") != want {
			t.Errorf("%s.Changes enum = %q, want %q", typ.Name(), field.Tag.Get("enum"), want)
		}
	}
}
