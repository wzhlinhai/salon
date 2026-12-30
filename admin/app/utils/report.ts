// 报表共用：日期范围（快捷范围、上一段、范围上限）和数字显示。
import type { components } from '~/utils/api'
import { addDays } from './datetime'
import { cents } from './cashier'
import { yuan } from './money'
import { PAYMENT_LABELS, paymentLabel } from './paymentLabels'

export type Granularity = 'day' | 'month'
export interface ReportRange { granularity: Granularity, from: string, to: string }

// 业绩明细里每笔的来源方式：项目、耗卡、手工费按支付方式，销售按开卡、充值这类动作。
export const performanceMethodNames: Record<components['schemas']['PerformanceEntry']['method'], string> = {
  cash: paymentLabel('cash'), unionpay: paymentLabel('unionpay'), wechat: paymentLabel('wechat'), alipay: paymentLabel('alipay'),
  groupbuy: paymentLabel('groupbuy'), debt: paymentLabel('debt'), red_packet: paymentLabel('red_packet'),
  card_principal: PAYMENT_LABELS.card_principal!, card_bonus: PAYMENT_LABELS.card_bonus!, count_paid: '扣次（购买）', count_gift: '扣次（赠送）', labor: '手工费',
  card_open: '开卡', card_recharge: '充值', card_upgrade: '补差价', red_packet_sold: '卖红包'
}

// 后端上限：日报起止相差不超过 92 天，月报不超过 12 个月。
export const MAX_DAY_SPAN = 92
export const MAX_MONTHS = 12

function monthIndex(month: string) {
  const [year, m] = month.split('-').map(Number)
  return (year ?? 0) * 12 + (m ?? 1) - 1
}

function monthOf(index: number) {
  return `${Math.floor(index / 12)}-${String((index % 12) + 1).padStart(2, '0')}`
}

export function addMonths(month: string, delta: number) {
  return monthOf(monthIndex(month) + delta)
}

function dayIndex(day: string) {
  const [year, month, date] = day.split('-').map(Number)
  return Date.UTC(year ?? 0, (month ?? 1) - 1, date ?? 1) / 86_400_000
}

// 范围里有几天或几个月（含两头）。
export function rangeLength(range: ReportRange) {
  if (range.granularity === 'month') return monthIndex(range.to) - monthIndex(range.from) + 1
  return dayIndex(range.to) - dayIndex(range.from) + 1
}

// 真实存在的日期（YYYY-MM-DD）或月份（YYYY-MM）。
export function validPeriod(value: string, granularity: Granularity) {
  if (granularity === 'month') {
    const m = /^(\d{4})-(\d{2})$/.exec(value)
    return !!m && Number(m[2]) >= 1 && Number(m[2]) <= 12
  }
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return false
  return addDays(value, 0) === value
}

// 范围有问题时返回一句说明，放在范围旁边；没问题返回空串。
// dayOnly：报表只能按日查，超限时不提示切按月。
export function rangeProblem(range: ReportRange, dayOnly = false) {
  if (!validPeriod(range.from, range.granularity) || !validPeriod(range.to, range.granularity)) return range.granularity === 'month' ? '请填写有效的起止月份' : '请填写有效的起止日期'
  if (range.from > range.to) return range.granularity === 'month' ? '开始月份不能晚于结束月份' : '开始日期不能晚于结束日期'
  if (range.granularity === 'day' && rangeLength(range) - 1 > MAX_DAY_SPAN) return dayOnly ? `最多查询 ${MAX_DAY_SPAN} 天` : `按日最多查询 ${MAX_DAY_SPAN} 天，更长区间请按月查询`
  if (range.granularity === 'month' && rangeLength(range) > MAX_MONTHS) return `按月最多查询 ${MAX_MONTHS} 个月`
  return ''
}

