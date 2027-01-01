package ai

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// LoadSkillName 是读取技能正文的工具名；它由 Loop 自己执行，工具列表里放在 LoopTools 之前。
const LoadSkillName = "load_skill"

// MaxSkillRunes 是一份技能正文的字数上限：技能是按需读进上下文的，写长了每次读都占窗口。
const MaxSkillRunes = 1500

//go:embed skills/*.md
var skillFiles embed.FS

// Skill 是一份按需加载的业务做法：提示里只放它的名字和一句话用途，AI 用 load_skill 读正文。
type Skill struct {
	// Name 是 load_skill 的参数，英文小写加下划线。
	Name string
	// Title 是给员工看的中文名，在输入框「＋」里选技能时显示；不进提示。
	Title string
	// Summary 是一句话用途，进提示里的技能目录。
	Summary string
	// Runs 是适用的运行：RunKindChat（员工对话）、RunKindStaff（员工运行）、RunKindStore（门店运行）。
	Runs []string
	// Body 是正文，已去掉规则标记（只剩标记里的原文）。
	Body string
	// Rules 是正文里用 {{键: 原文}} 标出的规则：键 → 原文（和 Body 里那段字逐字相同）。工具说明的用法要点按键取这里的原文（tooltrim.go），
	// 规则文字只放在技能文件里一处（#609）。
	Rules map[string]string
}

// LoadSkillTool 是员工对话、员工运行和门店运行的工具列表里固定带的 load_skill（汇总运行不带），放在 LoopTools 之前；
// 由 Loop 按本次运行的类型（Loop.Meta.RunKind）执行，描述不随运行变，免得前缀缓存失效。
var LoadSkillTool = ops.Tool{
	Name:        LoadSkillName,
	Description: "读一份业务技能的正文：name 是提示里技能目录列出的名字。需要某类业务的做法时先读它，再按它做。",
	Parameters: map[string]any{
		"type":       "object",
		"properties": map[string]any{"name": map[string]any{"type": "string"}},
		"required":   []string{"name"},
	},
}

// ruleMarkPattern 是技能正文里的规则标记：{{键: 原文}}，写在一行之内。键是小写字母、数字、下划线和点；原文里不能有花括号。
var ruleMarkPattern = regexp.MustCompile(`\{\{([a-z][a-z0-9_.]*): ([^{}\n]+)\}\}`)

var skillNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// skillRuns 是技能头部 runs 允许的取值。
var skillRuns = []string{RunKindChat, RunKindStaff, RunKindStore}

// skills 是嵌入程序的全部技能，按名字排序；头部写错在程序启动时就 panic。
var skills = mustLoadSkills(skillFiles)

// Skills 返回全部技能，按名字排序。
func Skills() []Skill {
	return slices.Clone(skills)
}

// HasBuiltinSkill 报告给定名字是否已被系统内置技能占用。
func HasBuiltinSkill(name string) bool {
	for _, skill := range skills {
		if skill.Name == name {
			return true
		}
	}
	return false
}

// SkillsFor 返回适用于某类运行的技能，按名字排序；汇总等没有技能的运行返回空。
func SkillsFor(run string) []Skill {
	var out []Skill
	for _, skill := range skills {
		if slices.Contains(skill.Runs, run) {
			out = append(out, skill)
		}
	}
	return out
}

// SkillCatalog 返回某类运行系统提示里的技能目录：一句话说明怎么用，再逐行列出本类运行适用的技能；没有适用的技能时为空。
func SkillCatalog(run string) string {
	list := SkillsFor(run)
	if len(list) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("技能目录：需要某类业务的做法时，先用 " + LoadSkillName + " 读对应的技能，再按它做。\n")
	for _, skill := range list {
		out.WriteString("- " + skill.Name + "：" + skill.Summary + "\n")
	}
	return out.String()
}

// SkillCatalogBlock 返回某类运行系统提示里的技能目录区块，放在该运行固定说明之后、每天变的区块之前。
func SkillCatalogBlock(run string) PromptBlock {
	return FixedBlock("skills", SkillCatalog(run))
}

// StoreSkillCatalog 返回某类运行下已由老板批准生效的门店流程目录；没有适用技能时为空。
// 与系统内置技能重名的条目会被跳过，绝不覆盖内置规则。
func StoreSkillCatalog(run string, extra []Skill) string {
	var filtered []Skill
	for _, skill := range extra {
		if HasBuiltinSkill(skill.Name) || !slices.Contains(skill.Runs, run) {
			continue
		}
		filtered = append(filtered, skill)
	}
	if len(filtered) == 0 {
		return ""
	}
	slices.SortFunc(filtered, func(a, b Skill) int { return strings.Compare(a.Name, b.Name) })
	var out strings.Builder
	out.WriteString("门店流程目录（已由老板批准生效；需要对应门店流程时，先用 " + LoadSkillName + " 读正文再执行）：\n")
	for _, skill := range filtered {
		summary := strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(skill.Summary))
		out.WriteString("- " + skill.Name + "：" + summary + "\n")
	}
	return out.String()
}

// SkillArgument 取一次 load_skill 调用的技能名；参数不合法或没给名字时返回空。技能使用统计按它数加载次数。
func SkillArgument(arguments string) string {
	var in struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(arguments), &in); err != nil {
		return ""
	}
	return in.Name
}

// loadSkill 返回 load_skill 的结果：本类运行适用的技能的正文；名字不对或不适用时是规则错误，并列出可用的名字。
func loadSkill(run, arguments string) (json.RawMessage, error) {
	return loadSkillWithExtra(run, nil, arguments)
}

