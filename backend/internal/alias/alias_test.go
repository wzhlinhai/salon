package alias_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/alias"
)

func TestNormalize(t *testing.T) {
	got, err := alias.Normalize([]string{" 张姐 ", "", "张姐", "ABC", "abc", "测试顾客甲"}, "测试顾客甲")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "|") != "张姐|ABC" {
		t.Errorf("got %q", got)
	}
	if _, err := alias.Normalize([]string{strings.Repeat("长", 21)}, ""); err == nil || !strings.Contains(err.Error(), "别名最多 20 个字") {
		t.Errorf("long alias: %v", err)
	}
	if got, err := alias.Normalize([]string{strings.Repeat("长", 20)}, ""); err != nil || len(got) != 1 {
		t.Errorf("20 runes should pass: %v %v", got, err)
	}
	if _, err := alias.Normalize([]string{"姐"}, ""); err == nil || !strings.Contains(err.Error(), "别名至少 2 个字") {
		t.Errorf("one-rune alias: %v", err)
	}
	if got, err := alias.Normalize([]string{"张姐"}, ""); err != nil || len(got) != 1 {
		t.Errorf("2 runes should pass: %v %v", got, err)
	}
	many := make([]string, 11)
	for i := range many {
		many[i] = strings.Repeat("甲", i+2)
	}
	if _, err := alias.Normalize(many, ""); err == nil || !strings.Contains(err.Error(), "一个对象最多 10 个别名") {
		t.Errorf("11 aliases: %v", err)
	}
}

func TestNormalizeTermAndItemFallbackTerms(t *testing.T) {
	if got := alias.NormalizeTerm(" 剪 发！ "); got != "剪发" {
		t.Fatalf("NormalizeTerm = %q, want 剪发", got)
	}
	if got := alias.NormalizeTerm("王・姐（老客）"); got != "王姐老客" {
		t.Fatalf("NormalizeTerm = %q", got)
	}
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"剪个发", "剪发"},
		{"剪个头发", "剪发"},
		{"做个护理", "护理"},
		{"来个洗剪吹", "洗剪吹"},
		{"洗剪吹一下", "洗剪吹"},
		{" 剪 发！", "剪发"},
		{"染个头发", "染发"},
	} {
		got := alias.ItemFallbackTerms(tc.raw)
		if !slices.Contains(got, tc.want) {
			t.Errorf("ItemFallbackTerms(%q) = %v, want %q", tc.raw, got, tc.want)
		}
	}
	// 单字回退词太泛，不应产生。
	for _, cand := range alias.ItemFallbackTerms("剪个") {
		if len([]rune(cand)) < alias.MinRunes {
			t.Errorf("short fallback %q from 剪个", cand)
		}
	}
}
