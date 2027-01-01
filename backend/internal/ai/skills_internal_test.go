package ai

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"unicode/utf8"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func skillFile(header, body string) string { return header + "\n---\n" + body }

const goodHeader = "name: demo\ntitle: 演示\nsummary: 一句话用途\nruns: chat store"

func TestParseSkillHeader(t *testing.T) {
	skill, err := parseSkill("demo.md", skillFile(goodHeader, "\n正文一\n"))
	if err != nil {
		t.Fatal(err)
	}
	if skill.Name != "demo" || skill.Summary != "一句话用途" || skill.Body != "正文一" || !slices.Equal(skill.Runs, []string{RunKindChat, RunKindStore}) {
		t.Fatalf("skill = %+v", skill)
	}
}

func TestParseSkillRejectsBadHeaders(t *testing.T) {
	for name, text := range map[string]string{
		"no separator":     goodHeader + "\n正文",
		"unknown key":      skillFile(goodHeader+"\nextra: x", "正文"),
		"duplicate key":    skillFile(goodHeader+"\nsummary: 又一个", "正文"),
		"missing colon":    skillFile("name: demo\ntitle: 演示\nsummary s\nruns: chat", "正文"),
		"name mismatch":    skillFile("name: other\ntitle: 演示\nsummary: s\nruns: chat", "正文"),
		"name not snake":   skillFile("name: Demo\ntitle: 演示\nsummary: s\nruns: chat", "正文"),
		"missing title":    skillFile("name: demo\nsummary: s\nruns: chat", "正文"),
		"empty summary":    skillFile("name: demo\ntitle: 演示\nsummary: \nruns: chat", "正文"),
		"missing runs":     skillFile("name: demo\ntitle: 演示\nsummary: s", "正文"),
		"unknown run":      skillFile("name: demo\ntitle: 演示\nsummary: s\nruns: chat digest", "正文"),
		"empty body":       skillFile(goodHeader, " \n"),
		"empty runs value": skillFile("name: demo\ntitle: 演示\nsummary: s\nruns: ", "正文"),
	} {
		if _, err := parseSkill("demo.md", text); err == nil {
			t.Fatalf("%s: parsed without error", name)
		}
	}
}

func TestLoadSkillsSortsByNameAndFailsOnBadFile(t *testing.T) {
	good := func(name string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte(skillFile("name: "+name+"\ntitle: 演示\nsummary: s\nruns: chat", "正文"))}
	}
	list, err := loadSkills(fstest.MapFS{"skills/b_two.md": good("b_two"), "skills/a_one.md": good("a_one")})
	if err != nil || len(list) != 2 || list[0].Name != "a_one" || list[1].Name != "b_two" {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	if _, err := loadSkills(fstest.MapFS{"skills/a_one.md": {Data: []byte("没有头部")}}); err == nil {
		t.Fatal("a file without a header must fail to load")
	}
}

var wantSkillRuns = map[string][]string{
	"order_checkout":    {RunKindChat},
	"groupbuy":          {RunKindChat, RunKindStaff},
	"aftersale":         {RunKindChat},
	"payroll_explain":   {RunKindChat, RunKindStaff},
	"revisit":           {RunKindChat, RunKindStore},
	"daily_close":       {RunKindChat},
	"revenue_diagnosis": {RunKindChat},
	"schedule":          {RunKindChat},
}

func TestEmbeddedSkills(t *testing.T) {
	if len(Skills()) != len(wantSkillRuns) {
		t.Fatalf("skills = %d, want %d", len(Skills()), len(wantSkillRuns))
	}
	for _, skill := range Skills() {
		want, ok := wantSkillRuns[skill.Name]
		if !ok || !slices.Equal(skill.Runs, want) {
			t.Fatalf("skill %s runs = %v, want %v", skill.Name, skill.Runs, want)
		}
	}
}

func TestSkillBodyLengthCap(t *testing.T) {
	for _, skill := range Skills() {
		if n := utf8.RuneCountInString(skill.Body); n > MaxSkillRunes {
			t.Fatalf("skill %s body has %d characters, cap is %d", skill.Name, n, MaxSkillRunes)
		}
	}
}

func TestSkillBodiesCarryNoPersonalData(t *testing.T) {
	phone := regexp.MustCompile(`1[3-9]\d{9}`)
	for _, skill := range Skills() {
		if phone.MatchString(skill.Body) || strings.Contains(skill.Body, "王姐") || strings.Contains(skill.Body, "张先生") {
			t.Fatalf("skill %s body has a phone number or a customer name", skill.Name)
		}
	}
}