// 紧挨在前面、同样长的一段，用来算指标卡的涨跌。
export function previousRange(range: ReportRange): ReportRange {
  const n = rangeLength(range)
  if (range.granularity === 'month') return { granularity: 'month', from: addMonths(range.from, -n), to: addMonths(range.from, -1) }
  return { granularity: 'day', from: addDays(range.from, -n), to: addDays(range.from, -1) }
}

// 报表顶栏的「‹ ›」：整月（1 日到月末，本月是到今天）按自然月翻，其余按同样长度往前或往后挪一段；
// 往后最多到今天（本月），再往后没有数，返回 null。
export function stepRange(range: ReportRange, direction: -1 | 1, today: string): ReportRange | null {
  if (rangeProblem(range)) return null
  if (range.granularity === 'month') {
    const n = rangeLength(range)
    const to = addMonths(range.to, direction * n)
    if (to > today.slice(0, 7)) return null
    return { granularity: 'month', from: addMonths(range.from, direction * n), to }
  }
  const monthEnd = (month: string) => addDays(`${addMonths(month, 1)}-01`, -1)
  const month = range.from.slice(0, 7)
  const end = monthEnd(month)
  if (range.from === `${month}-01` && range.to === (end > today ? today : end)) {
    const target = addMonths(month, direction)
    if (`${target}-01` > today) return null
    const targetEnd = monthEnd(target)
    return { granularity: 'day', from: `${target}-01`, to: targetEnd > today ? today : targetEnd }
  }
  if (direction < 0) return previousRange(range)
  const n = rangeLength(range)
  const to = addDays(range.to, n)
  if (to > today) return null
  return { granularity: 'day', from: addDays(range.from, n), to }
}

export function previousLabel(range: ReportRange) {
  const n = rangeLength(range)
  if (range.granularity === 'month') return n === 1 ? '比上月' : `比前 ${n} 个月`
  return n === 1 ? '比前一天' : `比前 ${n} 天`
}

// 一段日子和谁比：本月比上月同期，过完的整月比再上一个月，其余比紧挨着的前面同样长的一段。
export function compareRange(range: ReportRange, today: string): { range: ReportRange, label: string } {
  const month = range.from.slice(0, 7)
  if (range.granularity === 'day' && range.from === `${month}-01`) {
    if (range.to === today && today.startsWith(month)) return { range: { granularity: 'day', ...samePeriodLastMonth(today) }, label: '比上月同期' }
    if (range.to === addDays(`${addMonths(month, 1)}-01`, -1)) {
      const before = addMonths(month, -1)
      return { range: { granularity: 'day', from: `${before}-01`, to: addDays(`${month}-01`, -1) }, label: `比 ${Number(before.slice(5))}月` }
    }
  }
  return { range: previousRange(range), label: previousLabel(range) }
}

// 快捷范围。today 是门店营业日 YYYY-MM-DD。
export function rangePresets(granularity: Granularity, today: string): { label: string, range: ReportRange }[] {
  const month = today.slice(0, 7)
  if (granularity === 'month') {
    return [
      { label: '今年', range: { granularity, from: `${today.slice(0, 4)}-01`, to: month } },
      { label: '近 6 个月', range: { granularity, from: addMonths(month, -5), to: month } },
      { label: '近 12 个月', range: { granularity, from: addMonths(month, -11), to: month } }
    ]
  }
  const weekday = (new Date(dayIndex(today) * 86_400_000).getUTCDay() + 6) % 7
  const lastMonth = addMonths(month, -1)
  return [
    { label: '今天', range: { granularity, from: today, to: today } },
    { label: '昨天', range: { granularity, from: addDays(today, -1), to: addDays(today, -1) } },
    { label: '本周', range: { granularity, from: addDays(today, -weekday), to: today } },
    { label: '本月', range: { granularity, from: `${month}-01`, to: today } },
    { label: '上月', range: { granularity, from: `${lastMonth}-01`, to: addDays(`${month}-01`, -1) } },
    { label: '近 30 天', range: { granularity, from: addDays(today, -29), to: today } }
  ]
}

