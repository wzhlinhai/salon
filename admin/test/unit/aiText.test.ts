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
})