func TestSkillCatalogListsOnlyThisRunsSkills(t *testing.T) {
	for run, names := range map[string][]string{
		RunKindChat:  {"aftersale", "daily_close", "groupbuy", "order_checkout", "payroll_explain", "revenue_diagnosis", "revisit", "schedule"},
		RunKindStore: {"revisit"},
		RunKindStaff: {"groupbuy", "payroll_explain"},
	} {
		catalog := SkillCatalog(run)
		if !strings.HasPrefix(catalog, "技能目录：需要某类业务的做法时，先用 load_skill 读对应的技能，再按它做。\n") {
			t.Fatalf("%s catalog = %q", run, catalog)
		}
		var listed []string
		for _, line := range strings.Split(strings.TrimSuffix(catalog, "\n"), "\n")[1:] {
			name, summary, ok := strings.Cut(strings.TrimPrefix(line, "- "), "：")
			if !ok || summary == "" || !strings.HasPrefix(line, "- ") {
				t.Fatalf("%s catalog line %q", run, line)
			}
			listed = append(listed, name)
		}
		if !slices.Equal(listed, names) {
			t.Fatalf("%s catalog lists %v, want %v", run, listed, names)
		}
	}
	if SkillCatalog(RunKindDigest) != "" {
		t.Fatalf("digest catalog = %q, want none", SkillCatalog(RunKindDigest))
	}
	if block := SkillCatalogBlock(RunKindDigest); block.Text != "" || block.Template != "" {
		t.Fatalf("digest catalog block = %+v, want empty", block)
	}
	if block := SkillCatalogBlock(RunKindChat); block.Layer != LayerFixed || block.Text != SkillCatalog(RunKindChat) || block.Template != block.Text {
		t.Fatalf("chat catalog block = %+v", block)
	}
}

func TestLoadSkillReturnsBody(t *testing.T) {
	raw, err := loadSkill(RunKindChat, `{"name":"groupbuy"}`)
	if err != nil {
		t.Fatal(err)
	}
	var want string
	for _, skill := range Skills() {
		if skill.Name == "groupbuy" {
			want = skill.Body
		}
	}
	if string(raw) != want || want == "" {
		t.Fatalf("load_skill = %q", raw)
	}
}

func TestLoadSkillRejectsUnknownAndInapplicableNames(t *testing.T) {
	for _, c := range []struct{ run, name, available string }{
		{RunKindChat, "no_such_skill", "aftersale、daily_close、groupbuy、order_checkout、payroll_explain、revenue_diagnosis、revisit、schedule"},
		{RunKindStore, "order_checkout", "revisit"},
		{RunKindStaff, "revisit", "groupbuy、payroll_explain"},
	} {
		_, err := loadSkill(c.run, `{"name":"`+c.name+`"}`)
		var rule *ops.RuleError
		if !errors.As(err, &rule) || err.Error() != "没有名为 "+c.name+" 的技能；可用的技能："+c.available {
			t.Fatalf("%s %s: err = %v", c.run, c.name, err)
		}
	}
}

func TestLoadSkillRejectsBadArguments(t *testing.T) {
	for _, arguments := range []string{`{}`, `{"name":""}`, `{"name":1}`, `不是 JSON`} {
		_, err := loadSkill(RunKindChat, arguments)
		var rule *ops.RuleError
		if !errors.As(err, &rule) || err.Error() != "参数应为 name（技能名，见提示里的技能目录）" {
			t.Fatalf("%s: err = %v", arguments, err)
		}
	}
}

func TestLoadSkillToolSchemaRequiresName(t *testing.T) {
	raw, err := json.Marshal(LoadSkillTool.Parameters)
	if err != nil || !strings.Contains(string(raw), `"required":["name"]`) || LoadSkillTool.Name != LoadSkillName {
		t.Fatalf("tool = %+v, %s", LoadSkillTool, raw)
	}
}

// 固定说明瘦身：开单的查询流程和团购开单的口径只在技能正文里，不在员工对话的固定说明里。
func TestMovedLinesLiveInSkillBodies(t *testing.T) {
	for _, moved := range []string{"开单前先用", "团购开单只针对", "list_redemptions", "search_customers"} {
		if strings.Contains(promptFixed, moved) {
			t.Fatalf("promptFixed still has %q", moved)
		}
	}
	body := map[string]string{}
	for _, skill := range Skills() {
		body[skill.Name] = skill.Body
	}
	// 工单 #615 起开单用填槽位的 fill_order：顾客、项目、员工由后端查，技能里不再教先查。
	for _, want := range []string{"`fill_order`", "`quote_item_price`", "`list_customer_cards`", "在卡片上点选"} {
		if !strings.Contains(body["order_checkout"], want) {
			t.Fatalf("order_checkout lacks %q", want)
		}
	}
	for _, want := range []string{"`list_redemptions`", "unlinked_only=true", "已核销、未关联", "AI 不能验券、核销"} {
		if !strings.Contains(body["groupbuy"], want) {
			t.Fatalf("groupbuy lacks %q", want)
		}
	}
}

// 技能目录是员工对话提示模板的一部分（指纹按模板算，见 TestPromptTemplateAndFingerprintFollowCatalog）：紧跟固定说明、在每天变的内容之前。
func TestPromptTemplateCarriesTheCatalog(t *testing.T) {
	template := PromptTemplate()
	at := strings.Index(template, SkillCatalog(RunKindChat))
	if at != len(promptFixed) || !strings.HasPrefix(template[at+len(SkillCatalog(RunKindChat)):], "今天是") {
		t.Fatalf("catalog sits at %d in %q, want right after the fixed text and before the daily part", at, template)
	}
}
