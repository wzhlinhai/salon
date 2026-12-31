import { describe, expect, it } from 'vitest'
import { parseAiText } from '~/utils/aiText'

describe('parseAiText', () => {
  it('认出一行里的加粗，落单的 ** 原样留着', () => {
    expect(parseAiText('今天实收 **¥1,280**，比昨天多 ** 一点')).toEqual([
      { kind: 'p', lines: [[
        { text: '今天实收 ', bold: false },
        { text: '¥1,280', bold: true },
        { text: '，比昨天多 ** 一点', bold: false }
      ]] }
    ])
  })

  it('无序、有序列表各成一块，空行分段，段内换行保留', () => {
    expect(parseAiText('按付款方式：\n- 现金 **¥300**\n- 微信 ¥980\n\n1. 先确认\n2) 再结账\n\n第一行\n第二行')).toEqual([
      { kind: 'p', lines: [[{ text: '按付款方式：', bold: false }]] },
      { kind: 'ul', items: [
        [{ text: '现金 ', bold: false }, { text: '¥300', bold: true }],
        [{ text: '微信 ¥980', bold: false }]
      ] },
      { kind: 'ol', start: 1, items: [[{ text: '先确认', bold: false }], [{ text: '再结账', bold: false }]] },
      { kind: 'p', lines: [[{ text: '第一行', bold: false }], [{ text: '第二行', bold: false }]] }
    ])
  })

  it('标题当加粗行，「3.5 折」不当列表', () => {
    expect(parseAiText('### 今日概况\n3.5 折的卡还剩 2 张')).toEqual([
      { kind: 'p', lines: [[{ text: '今日概况', bold: true }], [{ text: '3.5 折的卡还剩 2 张', bold: false }]] }
    ])
  })

  it('编号不从 1 起、「1、」写法、列表后紧跟段落', () => {
    expect(parseAiText('3. 第三步\n4、第四步\n说完了')).toEqual([
      { kind: 'ol', start: 3, items: [[{ text: '第三步', bold: false }], [{ text: '第四步', bold: false }]] },
      { kind: 'p', lines: [[{ text: '说完了', bold: false }]] }
    ])
  })

  it('列表项和加粗里的 <script> 也当字', () => {
    expect(parseAiText('- **<script>x</script>** 备注')).toEqual([
      { kind: 'ul', items: [[{ text: '<script>x</script>', bold: true }, { text: ' 备注', bold: false }]] }
    ])
  })

  it('带 <script> 和尖括号的内容按原文当字', () => {
    const text = '顾客备注：<script>alert(1)</script> <b>不要</b>'
    expect(parseAiText(text)).toEqual([{ kind: 'p', lines: [[{ text, bold: false }]] }])
  })

  // 把表格压成好读的样子：每格的字，加哪些列靠右。
  function table(text: string) {
    const block = parseAiText(text).find(b => b.kind === 'table')
    if (block?.kind !== 'table') return null
    const words = (line: { text: string }[]) => line.map(seg => seg.text).join('')
    return { head: block.head.map(words), end: block.end, rows: block.rows.map(row => row.map(words)) }
  }

  it('表格拆成表头和行，数字列靠右，前后的话各成一段', () => {
    const text = '两天如下：\n| 营业日 | 实收 | 单数 |\n|---|---|---|\n| 12-30 昨天 | ¥1,280.00 | 3 单 |\n| 12-31 今天 | **−¥50.00** | — |\n说完了'
    expect(table(text)).toEqual({
      head: ['营业日', '实收', '单数'],
      end: [false, true, true],
      rows: [['12-30 昨天', '¥1,280.00', '3 单'], ['12-31 今天', '−¥50.00', '—']]
    })
    expect(parseAiText(text).map(b => b.kind)).toEqual(['p', 'table', 'p'])
  })

  it('格数对不上：少的补空，多的并进最后一格；两头没有竖线、写明靠右也认', () => {
    expect(table('姓名 | 备注\n--- | ---:\n小王\\|小李 | 甲 | 乙\n小张 |')).toEqual({
      head: ['姓名', '备注'], end: [false, true], rows: [['小王|小李', '甲 | 乙'], ['小张', '']]
    })
  })

  it('没有分隔行的竖线照旧是字；分隔行后面空一行，表格就结束', () => {
    expect(parseAiText('A | B\n甲 | 乙').map(b => b.kind)).toEqual(['p'])
    expect(parseAiText('| A | B |\n|---|---|\n| 1 | 2 |\n\n| 不是表 |').map(b => b.kind)).toEqual(['table', 'p'])
  })

  it('边说边显示：分隔行只来了一半也先当表格', () => {
    expect(table('| A | B | C |\n|---|--')).toEqual({ head: ['A', 'B', 'C'], end: [false, false, false], rows: [] })
  })

  it('表格里的 <script> 也当字', () => {
    expect(table('| 备注 | 数 |\n|---|---|\n| <script>x</script> | 1 |')?.rows).toEqual([['<script>x</script>', '1']])
  })
})
