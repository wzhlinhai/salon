package ops_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// TestResultCardsAreAIReads 核对 ops/result_cards.go 登记了卡片的都是员工对话里 AI 能调的读操作（工单 #616）：
// 卡片由前端按同样的参数再调一次，写操作再调一次就是又办了一遍，所以只能是读；种类必须在 ops.ResultCardKinds 里。
func TestResultCardsAreAIReads(t *testing.T) {
	s := optest.OpenShop(t)
	reads := map[string]bool{}
	for _, info := range s.Registry.Operations() {
		if info.Kind == ops.Read && info.AI == ops.AIDirect {
			reads[info.Name] = true
		}
	}
	declared := ops.DeclaredResultCards()
	if len(declared) == 0 {
		t.Fatal("no operation declares a card")
	}
	for _, name := range declared {
		if !reads[name] {
			t.Errorf("ops/result_cards.go declares %s, which is not a read the AI can call", name)
		}
		kind := ops.ResultCardOf(name)
		found := false
		for _, k := range ops.ResultCardKinds {
			found = found || k == kind
		}
		if !found {
			t.Errorf("%s declares unknown card kind %q", name, kind)
		}
	}
}

// TestResultCardKindEnumMatches 核对卡片 kind 字段的 OpenAPI 枚举就是 ops.ResultCardKinds：新增种类时两处一起改。
func TestResultCardKindEnumMatches(t *testing.T) {
	field, ok := reflect.TypeFor[ai.ResultCard]().FieldByName("Kind")
	if want := strings.Join(ops.ResultCardKinds, ","); !ok || field.Tag.Get("enum") != want {
		t.Errorf("ResultCard.Kind enum = %q, want %q", field.Tag.Get("enum"), want)
	}
}
