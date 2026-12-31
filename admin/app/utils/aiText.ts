// AI 回话里的简单排版：只认加粗、列表、表格、标题和换行，拆成段落交给 AiText 用 Vue 节点画，不拼 HTML。
// 回话里可能带顾客备注之类的原话，尖括号、脚本一律当字显示。

export interface Segment { text: string, bold: boolean }
export type Line = Segment[]
export type Block
  = | { kind: 'p', lines: Line[] }
    | { kind: 'ul', items: Line[] }
    | { kind: 'ol', start: number, items: Line[] }
    // end 是每一列要不要靠右（数字列）；每行的格数都和表头一样。
    | { kind: 'table', head: Line[], end: boolean[], rows: Line[][] }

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

// 表头下面那行「|---|:--:|」。
const DIVIDER = /^\s*\|?\s*:?-+:?\s*(?:\|\s*:?-+:?\s*)*\|?\s*$/
// 一格里只有数字（可带 ¥、负号、千分位、百分号、短单位）或「—」。
const NUMERIC = /^[¥+\-−]*\d[\d,.]*\s*(?:%|[\u4E00-\u9FFF]{1,2})?$/
const BLANK = /^[—–-]?$/

// 一行拆成格：两头的竖线不算，「\|」是字里的竖线。
function cells(line: string): string[] {
  const parts = line.trim().replace(/^\|/, '').split(/(?<!\\)\|/)
  if (parts.length > 1 && !parts.at(-1)!.trim()) parts.pop()
  return parts.map(part => part.trim().replaceAll('\\|', '|'))
}

const plain = (cell: string) => cell.replaceAll('**', '').trim()

// 从 lines[at] 起是不是一张表；是就连同用掉的行数一起返回。竖线只在有分隔行时才当表格，平常话里的竖线照旧是字。
function tableAt(lines: string[], at: number): { block: Block, used: number } | null {
  const [first, divider] = [lines[at]!, lines[at + 1]]
  if (!first.includes('|') || !divider?.includes('|') || !DIVIDER.test(divider)) return null
  const head = cells(first)
  const marks = cells(divider)
  // 边说边显示时，分隔行可能只来了一半：它是最后一行就先当表格，免得闪一下竖线。
  if (marks.length !== head.length && (at + 2 < lines.length || marks.length > head.length)) return null
  const rows: string[][] = []
  let next = at + 2
  for (; next < lines.length && lines[next]!.includes('|'); next++) {
    const row = cells(lines[next]!)
    // 多出来的格并进最后一格，不丢内容；少的补空。
    if (row.length > head.length) row.push(row.splice(head.length - 1).join(' | '))
    rows.push(head.map((_, i) => row[i] ?? ''))
  }
  const end = head.map((_, i) => {
    if (/^-+:$/.test(marks[i] ?? '')) return true
    const values = rows.map(row => plain(row[i]!)).filter(value => !BLANK.test(value))
    return values.length > 0 && values.every(value => NUMERIC.test(value))
  })
  return { block: { kind: 'table', head: head.map(cell => inline(plain(cell))), end, rows: rows.map(row => row.map(inline)) }, used: next - at }
}

export function parseAiText(text: string): Block[] {
  const blocks: Block[] = []
  const tail = () => blocks[blocks.length - 1]
  let gap = true
  const lines = text.replace(/\r\n?/g, '\n').split('\n')
  for (let at = 0; at < lines.length; at++) {
    const raw = lines[at]!
    const table = tableAt(lines, at)
    if (table) {
      blocks.push(table.block)
      at += table.used - 1
      gap = true
      continue
    }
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