// 当前范围是哪一个快捷范围；自己填的起止不对应任何一个时为空串。
// 几个快捷范围落在同一段时（每月 1 日「今天」就是「本月」，周一「本周」也是），认作本月：
// 打开报表默认就是本月，「‹ ›」也按整月翻，标签跟着写本月才对得上。
export function presetOf(range: ReportRange, today: string): string {
  const matches = rangePresets(range.granularity, today)
    .filter(p => p.range.from === range.from && p.range.to === range.to)
    .map(p => p.label)
  return matches.includes('本月') ? '本月' : matches[0] ?? ''
}

// 范围写成字：同一天写一天，整月写「11月」，其余写「12月1日至12月10日」；不是今年的带上年。
export function rangeText(range: ReportRange, today: string): string {
  const { from, to } = range
  const year = (value: string) => value.slice(0, 4) === today.slice(0, 4) ? '' : `${value.slice(0, 4)}年`
  const month = from.slice(0, 7)
  if (from === `${month}-01` && to === addDays(`${addMonths(month, 1)}-01`, -1)) return `${year(from)}${Number(month.slice(5))}月`
  const day = (value: string) => `${year(value)}${Number(value.slice(5, 7))}月${Number(value.slice(8))}日`
  return from === to ? day(from) : `${day(from)}至${day(to)}`
}

// 打开报表时的默认范围：按日是本月，按月是近 6 个月。
export function defaultRange(granularity: Granularity, today: string): ReportRange {
  return rangePresets(granularity, today).find(p => p.label === (granularity === 'day' ? '本月' : '近 6 个月'))!.range
}

// 切换日 / 月时保留大致的范围：日 → 月取起止所在月；月 → 日取起始月 1 日到结束月末（不超过今天）。
export function switchGranularity(range: ReportRange, granularity: Granularity, today: string): ReportRange {
  if (granularity === range.granularity) return range
  // 起止没填好时没法换算，直接给新粒度的默认范围。
  if (!validPeriod(range.from, range.granularity) || !validPeriod(range.to, range.granularity)) return defaultRange(granularity, today)
  if (granularity === 'month') return { granularity, from: range.from.slice(0, 7), to: range.to.slice(0, 7) }
  const end = addDays(`${addMonths(range.to, 1)}-01`, -1)
  return { granularity, from: `${range.from}-01`, to: end > today ? today : end }
}

// 涨跌百分比；上一段是 0 或负数（只有退款）时不比，负数做分母会把变好说成变差。
export function percentChange(current: string | number, previous: string | number | undefined) {
  const before = Number(previous ?? 0)
  if (before <= 0) return null
  return Math.round(((Number(current) - before) / before) * 100)
}

// 客数后端给四位小数（一单多人分摊），显示最多一位。
export function formatGuest(value: string | number) {
  return Number(value || '0').toLocaleString('zh-CN', { maximumFractionDigits: 1 })
}

// 上月同期：上个月 1 号到上个月的同一天；上个月没有这一天（例如 3 月 31 日对 2 月）就到上个月最后一天。
export function samePeriodLastMonth(today: string) {
  const month = addMonths(today.slice(0, 7), -1)
  const last = addDays(`${addMonths(month, 1)}-01`, -1)
  const day = `${month}-${today.slice(8, 10)}`
  return { from: `${month}-01`, to: day > last ? last : day }
}

// 简报的一段话（DESIGN.md 简报、报表页）：报表首页和每张报表顶上都先用一段话说结论，由 ReportBrief 画。
// 每句只在拿到它的数时出现；数字加粗，涨跌带颜色；figure 给要核对的数起个名字（画成 data-figure）。
export interface BriefPart { text: string, strong?: boolean, tone?: 'up' | 'down', figure?: string }

