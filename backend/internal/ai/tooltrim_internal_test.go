package ai

import (
	"strings"
	"testing"
	"testing/fstest"
)

func markedSkill(t *testing.T, name, body string) Skill {
	t.Helper()
	skill, err := parseSkill(name+".md", skillFile("name: "+name+"\ntitle: 演示\nsummary: 一句话用途\nruns: chat", body))
	if err != nil {
		t.Fatal(err)
	}
	return skill
}

func mustPanic(t *testing.T, wantPart string, f func()) {
	t.Helper()
	defer func() {
		got := recover()
		if got == nil {
			t.Fatalf("want a panic mentioning %q, got none", wantPart)
		}
		if msg, _ := got.(string); !strings.Contains(msg, wantPart) {
			t.Fatalf("panic = %v, want it to mention %q", got, wantPart)
		}
	}()
	f()
}

// 规则标记只给程序看：正文（load_skill 给模型的）里只剩原文，原文进 Rules。
func TestRuleMarksAreStrippedFromTheBodyAndCollected(t *testing.T) {
	skill := markedSkill(t, "demo", "开单：{{demo.first: 先查顾客，重名先问}}。再 {{demo.second: 用 `a` 试算（designated: true）}} 开单。")
	if want := "开单：先查顾客，重名先问。再 用 `a` 试算（designated: true） 开单。"; skill.Body != want {
		t.Fatalf("body = %q, want %q", skill.Body, want)
	}
	if skill.Rules["demo.first"] != "先查顾客，重名先问" || skill.Rules["demo.second"] != "用 `a` 试算（designated: true）" || len(skill.Rules) != 2 {
		t.Fatalf("rules = %v", skill.Rules)
	}
	if plain := markedSkill(t, "plain", "没有标记的正文"); plain.Body != "没有标记的正文" || len(plain.Rules) != 0 {
		t.Fatalf("unmarked skill = %+v", plain)
	}
}

// 只认剩下的 {{ 算标记没写对：正文里的嵌套 JSON 示例能正常加载；原文去掉首尾空白。
func TestNestedJSONInBodyLoadsAndRuleTextIsTrimmed(t *testing.T) {
	skill := markedSkill(t, "demo", `示例 {"a":{"b":1}} 结束；{{k.a:  先问  }}`)
	if skill.Body != `示例 {"a":{"b":1}} 结束； 先问  ` || skill.Rules["k.a"] != "先问" {
		t.Fatalf("skill = %+v", skill)
	}
}

func TestRuleMarksMustBeWellFormedAndUnique(t *testing.T) {
	for name, body := range map[string]string{
		"同一份技能里键重复": "{{k.a: 一}}，{{k.a: 二}}",
		"没写完的标记":    "{{k.a: 一",
		"键写错":       "{{K.A: 一}}",
		"原文跨行":      "{{k.a: 一\n二}}",
		"原文以句号结尾":   "{{k.a: 一。}}",
		"原文以分号结尾":   "{{k.a: 一；}}",
		"原文只有空白":    "{{k.a:  }}",
	} {
		if _, err := parseSkill("demo.md", skillFile(goodHeader, body)); err == nil {
			t.Errorf("%s: parseSkill accepted %q", name, body)
		}
	}
	file := func(name, body string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte(skillFile("name: "+name+"\ntitle: 演示\nsummary: s\nruns: chat", body))}
	}
	_, err := loadSkills(fstest.MapFS{"skills/a.md": file("a", "{{k.a: 一}}"), "skills/b.md": file("b", "{{k.a: 二}}")})
	if err == nil || !strings.Contains(err.Error(), "k.a") {
		t.Fatalf("a key marked in two skills must fail, err = %v", err)
	}
}

// 工具说明的要点就是技能文件里那几段原文：改技能文件里的规则，工具说明自动跟着变（同一份原文）。
func TestDraftToolHintsAreBuiltFromTheSkillRules(t *testing.T) {
	list := []defaultDraftTool{{"t1", []string{"demo.first", "demo.second"}}, {"t2", nil}, {"t3", []string{"demo.second"}}}
	build := func(first string) map[string]string {
		return mustDraftHints(list, []Skill{markedSkill(t, "demo", "{{demo.first: "+first+"}}。{{demo.second: 第二条}}。")})
	}
	before, after := build("先问员工"), build("员工说了就不要再问")
	if before["t1"] != "先问员工；第二条。" || before["t3"] != "第二条。" {
		t.Fatalf("hints = %v", before)
	}
	if _, ok := before["t2"]; ok {
		t.Fatalf("a tool without rules must have no hint: %v", before)
	}
	if after["t1"] != "员工说了就不要再问；第二条。" || after["t3"] != before["t3"] {
		t.Fatalf("changing the rule in the skill file must change the hint: %v", after)
	}
}

func TestDraftToolHintKeyMissingFromSkillsPanics(t *testing.T) {
	skills := []Skill{markedSkill(t, "demo", "{{demo.first: 一}}")}
	mustPanic(t, "demo.gone", func() {
		mustDraftHints([]defaultDraftTool{{"t1", []string{"demo.first", "demo.gone"}}}, skills)
	})
}

// 技能文件里标了规则却没人用，说明工具说明那边的键丢了或标记成了摆设。
func TestSkillRuleNoToolUsesPanics(t *testing.T) {
	skills := []Skill{markedSkill(t, "demo", "{{demo.first: 一}}{{demo.orphan: 二}}")}
	mustPanic(t, "demo.orphan", func() {
		mustDraftHints([]defaultDraftTool{{"t1", []string{"demo.first"}}}, skills)
	})
}

// 真实的技能文件和表：每条规则的原文都出现在 load_skill 给出的正文里，也出现在对应工具的要点里。
func TestEmbeddedDraftToolHintsAreVerbatimSkillText(t *testing.T) {
	var bodies strings.Builder
	rules := map[string]string{}
	for _, skill := range Skills() {
		bodies.WriteString(skill.Body + "\n")
		for key, text := range skill.Rules {
			rules[key] = text
		}
	}
	hinted := 0
	for _, d := range defaultDraftToolList {
		hint := defaultDraftHints[d.Name]
		if len(d.Rules) == 0 {
			if hint != "" {
				t.Errorf("%s: no rules but hint %q", d.Name, hint)
			}
			continue
		}
		hinted++
		for _, key := range d.Rules {
			text := rules[key]
			if text == "" || !strings.Contains(bodies.String(), text) || !strings.Contains(hint, text) {
				t.Errorf("%s: rule %s (%q) must be in a skill body and in the hint %q", d.Name, key, text, hint)
			}
		}
	}
	if hinted < 5 {
		t.Fatalf("only %d tools carry a hint", hinted)
	}
}
