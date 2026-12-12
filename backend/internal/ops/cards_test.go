package ops_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// TestCardsAreAIReads 核对 ops/cards.go 登记了卡片的都是员工对话里 AI 能调的读操作（工单 #616）：
// 卡片由前端按同样的参数再调一次，写操作再调一次就是又办了一遍，所以只能是读；种类必须在 ops.CardKinds 里。
func TestCardsAreAIReads(t *testing.T) {
	s := optest.OpenShop(t)
	reads := map[string]bool{}
	for _, info := range s.Registry.Operations() {
		if info.Kind == ops.Read && info.AI == ops.AIDirect {
			reads[info.Name] = true
		}
	}
	declared := ops.DeclaredCards()
	if len(declared) == 0 {
		t.Fatal("no operation declares a card")
	}
	for _, name := range declared {
		if !reads[name] {
			t.Errorf("ops/cards.go declares %s, which is not a read the AI can call", name)
		}
		kind := ops.CardOf(name)
		found := false
		for _, k := range ops.CardKinds {
			found = found || k == kind
		}
		if !found {
			t.Errorf("%s declares unknown card kind %q", name, kind)
		}
	}
}

// TestCardKindEnumMatches 核对卡片 kind 字段的 OpenAPI 枚举就是 ops.CardKinds：新增种类时两处一起改。
func TestCardKindEnumMatches(t *testing.T) {
	field, ok := reflect.TypeFor[ai.ResultCard]().FieldByName("Kind")
	if want := strings.Join(ops.CardKinds, ","); !ok || field.Tag.Get("enum") != want {
		t.Errorf("ResultCard.Kind enum = %q, want %q", field.Tag.Get("enum"), want)
	}
}
