package cards_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestRefundPreviewQueryCount(t *testing.T) {
	s := open(t)
	a, b, c := s.item("剪"), s.item("烫"), s.item("染")
	one := s.call("create_card_type", countType("一项", "package", countItem(a)), 200)
	many := s.call("create_card_type", countType("三项", "package", countItem(a), countItem(b), countItem(c)), 200)
	openCard := func(ct map[string]any) map[string]any {
		in := s.opening()
		in["card_type_id"] = ct["id"]
		return s.call("open_card", in, 200)
	}
	c1, c2 := openCard(one), openCard(many)
	s.AssertQueryCountEqual(t, "preview_card_refund",
		map[string]any{"card_id": c1["id"]}, map[string]any{"card_id": c2["id"]},
		func(round int, r optest.Result) {
			if len(r.Body["items"].([]any)) != []int{1, 3}[round] {
				t.Fatal(r)
			}
		})
}
