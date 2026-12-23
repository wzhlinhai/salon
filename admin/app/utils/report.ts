// 报表共用：报表目录、日期范围（快捷范围、上一段、范围上限）和数字显示。
import type { components } from '~/utils/api'
import { addDays } from './datetime'
import { yuan } from './money'
import { PAYMENT_LABELS, paymentLabel } from './paymentLabels'

export type Granularity = 'day' | 'month'
export interface ReportRange { granularity: Granularity, from: string, to: string }

// 报表入口的目录（DESIGN.md 简报）：报表首页「细看」下的子页面链接。只列做好了的报表。
export const reportCatalog: { key: string, label: string, description: string, permission: string }[] = [
  { key: 'business', label: '营业报表', description: '每天或每月的实收、办卡充值、客数，按收款方式分列', permission: 'report.view' },
  { key: 'debts', label: '欠款对账', description: '到现在为止的挂账和历史欠款，已还多少、还剩多少', permission: 'report.view' },
  { key: 'staff', label: '员工业绩', description: '每人的项目、耗卡、销售业绩和客数、提成；发型师只看自己', permission: 'performance.view' },
  { key: 'wages', label: '业绩工资', description: '每月每人的业绩和工资放在一起，工资占业绩几成', permission: 'payroll.manage' },
  { key: 'items', label: '项目报表', description: '每个服务、卖品做了几次、收了多少，实收前 10 名', permission: 'report.view' },
  { key: 'cards', label: '卡项报表', description: '每种卡开卡、充值、耗卡、退卡多少，结束时余额', permission: 'report.view' },
  { key: 'stored-value', label: '储值余额', description: '卡里的钱每天进多少、用多少、还剩多少，本金和赠送分开', permission: 'report.view' },
  { key: 'card-balances', label: '卡结余和到期', description: '谁的卡还剩多少次、多少钱，什么时候到期；按到期日排序', permission: 'report.view' },
  { key: 'sources', label: '新客来源', description: '新客从哪来、几个回头、花了多少；只有人数，不列顾客', permission: 'report.view' },
  { key: 'trends', label: '行业趋势', description: '小红书、抖音上本店关键词的热度在不在涨，每周一份简报', permission: 'report.view' },
  { key: 'usage', label: '使用指标', description: 'AI 草稿几成被确认、开单到结账多久、问 AI 多快有回答', permission: 'report.view' }
]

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
  if (range.granularity === 'day' && rangeLength(range) - 1 > MAX_DAY_SPAN) return dayOnly ? `最多查 ${MAX_DAY_SPAN} 天` : `按日最多查 ${MAX_DAY_SPAN} 天，长了请切到按月`
  if (range.granularity === 'month' && rangeLength(range) > MAX_MONTHS) return `按月最多查 ${MAX_MONTHS} 个月`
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
    say('来了 ')
    bold(formatGuest(f.guests))
    say(' 位顾客')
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
  if (f.newCustomers && f.topSource) say(`新客最多从「${f.topSource}」来。`)
  if (f.cardsOpened) {
    say('开卡 ')
    bold(String(f.cardsOpened))
    say(' 张。')
  }
  if (f.debtCount) {
    say('还有 ')
    bold(String(f.debtCount))
    say(' 笔挂账共 ')
    bold(yuan(f.debtAmount), 'down')
    say(' 没收回来。')
  }
  return parts
}
