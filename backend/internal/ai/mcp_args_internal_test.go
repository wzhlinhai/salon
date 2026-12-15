package ai

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestArgumentStringsKeepsKeysOutOfTheValuesConcatenation(t *testing.T) {
	var value any
	decoder := json.NewDecoder(strings.NewReader(`{"first":"王","last":"小红","phone":13800000077}`))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	keys, values := argumentStrings(nil, nil, value)
	for _, key := range []string{"first", "last", "phone"} {
		if !slices.Contains(keys, key) {
			t.Fatalf("keys = %v, want %q", keys, key)
		}
	}
	if slices.Contains(values, "first") || slices.Contains(values, "last") || slices.Contains(values, "phone") {
		t.Fatalf("keys leaked into values: %v", values)
	}
	if got := strings.Join(values, ""); !strings.Contains(got, "王小红") || !strings.Contains(got, "13800000077") {
		t.Fatalf("joined values = %q, want the split name and numeric phone", got)
	}
}
