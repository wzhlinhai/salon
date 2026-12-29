package ai

import (
	"fmt"
	"slices"
	"strings"
)

// 可按模型关掉的约束（#577）。清单、类别、适用范围和拿掉的判定标准见 docs/ai-eval/constraints.md。
// 约束分三类：1 业务规矩（不参与实验，没有开关）、2 能力拐杖、3 速度成本；只有第 2、3 类在这张表里，
// 第 1 类（只起草不直接改数据、门店隔离、预算和总期限、对话里起草/分析次数上限……）传进来按未知名字报错。
// 员工对话（ai.Chat / aieval run）与后台运行（storeai.Runner / aieval agent）各自声明已接入的子集；
// 线上 AI_CONSTRAINTS_OFF 读取整张表，其中对话约束作用于员工对话，finish-verify 与 loop-guard 同时作用于门店/员工后台运行，汇总运行不受影响。
const (
	ConstraintPlan         = "plan"          // 计划说明和 plan_update 工具
	ConstraintSkills       = "skills"        // 提示里的技能目录和 load_skill 工具
	ConstraintHowTo        = "howto"         // 固定说明里两段教模型怎么做的话（compose_draft 的用法、草稿结果的处理）
	ConstraintNumberBounce = "number-bounce" // 回答里有核对不过的数字时打回让模型改
	ConstraintLoopGuard    = "loop-guard"    // 来回打转检测和重复只读调用的拦截
	ConstraintToolTrim     = "tool-trim"     // 员工对话默认只发常用工具，其余起草工具按需用 tool_search 取（#568）
	ConstraintFinishVerify = "finish-verify" // 门店运行和员工运行结束前的收尾核对打回（finish_verify.go）
)

// ConstraintsOffEnv 是线上按模型关约束的环境变量：逗号分隔的名字；未设置或为空表示全开（和现在一样）。
const ConstraintsOffEnv = "AI_CONSTRAINTS_OFF"

// Constraint 是一条可以关的约束。Class 是 2（能力拐杖）或 3（速度成本）。
type Constraint struct {
	Name  string
	Class int
	// Off 是关掉以后的含义（一句话）；加一项约束时写在这里，文档的清单照它写。
	Off string
}

// constraints 是可关约束的名字表：名字只在这里定义。加一项只要在这里加一行，
// 再在对应机制处用 Has 判断。
var constraints = []Constraint{
	{ConstraintPlan, 2, "提示里没有计划说明，工具里没有 plan_update"},
	{ConstraintSkills, 2, "提示里没有技能目录，工具里没有 load_skill"},
	{ConstraintHowTo, 2, "固定说明里没有 compose_draft 用法和草稿结果处理这两段，工具不变"},
	{ConstraintNumberBounce, 2, "回答里核对不过的数字不打回，直接在回答末尾标注未核对"},
	{ConstraintLoopGuard, 2, "不检测来回打转，也不拦重复的只读调用（时间、花费、总期限的收尾照旧）"},
	{ConstraintToolTrim, 3, "员工对话发调用者有权限的全部工具（不裁剪起草工具，工具说明里没有压进去的用法）"},
	{ConstraintFinishVerify, 2, "门店运行和员工运行结束时不经收尾核对打回，finish(closed) 直接放行"},
}

// chatConstraints 是员工对话（ai.Chat / aieval run）实际接入开关的约束名，沿用上面同一张名字表。
var chatConstraints = []string{
	ConstraintPlan,
	ConstraintSkills,
	ConstraintHowTo,
	ConstraintNumberBounce,
	ConstraintLoopGuard,
	ConstraintToolTrim,
}

// ChatConstraints 返回员工对话（aieval run）支持关掉的约束名列表（拷贝）。
func ChatConstraints() []string { return slices.Clone(chatConstraints) }

// NewChatConstraintsOff 解析员工对话评测（aieval run --off）的约束名列表；只允许员工对话已接入的约束名。
func NewChatConstraintsOff(names []string) (ConstraintsOff, error) {
	off, err := NewConstraintsOff(names)
	if err != nil {
		return nil, err
	}
	for _, name := range off.Names() {
		if !slices.Contains(chatConstraints, name) {
			return nil, fmt.Errorf("约束 %q 仅适用于后台运行（请用 aieval agent --off）；员工对话可关的约束：%s", name, strings.Join(chatConstraints, "、"))
		}
	}
	return off, nil
}

// agentConstraints 是门店运行/员工运行（aieval agent）实际接入开关的约束名，沿用上面同一张名字表。
var agentConstraints = []string{ConstraintFinishVerify, ConstraintLoopGuard}

// AgentConstraints 返回后台运行（aieval agent）支持关掉的约束名列表（拷贝）。
func AgentConstraints() []string { return slices.Clone(agentConstraints) }

// NewAgentConstraintsOff 解析后台运行评测（aieval agent --off）的约束名列表；只允许后台运行已接入的约束名。
func NewAgentConstraintsOff(names []string) (ConstraintsOff, error) {
	off, err := NewConstraintsOff(names)
	if err != nil {
		return nil, err
	}
	for _, name := range off.Names() {
		if !slices.Contains(agentConstraints, name) {
			return nil, fmt.Errorf("约束 %q 不适用于后台运行；aieval agent 可关的约束：%s", name, strings.Join(agentConstraints, "、"))
		}
	}
	return off, nil
}

// Constraints 返回可关约束的名字表（拷贝）。
func Constraints() []Constraint { return slices.Clone(constraints) }

// ConstraintsOff 是这次要关掉的约束名字集合；nil 或空表示全开。
type ConstraintsOff map[string]bool

// Has 报告某条约束是否被关掉。
func (o ConstraintsOff) Has(name string) bool { return o[name] }

// Names 返回关掉的名字，按字母序；全开时为空。
func (o ConstraintsOff) Names() []string {
	var out []string
	for name, off := range o {
		if off {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// ParseConstraintsOff 解析逗号分隔的约束名（容忍空格和空项、重复的名字合并）；空串表示全开。
// 名字不在表里（含第 1 类业务规矩）就报错：不静默忽略，免得写错名字以为关了。
func ParseConstraintsOff(raw string) (ConstraintsOff, error) {
	return NewConstraintsOff(strings.Split(raw, ","))
}

// NewConstraintsOff 按名字列表（评测参数、报告元数据）造关掉的集合；规则同 ParseConstraintsOff。
func NewConstraintsOff(names []string) (ConstraintsOff, error) {
	var off ConstraintsOff
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !slices.ContainsFunc(constraints, func(c Constraint) bool { return c.Name == name }) {
			return nil, fmt.Errorf("未知的约束名 %q；可关的约束：%s（业务规矩没有开关）", name, constraintNames())
		}
		if off == nil {
			off = ConstraintsOff{}
		}
		off[name] = true
	}
	return off, nil
}

func constraintNames() string {
	names := make([]string, len(constraints))
	for i, c := range constraints {
		names[i] = c.Name
	}
	return strings.Join(names, "、")
}

// ConstraintsOffFromEnv 读 AI_CONSTRAINTS_OFF；未设置或为空是全开，名字写错报错（服务启动时就停，不静默忽略）。
func ConstraintsOffFromEnv(getenv func(string) string) (ConstraintsOff, error) {
	off, err := ParseConstraintsOff(getenv(ConstraintsOffEnv))
	if err != nil {
		return nil, fmt.Errorf("%s：%w", ConstraintsOffEnv, err)
	}
	return off, nil
}
