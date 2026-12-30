// 指标卡上的大金额：整数不带小数，有角分才显示两位（¥1,436、¥668、¥12.50）。表格里的金额另按两位小数右对齐。
export function yuan(value: string | number | null | undefined) {
  const n = Number(value || '0')
  return `${n < 0 ? '−' : ''}¥${Math.abs(n).toLocaleString('zh-CN', {
    minimumFractionDigits: Number.isInteger(n) ? 0 : 2,
    maximumFractionDigits: 2
  })}`
}

// 列表和表格里右对齐的金额：一律两位小数，数位对齐（¥99.00、¥1,234.56）；负号写在 ¥ 前面（−¥50.00）。
export function yuanFixed(value: string | number | null | undefined) {
  const n = Number(value || '0')
  return `${n < 0 ? '−' : ''}¥${Math.abs(n).toLocaleString('zh-CN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`
}

// 大号金额拆成几段分别排（MoneyText）；拼回去和 yuanFixed、yuan 写出来的一字不差。
export function moneyParts(value: string | number | null | undefined, whole = false) {
  const [, sign = '', digits = '', cents = ''] = /^(−?)¥([\d,]+)(\.\d+)?$/.exec((whole ? yuan : yuanFixed)(value)) ?? []
  return { sign, digits, cents }
}

// 指标是零时数字用浅灰（DESIGN.md 首页）：一早还没开张时，一排黑色的 ¥0 像出了问题。
export function zeroText(value: string | number | null | undefined) {
  return /^[¥-]?0(\.0+)?$/.test(String(value ?? '').trim())
}

// 报表表格里的金额，表身和合计行都一样：和别的表格一样两位小数，零写成一道长横，有数的格子才跳得出来。
export function yuanCell(value: string | number | null | undefined) {
  return zeroText(value) ? '—' : yuanFixed(value)
}

// 报表明细表身里的零值格子变淡。
export function dimZero(value: string | number | null | undefined) {
  return !value || zeroText(value) || Number(value) === 0 ? 'text-dimmed' : ''
}

// 项目的标准价：没填价是 0，写「未定价」，不写成一个 ¥0.00 的免费项目。
export function priceText(value: string | number | null | undefined, write = yuan) {
  return !value || zeroText(value) ? '未定价' : write(value)
}

// 次数、张数、单数：过千加逗号，和旁边的金额、客数一个写法（1,097 次）。
export function countText(value: number) {
  return value.toLocaleString('zh-CN')
}

// 日结一行的结论（设计审查 P1-11）：实点减系统，对上写「对上了」，多了少了写方向和金额；没填写一道横。
export function tallyText(difference: number | null) {
  if (difference === null) return '—'
  if (difference === 0) return '一致'
  return `${difference > 0 ? '长款' : '短款'} ${yuan(Math.abs(difference))}`
}