// loadSkillWithExtra 在内置技能之外支持读取已批准生效的门店流程；内置技能始终优先，不可被覆盖。
func loadSkillWithExtra(run string, extra []Skill, arguments string) (json.RawMessage, error) {
	name := SkillArgument(arguments)
	if name == "" {
		return nil, ops.Rule("参数应为 name（技能名，见提示里的技能目录）")
	}
	list := SkillsFor(run)
	for _, skill := range list {
		if skill.Name == name {
			return json.RawMessage(skill.Body), nil
		}
	}
	extraNames := make([]string, 0, len(extra))
	for _, skill := range extra {
		if HasBuiltinSkill(skill.Name) || !slices.Contains(skill.Runs, run) {
			continue
		}
		if skill.Name == name {
			return json.RawMessage(skill.Body), nil
		}
		extraNames = append(extraNames, skill.Name)
	}
	slices.Sort(extraNames)
	names := make([]string, 0, len(list)+len(extraNames))
	for _, skill := range list {
		names = append(names, skill.Name)
	}
	names = append(names, extraNames...)
	return nil, ops.Rule("没有名为 " + name + " 的技能；可用的技能：" + strings.Join(names, "、"))
}

func mustLoadSkills(files fs.FS) []Skill {
	list, err := loadSkills(files)
	if err != nil {
		panic("ai: " + err.Error())
	}
	return list
}

// loadSkills 解析 skills/ 下的全部 .md 文件，按名字排序；任何一份头部不合规就报错。
func loadSkills(files fs.FS) ([]Skill, error) {
	entries, err := fs.ReadDir(files, "skills")
	if err != nil {
		return nil, err
	}
	var list []Skill
	for _, entry := range entries {
		raw, err := fs.ReadFile(files, "skills/"+entry.Name())
		if err != nil {
			return nil, err
		}
		skill, err := parseSkill(entry.Name(), string(raw))
		if err != nil {
			return nil, err
		}
		list = append(list, skill)
	}
	slices.SortFunc(list, func(a, b Skill) int { return strings.Compare(a.Name, b.Name) })
	seen := map[string]string{}
	for _, skill := range list {
		for key := range skill.Rules {
			if other, ok := seen[key]; ok {
				return nil, fmt.Errorf("skill %s: rule key %q is already defined in skill %s", skill.Name, key, other)
			}
			seen[key] = skill.Name
		}
	}
	return list, nil
}

// extractRules 取出正文里的规则标记：返回去掉标记后的正文和 键 → 原文（去掉首尾空白）；同一份技能里键重复、原文为空或以「。」「；」结尾（拼进要点会出现「。；」）、标记没写对（剩下 {{）都报错。
// 只认 {{，不认 }}，正文里可以写嵌套的 JSON 示例。
func extractRules(file, body string) (string, map[string]string, error) {
	var rules map[string]string
	var dup, bad string
	plain := ruleMarkPattern.ReplaceAllStringFunc(body, func(mark string) string {
		parts := ruleMarkPattern.FindStringSubmatch(mark)
		if _, ok := rules[parts[1]]; ok {
			dup = parts[1]
		}
		if rules == nil {
			rules = map[string]string{}
		}
		text := strings.TrimSpace(parts[2])
		if text == "" || strings.HasSuffix(text, "。") || strings.HasSuffix(text, "；") {
			bad = parts[1]
		}
		rules[parts[1]] = text
		return parts[2]
	})
	switch {
	case dup != "":
		return "", nil, fmt.Errorf("skill %s: rule key %q is marked twice", file, dup)
	case bad != "":
		return "", nil, fmt.Errorf("skill %s: rule %q must not be empty or end with 。 or ；", file, bad)
	case strings.Contains(plain, "{{"):
		return "", nil, fmt.Errorf("skill %s: malformed rule mark; write {{key: text}} on one line", file)
	}
	return plain, rules, nil
}

// parseSkill 解析一份技能文件：头部是 name、title、summary、runs 四行「键: 值」（runs 用空格分隔），
// 单独一行 --- 之后是正文。name 必须和文件名一致。
func parseSkill(file, text string) (Skill, error) {
	head, body, ok := strings.Cut(text, "\n---\n")
	if !ok {
		return Skill{}, fmt.Errorf("skill %s: missing --- line after the header", file)
	}
	fields := map[string]string{}
	for line := range strings.SplitSeq(head, "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if !ok || fields[key] != "" || !slices.Contains([]string{"name", "title", "summary", "runs"}, key) {
			return Skill{}, fmt.Errorf("skill %s: bad header line %q", file, line)
		}
		fields[key] = strings.TrimSpace(value)
	}
	plain, rules, err := extractRules(file, strings.TrimSpace(body))
	if err != nil {
		return Skill{}, err
	}
	skill := Skill{Name: fields["name"], Title: fields["title"], Summary: fields["summary"], Runs: strings.Fields(fields["runs"]), Body: plain, Rules: rules}
	switch {
	case !skillNamePattern.MatchString(skill.Name) || skill.Name+".md" != file:
		return Skill{}, fmt.Errorf("skill %s: name %q must be lower snake case and match the file name", file, skill.Name)
	case skill.Title == "" || skill.Summary == "" || skill.Body == "":
		return Skill{}, fmt.Errorf("skill %s: title, summary and body must not be empty", file)
	case len(skill.Runs) == 0:
		return Skill{}, fmt.Errorf("skill %s: runs must not be empty", file)
	}
	for _, run := range skill.Runs {
		if !slices.Contains(skillRuns, run) {
			return Skill{}, fmt.Errorf("skill %s: unknown run %q", file, run)
		}
	}
	return skill, nil
}
