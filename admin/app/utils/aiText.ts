// AI 回话里的简单排版：只认加粗、列表、标题和换行，拆成段落交给 AiText 用 Vue 节点画，不拼 HTML。
// 回话里可能带顾客备注之类的原话，尖括号、脚本一律当字显示。

export interface Segment { text: string, bold: boolean }
export type Line = Segment[]
export type Block
  = | { kind: 'p', lines: Line[] }
    | { kind: 'ul', items: Line[] }
    | { kind: 'ol', start: number, items: Line[] }

const BULLET = /^\s*[-*•]\s+(.*)$/
// 「1. 」「2) 」要跟空格，免得把「3.5 折」认成列表；「1、」可以不跟。
const NUMBERED = /^\s*(\d{1,3})(?:[.)）]\s+|、\s*)(.+)$/
const HEADING = /^\s{0,3}#{1,6}\s+(.*?)\s*#*\s*$/

// 一行里的 **加粗**；落单的 ** 原样留着。
export function inline(text: string): Line {
  const out: Line = []
  let last = 0
  for (const match of text.matchAll(/\*\*(.+?)\*\*/g)) {
    if (match.index > last) out.push({ text: text.slice(last, match.index), bold: false })
    out.push({ text: match[1]!, bold: true })
    last = match.index + match[0].length
  }
  if (last < text.length) out.push({ text: text.slice(last), bold: false })
  return out
}

export function parseAiText(text: string): Block[] {
  const blocks: Block[] = []
  const tail = () => blocks[blocks.length - 1]
  let gap = true
  for (const raw of text.replace(/\r\n?/g, '\n').split('\n')) {
    if (!raw.trim()) {
      gap = true
      continue
    }
    const bullet = BULLET.exec(raw)
    const numbered = bullet ? null : NUMBERED.exec(raw)
    if (bullet) {
      const last = tail()
      if (last?.kind === 'ul') last.items.push(inline(bullet[1]!))
      else blocks.push({ kind: 'ul', items: [inline(bullet[1]!)] })
    } else if (numbered) {
      const last = tail()
      if (last?.kind === 'ol') last.items.push(inline(numbered[2]!))
      else blocks.push({ kind: 'ol', start: Number(numbered[1]), items: [inline(numbered[2]!)] })
    } else {
      const heading = HEADING.exec(raw)
      const line = heading ? [{ text: heading[1]!.replace(/\*\*/g, ''), bold: true }] : inline(raw)
      const last = tail()
      if (!gap && last?.kind === 'p') last.lines.push(line)
      else blocks.push({ kind: 'p', lines: [line] })
    }
    gap = false
  }
  return blocks
}
