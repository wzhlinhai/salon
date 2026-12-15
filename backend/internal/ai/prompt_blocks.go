package ai

import "strings"

// PromptLayer 是系统提示区块所属的层；层号越小越靠前，越不常变。
type PromptLayer int

// 系统提示的层，按拼接顺序排列：不变的 → 每天变的 → 记忆 → 每人不同的。
const (
	LayerFixed  PromptLayer = iota + 1 // 逐字不变的说明
	LayerDaily                         // 每天或每次运行变的内容（营业日、门店设置、汇总范围）
	LayerMemory                        // 记忆
	LayerPerson                        // 每个员工不同的内容（姓名、角色）
)

// PromptBlock 是系统提示的一个区块：Text 是按当前状态算出的文字，Template 是算评测指纹用的模板文字。
// 文字为空的区块不放进提示；Template 为空的区块不进指纹。
type PromptBlock struct {
	Name     string
	Layer    PromptLayer
	Text     string
	Template string
}

// FixedBlock 返回逐字不变的区块：模板文字就是原文。
func FixedBlock(name, text string) PromptBlock {
	return PromptBlock{Name: name, Layer: LayerFixed, Text: text, Template: text}
}

// IsStatic 报告这个区块是否属于字节稳定的静态前缀层（LayerFixed）。
func (b PromptBlock) IsStatic() bool { return b.Layer == LayerFixed }

// StaticPrefix 返回区块列表里位于静态前缀层（LayerFixed）的全部文字，供前缀缓存验证：
// 任何非空的静态区块若出现在动态区块之后同样 panic。
func StaticPrefix(blocks []PromptBlock) string {
	var out strings.Builder
	seenDynamic := false
	for _, block := range blocks {
		if block.Text == "" {
			continue
		}
		if block.IsStatic() {
			if seenDynamic {
				panic("ai: static prompt block " + block.Name + " appears after dynamic layer")
			}
			out.WriteString(block.Text)
			continue
		}
		seenDynamic = true
	}
	return out.String()
}

// AssemblePrompt 按层的顺序把区块文字拼成系统提示，空文字的区块不放（也不参与层序检查）；放进去的区块层序倒置时 panic（调用方写错）。
func AssemblePrompt(blocks []PromptBlock) string {
	return assemble(blocks, func(b PromptBlock) string { return b.Text })
}

// AssemblePromptTemplate 按层的顺序把区块的模板文字拼成系统提示模板，供评测计算提示词指纹；规则同 AssemblePrompt。
func AssemblePromptTemplate(blocks []PromptBlock) string {
	return assemble(blocks, func(b PromptBlock) string { return b.Template })
}

func assemble(blocks []PromptBlock, text func(PromptBlock) string) string {
	var out strings.Builder
	last := PromptLayer(0)
	for _, block := range blocks {
		piece := text(block)
		if piece == "" {
			continue
		}
		if block.Layer < last {
			panic("ai: prompt block " + block.Name + " is out of layer order")
		}
		last = block.Layer
		out.WriteString(piece)
	}
	return out.String()
}
