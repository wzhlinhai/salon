package storeai

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

// assertSharedPrefix 断言同一类运行、不同员工和不同营业日的两条系统提示，公共前缀覆盖全部固定说明；
// 营业日、姓名、角色等变化的内容都在固定说明之后（前缀缓存靠这一点命中）。
func assertSharedPrefix(t *testing.T, fixed string, a, b string, variable ...string) {
	t.Helper()
	common := 0
	for common < len(a) && common < len(b) && a[common] == b[common] {
		common++
	}
	if common < len(fixed) {
		t.Fatalf("common prefix %d bytes < fixed %d bytes:\n%s\n---\n%s", common, len(fixed), a, b)
	}
	for _, prompt := range []string{a, b} {
		if !strings.HasPrefix(prompt, fixed) {
			t.Fatalf("prompt does not start with the fixed instructions: %s", prompt)
		}
	}
	for _, text := range variable {
		for _, prompt := range []string{a, b} {
			if at := strings.Index(prompt, text); at >= 0 && at < len(fixed) {
				t.Fatalf("variable text %q appears at %d, inside the fixed instructions", text, at)
			}
		}
	}
}

func TestDigestPromptSharesFixedPrefix(t *testing.T) {
	daily := &DigestContent{Key: DigestDaily, Tier: "daily"}
	weekly := &DigestContent{Key: DigestWeekly, Tier: "weekly", Closing: &ClosingBriefFacts{}}
	a := digestSystemPrompt(daily, "王小明")
	b := digestSystemPrompt(weekly, "李助理")
	assertSharedPrefix(t, digestFixedPrompt, a, b, "王小明", "李助理", "今天", "本周", "日结")
}

func TestCallKeyIgnoresKeyOrderAndSpacing(t *testing.T) {
	a := callKey(ai.ToolCall{Name: "get", Arguments: `{"b":1,"a":"x"}`})
	b := callKey(ai.ToolCall{Name: "get", Arguments: ` { "a" : "x", "b": 1 } `})
	if a != b {
		t.Fatalf("keys differ: %q vs %q", a, b)
	}
	if a == callKey(ai.ToolCall{Name: "get", Arguments: `{"a":"x","b":2}`}) || a == callKey(ai.ToolCall{Name: "other", Arguments: `{"b":1,"a":"x"}`}) {
		t.Fatal("different calls share a key")
	}
}

func TestTotalTokensSkipsUnknownAndCached(t *testing.T) {
	in, out, cached := int64(100), int64(30), int64(5000000)
	var sum ai.UsageSum
	sum.Add(&ai.Usage{InputTokens: &in, OutputTokens: &out})
	sum.Add(&ai.Usage{CachedInputTokens: &cached})
	sum.Add(nil)
	if got := totalTokens(sum); got != 130 {
		t.Fatalf("total = %d, want 130", got)
	}
}