// 写一段简报：say 写普通字，bold 写加粗的数，change 写「，比前 7 天多 12%」这类涨跌（上一段是 0 时什么也不写；lead 换掉开头的逗号）。
export function briefWriter() {
  const parts: BriefPart[] = []
  return {
    parts,
    say(text: string) {
      parts.push({ text })
    },
    bold(text: string, tone?: 'up' | 'down', figure?: string) {
      parts.push({ text, strong: true, tone, figure })
    },
    change(current: string | number, previous: string | number | undefined, label: string, lead = '，') {
      const pct = percentChange(current, previous)
      if (pct === null) return
      if (pct === 0) return void parts.push({ text: `${lead}和${label.replace(/^比/, '')}持平` })
      parts.push({ text: `${lead}${label}${pct > 0 ? '多' : '少'} ` })
      parts.push({ text: `${Math.abs(pct)}%`, strong: true, tone: pct > 0 ? 'up' : 'down' })
    }
  }
}
export interface MonthFigures {
  revenue?: string
  lastRevenue?: string
  // 办卡充值（卖卡和充值收的钱）：不算实收，单独说一句，免得只看首页以为卖卡的钱没了（工单 #540）。
  cardSales?: string
  lastCardSales?: string
  guests?: string
  newCustomers?: number
  topSource?: string | null
  cardsOpened?: number
  debtCount?: number
  debtAmount?: string
}

export function monthBrief(f: MonthFigures): BriefPart[] {
  const { parts, say, bold, change } = briefWriter()
  if (f.revenue !== undefined) {
    // 实收多少就在上面的大字里，这里只说比上月怎么样。
    change(f.revenue, f.lastRevenue, '比上月同期', '实收')
    if (Number(f.cardSales ?? 0) || Number(f.lastCardSales ?? 0)) {
      say(parts.length ? '；另有办卡充值 ' : '另有办卡充值 ')
      bold(yuan(f.cardSales ?? '0'), undefined, 'sales_revenue')
      change(f.cardSales ?? '0', f.lastCardSales, '比上月同期')
    }
    if (parts.length) say('。')
  }
  if (f.guests !== undefined) {
    say('客数 ')
    bold(formatGuest(f.guests))
    say(' 位')
    if (f.newCustomers !== undefined) {
      say('，其中新客 ')
      bold(String(f.newCustomers))
      say(' 位')
    }
    say('。')
  } else if (f.newCustomers !== undefined) {
    say('新客 ')
    bold(String(f.newCustomers))
    say(' 位。')
  }
  if (f.newCustomers && f.topSource) say(`新客主要来源「${f.topSource}」。`)
  if (f.cardsOpened) {
    say('开卡 ')
    bold(String(f.cardsOpened))
    say(' 张。')
  }
  if (f.debtCount) {
    say('另有 ')
    bold(String(f.debtCount))
    say(' 笔挂账共 ')
    bold(yuan(f.debtAmount), 'down')
    say(' 未收回。')
  }
  return parts
}

// 收款方式的合计由哪几样组成：结账实收、办卡充值、挂账还款，减去售后退款和退卡。接口不单给退卡，合计比前几样少的那部分就是。
type MoneyFlow = Pick<components['schemas']['BusinessReportRow'], 'on_site' | 'non_site' | 'service_revenue' | 'sales_revenue' | 'debt_repayment' | 'aftersale_refund'>
export function moneySources(t: MoneyFlow) {
  const total = [...t.on_site, ...t.non_site].reduce((sum, m) => sum + cents(m.amount), 0)
  const parts = [
    { label: '结账实收', value: cents(t.service_revenue) },
    { label: '办卡充值', value: cents(t.sales_revenue) },
    { label: '挂账还款', value: cents(t.debt_repayment) },
    { label: '售后退款', value: -cents(t.aftersale_refund) }
  ]
  const rest = total - parts.reduce((sum, part) => sum + part.value, 0)
  return { total: total / 100, parts: [...parts, { label: rest < 0 ? '退卡' : '其他', value: rest }].filter(part => part.value).map(part => ({ ...part, value: part.value / 100 })) }
}
