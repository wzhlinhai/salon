package filler

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

// 覆盖嵌套引用及性别值，数组里只改给出的下标。
func TestCardPaths(t *testing.T) {
	for _, tc := range []struct {
		op, raw string
		paths   []string
	}{
		{slotfill.OpFillOrder, `{"items":[{"item":{},"staff":[{"who":{}},{"who":{}}]}],"checkout":{"payments":[{"card":{},"count_item":{},"red_packet":{}}]}}`, []string{"gender", "items[0].item", "items[0].staff[1].who", "checkout.payments[0].card", "checkout.payments[0].count_item", "checkout.payments[0].red_packet"}},
		{slotfill.OpFillAppointment, `{"items":[{},{}],"staff":{},"appointment":{}}`, []string{"items[1]", "staff", "appointment"}},
		{slotfill.OpFillCheckout, `{"payments":[{"card":{},"count_item":{},"red_packet":{}}]}`, []string{"payments[0].card", "payments[0].count_item", "payments[0].red_packet"}},
		{slotfill.OpFillOrderEdit, `{"item":{},"staff":[{"who":{}}]}`, []string{"item", "staff[0].who"}},
		{slotfill.OpFillCard, `{"card_type":{},"sales_staff":[{}]}`, []string{"card_type", "sales_staff[0]"}},
		{slotfill.OpFillGroupbuyOrder, `{"deal":{},"redemption":{},"staff":[{"who":{}}],"extra_items":[{"item":{},"staff":[{"who":{}}]}]}`, []string{"gender", "deal", "redemption", "staff[0].who", "extra_items[0].item", "extra_items[0].staff[0].who"}},
		{slotfill.OpFillRotation, `{"staff":{},"queue":{}}`, []string{"staff", "queue"}},
		{slotfill.OpFillBlock, `{"block":{}}`, []string{"block"}},
	} {
		t.Run(tc.op, func(t *testing.T) {
			card := slotfill.StoredFillCard{FillCard: slotfill.FillCard{Op: tc.op}, Payload: json.RawMessage(tc.raw)}
			picks := map[string]string{}
			for _, path := range tc.paths {
				id := uuid.NewString()
				if path == "gender" {
					id = "female"
				}
				picks[path] = id
				card.Fields = append(card.Fields, slotfill.FillField{Path: path, Candidates: []slotfill.FillCandidate{{ID: id}}})
			}
			if !card.ApplySelections(picks) {
				t.Fatal(picks)
			}
			var payload map[string]any
			if err := json.Unmarshal(card.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			for path, id := range picks {
				var value any = payload
				for _, segment := range strings.Split(path, ".") {
					key, index, hasIndex := strings.Cut(segment, "[")
					value = value.(map[string]any)[key]
					if hasIndex {
						n, err := strconv.Atoi(strings.TrimSuffix(index, "]"))
						if err != nil {
							t.Fatal(err)
						}
						value = value.([]any)[n]
					}
				}
				if path != "gender" {
					value = value.(map[string]any)["id"]
				}
				if value != id {
					t.Fatal(path, value, id)
				}
			}
		})
	}
}
