package storeai

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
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

// defaultRules 返回新开门店在 day 生效的设置（全是系统默认值）。
func defaultRules(t *testing.T, day time.Time) settings.Rules {
	t.Helper()
	shop := openInternalShop(t)
	var rules settings.Rules
	err := db.InTenant(context.Background(), shop.pool, shop.res.TenantID, func(q *dbgen.Queries) (err error) {
		rules, err = settings.Effective(context.Background(), q, shop.res.StoreID, day)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

// 门店运行、员工运行：换一天、换一个人、换一份记忆，提示的公共前缀覆盖固定说明，变化的文字都在它之后。
func TestRunPromptsShareFixedPrefixAcrossDayPersonAndMemory(t *testing.T) {
	cases := []struct {
		name     string
		storeRun bool
		fixed    string
		variable []string
	}{
		{"store run", true, storeRunFixedPrompt + ai.SkillCatalog(ai.RunKindStore), []string{"2026-11-27", "2026-12-03", "记忆甲", "记忆乙"}},
		{"employee run", false, employeeRunFixedPrompt + ai.SkillCatalog(ai.RunKindStaff), []string{"2026-11-27", "2026-12-03", "记忆甲", "记忆乙", "王小明", "李助理", "发型师"}},
	}
	rules := defaultRules(t, time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC))
	for _, c := range cases {
		a := (&runContext{storeRun: c.storeRun, rules: rules, businessDay: time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC), memory: AlwaysMemory{Instructions: "记忆甲"},
			caller: ops.Caller{Name: "王小明", Roles: []string{"发型师"}}}).systemPrompt()
		b := (&runContext{storeRun: c.storeRun, rules: rules, businessDay: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), memory: AlwaysMemory{Instructions: "记忆乙"},
			caller: ops.Caller{Name: "李助理", Roles: []string{"助理"}}}).systemPrompt()
		t.Run(c.name, func(t *testing.T) { assertSharedPrefix(t, c.fixed, a, b, c.variable...) })
	}
}

// 拼法：固定说明 + 技能目录 + 每天变的 + 记忆 + 每人不同的。三类后台运行的提示都要和它逐字节相同。
func TestRunPromptsMatchLegacyConcatenation(t *testing.T) {
	day := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	memory := AlwaysMemory{Instructions: "说明", Index: "目录", Reported: "已报"}
	daily := "今天营业日：2026-11-27\n门店设置：团购券核销后 30 分钟查关联；交办后 30 分钟再提醒、再过同样时间改交；离时限不到 15 分钟直接交店长；回访清单每位员工每天最多 3 位。\n"
	mem := "instructions.md:\n说明\n\nindex.md:\n目录\n\nreported.md:\n已报"
	rules := defaultRules(t, day)
	caller := ops.Caller{Name: " 王小明 ", Roles: []string{"发型师", "助理"}}

	store := (&runContext{storeRun: true, rules: rules, businessDay: day, memory: memory, caller: caller}).systemPrompt()
	if want := storeRunFixedPrompt + ai.SkillCatalog(ai.RunKindStore) + daily + mem; store != want {
		t.Fatalf("store run prompt = %q\nwant = %q", store, want)
	}
	employee := (&runContext{rules: rules, businessDay: day, memory: memory, caller: caller}).systemPrompt()
	if want := employeeRunFixedPrompt + ai.SkillCatalog(ai.RunKindStaff) + daily + mem + "\n\n本次员工：王小明；角色：发型师、助理。"; employee != want {
		t.Fatalf("employee run prompt = %q\nwant = %q", employee, want)
	}
	for _, c := range []struct {
		content *DigestContent
		scope   string
	}{
		{&DigestContent{Key: DigestDaily, Tier: "daily"}, "本次汇总：今天收到的通知；这里没有日结事实，不要提日结，只用给出的通知事实。"},
		{&DigestContent{Key: DigestWeekly, Tier: "weekly", Closing: &ClosingBriefFacts{}}, "本次汇总：本周收到的通知和昨日日结合并成一条，只用给出的通知和日结事实。"},
	} {
		if want := digestFixedPrompt + c.scope + "\n本次员工：小李。"; digestSystemPrompt(c.content, "小李") != want {
			t.Fatalf("digest prompt = %q\nwant = %q", digestSystemPrompt(c.content, "小李"), want)
		}
	}
}
