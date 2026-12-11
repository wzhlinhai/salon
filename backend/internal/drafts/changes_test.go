package drafts_test

import (
	"reflect"
	"testing"
)

func changesOf(t *testing.T, d map[string]any) []string {
	t.Helper()
	raw, ok := d["changes"].([]any)
	if !ok {
		t.Fatalf("no changes in %v", d)
	}
	out := make([]string, len(raw))
	for i, v := range raw {
		out[i] = v.(string)
	}
	return out
}

// 草稿视图带上它改动的数据域（#616）：页面确认之后按它重新取数。一组草稿取各步的并集，按数据域的固定顺序排。
func TestDraftViewCarriesChanges(t *testing.T) {
	s := newComposeShop(t)
	single := s.InsertDraft(t, s.Owner, "open_order", s.open()["params"])
	if got := changesOf(t, single); !reflect.DeepEqual(got, []string{"orders"}) {
		t.Fatalf("open_order changes = %v", got)
	}
	group := s.draft(t, s.Owner, customerStep("新顾客"), s.open(), s.checkout("$2.id", "100.00"))
	// 结账推进当天的轮牌，轮牌页也要重新取。
	if got := changesOf(t, group); !reflect.DeepEqual(got, []string{"orders", "customers", "cards", "rotation"}) {
		t.Fatalf("compose changes = %v", got)
	}
	done := call(t, s.Shop, s.Owner, "confirm_draft", confirmArgs(group)).Body
	if got := changesOf(t, done); !reflect.DeepEqual(got, []string{"orders", "customers", "cards", "rotation"}) {
		t.Fatalf("confirmed compose changes = %v", got)
	}
}
