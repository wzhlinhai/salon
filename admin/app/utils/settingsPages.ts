import { yuan } from './money'

// 设置页的目录、规则归哪一页、业绩比例并表、搜索和值的写法。

export interface SettingLike {
  key: string
  label: string
  hint: string
  group: string
  is_default: boolean
}

export interface SettingSection {
  key: string
  label: string
  // 不写就是人人看得到；没有权限改的人只能看。
  permission?: string | string[]
}

export interface SectionGroup { label: string, items: SettingSection[] }

// 目录按「管什么」分，不照后端分组：规则和它管的东西放一页，例如用卡规则跟着卡类型、业绩比例跟着提成。
export const SETTING_SECTIONS: SectionGroup[] = [
  {
    label: '营业',
    items: [
      { key: 'store', label: '门店' },
      { key: 'booking', label: '预约' },
      { key: 'rotation', label: '轮牌' },
      { key: 'cashier', label: '收银与售后' }
    ]
  },
  {
    label: '价目',
    items: [
      { key: 'items', label: '项目与价格', permission: 'settings.manage' },
      { key: 'card-types', label: '卡与储值' },
      { key: 'groupbuy-deals', label: '团购', permission: ['settings.manage', 'platform.browse'] }
    ]
  },
  {
    label: '员工',
    items: [
      { key: 'options', label: '岗位与级别', permission: 'staff.manage' },
      { key: 'shifts', label: '班次', permission: 'attendance.manage' },
      { key: 'commission', label: '业绩与提成' },
      { key: 'roles', label: '角色与权限', permission: 'role.manage' }
    ]
  },
  {
    label: 'AI',
    items: [
      { key: 'ai', label: 'AI 助理' },
      { key: 'ai-memory', label: 'AI 记忆' },
      { key: 'ai-skills', label: '门店流程' },
      { key: 'ai-results', label: 'AI 成效', permission: 'report.view' }
    ]
  },
  { label: '记录', items: [{ key: 'changes', label: '修改记录', permission: 'audit_log.view' }] }
]

export function visibleSections(can: (permission: string | string[]) => boolean): SectionGroup[] {
  return SETTING_SECTIONS
    .map(group => ({ ...group, items: group.items.filter(item => !item.permission || can(item.permission)) }))
    .filter(group => group.items.length)
}

export const sectionLabel = (key: string) => SETTING_SECTIONS.flatMap(g => g.items).find(s => s.key === key)?.label ?? ''

// 一项规则落在哪一页的哪一块。从上往下第一条认得的算数；后端新加、这里没认出来的落到「其他」，不会在页面上消失。
interface Place { section: string, block: string, label: string, match: (s: Pick<SettingLike, 'key' | 'group'>) => boolean }
const keys = (...list: string[]) => (s: { key: string }) => list.includes(s.key)
const inGroup = (group: string) => (s: { group: string }) => s.group === group
const PLACES: Place[] = [
  { section: 'store', block: 'hours', label: '营业时间', match: keys('business_hours', 'business_day_end') },
  { section: 'store', block: 'books', label: '补录与封账', match: keys('backfill_max_days', 'auto_seal_days') },
  { section: 'shifts', block: 'attendance', label: '迟到和早退', match: keys('attendance_grace_minutes') },
  { section: 'booking', block: 'booking', label: '预约规则', match: inGroup('booking') },
  { section: 'rotation', block: 'rotation', label: '轮牌规则', match: inGroup('rotation') },
  { section: 'cashier', block: 'channels', label: '收款方式', match: s => s.key.startsWith('collection_channel_') },
  { section: 'cashier', block: 'void', label: '撤单', match: keys('void_window_minutes') },
  { section: 'cashier', block: 'aftersale', label: '售后', match: inGroup('aftersale') },
  { section: 'cashier', block: 'receipt', label: '小票', match: inGroup('receipt') },
  { section: 'card-types', block: 'refund', label: '退卡', match: s => s.key.startsWith('card_refund_') },
  { section: 'card-types', block: 'use', label: '用卡与积分', match: inGroup('cashier') },
  { section: 'commission', block: 'payroll', label: '工资', match: keys('payroll_auto_lock_day') },
  { section: 'commission', block: 'ratios', label: '各支付方式业绩比例', match: s => isRatio(s.key) },
  { section: 'commission', block: 'performance', label: '业绩归属', match: inGroup('performance') },
  { section: 'ai', block: 'ai', label: 'AI', match: s => s.group === 'ai' || s.key === 'draft_dual_confirm' },
  { section: 'store', block: 'other', label: '其他', match: () => true }
]

export const placeOf = (s: Pick<SettingLike, 'key' | 'group'>) => PLACES.find(p => p.match(s))!

export function blockItems<T extends SettingLike>(items: T[], section: string, block: string): T[] {
  return items.filter((s) => {
    const place = placeOf(s)
    return place.section === section && place.block === block
  })
}

// 小标题已经写了「小票」「AI 直接执行」，行里就不再重复。
export const ruleLabel = (label: string) => label.replace(/^AI 直接执行：/, '').replace(/^小票(?=.)/, '')

// 只有「开」和「关」的规则，行里直接放开关，返回开和关各交什么值。
export function switchValues(s: { kind: string, options?: { value: string, label: string }[] }) {
  if (s.kind !== 'choice' || s.options?.length !== 2) return null
  const values = s.options.map(o => o.value)
  for (const [on, off] of [['on', 'off'], ['show', 'hide']] as const) if (values.includes(on) && values.includes(off)) return { on, off }
  return null
}

// 数字框清空时交出空字符串，不能用 Number 把它转为 0；非有限数转成 JSON 的 null 又会被当成恢复默认。
export function settingIntegerError(setting: { min: number, max: number }, value: unknown) {
  if (typeof value !== 'number' || !Number.isFinite(value)) return '请填写数字'
  if (!Number.isInteger(value) || value < setting.min || value > setting.max) return `请填写 ${setting.min} 到 ${setting.max} 的整数`
}

// 各支付方式业绩比例：「业绩与提成」组里这些项合成一行小表，一次改完。
export const RATIO_PREFIX = 'performance_ratio_'

export function isRatio(key: string): boolean {
  return key.startsWith(RATIO_PREFIX)
}

// 小表里的「支付方式」列：去掉名字末尾的「业绩比例」。
export function ratioName(label: string): string {
  return label.replace(/业绩比例$/, '')
}

// 按名字和说明找，不分组；空白不算输入。
export function matchSettings<T extends SettingLike>(items: T[], term: string): T[] {
  const words = term.trim()
  if (!words) return []
  return items.filter(s => s.label.includes(words) || s.hint.includes(words))
}

interface ValueShape {
  kind: string
  options?: { value: string, label: string }[]
}

// AI 分组有 30+ 项，前端按主题拆成几个安静的小节，避免一整面墙平铺难找；未归类的未来新项落到末尾「其他」，不漏项。
const AI_SUBGROUPS: { key: string, label: string, match: (key: string) => boolean }[] = [
  { key: 'digest', label: '通知与汇总', match: k => k.includes('digest') || k === 'ai_off_duty_now_redirect' },
  { key: 'handover', label: '团购与交办', match: k => k.startsWith('ai_coupon_') || k.startsWith('ai_handover_') },
  { key: 'proactive', label: '回访与工资检查', match: k => k.startsWith('ai_revisit_') || k.startsWith('ai_payroll_') },
  { key: 'direct', label: 'AI 可直接执行，无需确认', match: k => k.startsWith('ai_direct_') },
  { key: 'confirm', label: '草稿确认', match: k => k === 'draft_dual_confirm' },
  { key: 'budget', label: '费用与运行限制', match: k => k.startsWith('ai_budget_') || k.startsWith('ai_daily_cost') || k.startsWith('ai_wrap_up') || k.startsWith('ai_delegate_') || k.startsWith('ai_browse_') }
]

export function aiSettingSubgroups<T extends SettingLike>(items: T[]): { key: string, label: string, items: T[] }[] {
  const buckets = new Map<string, T[]>()
  const rest: T[] = []
  for (const item of items) {
    const group = AI_SUBGROUPS.find(g => g.match(item.key))
    if (group) {
      const list = buckets.get(group.key) ?? []
      list.push(item)
      buckets.set(group.key, list)
    } else {
      rest.push(item)
    }
  }
  const out = AI_SUBGROUPS
    .filter(g => buckets.has(g.key))
    .map(g => ({ key: g.key, label: g.label, items: buckets.get(g.key)! }))
  if (rest.length) out.push({ key: 'other', label: '其他', items: rest })
  return out
}

// 设置值在页面上的写法：时段写「开–关」，选项写选项名，其余原样。
export function settingValueText(setting: ValueShape | undefined, value: unknown): string {
  if (setting?.kind === 'time_range') {
    const r = value as { open: string, close: string }
    return `${r.open}–${r.close}`
  }
  if (setting?.kind === 'choice') {
    return setting.options?.find(o => o.value === value)?.label ?? String(value)
  }
  return String(value)
}

const CENT_BUDGET_KEYS = new Set([
  'ai_budget_store_run_cents',
  'ai_budget_staff_run_cents',
  'ai_budget_conversation_cents',
  'ai_budget_subrun_cents'
])

const INTEGER_UNITS: Record<string, string> = {
  points_per_recharge_yuan: '元',
  card_refund_fee_percent: '%',
  void_window_minutes: '分钟',
  attendance_grace_minutes: '分钟',
  rotation_half_price_below: '元',
  booking_min_lead_minutes: '分钟',
  booking_max_days_ahead: '天',
  booking_default_minutes: '分钟',
  aftersale_window_days: '天',
  backfill_max_days: '天',
  auto_seal_days: '天',
  ai_coupon_link_wait_minutes: '分钟',
  ai_handover_remind_minutes: '分钟',
  ai_handover_manager_margin_minutes: '分钟',
  ai_handover_max_reminders: '次',
  ai_revisit_lapsed_days: '天',
  ai_revisit_card_idle_days: '天',
  ai_revisit_cooldown_days: '天',
  ai_revisit_per_staff: '人',
  ai_payroll_precheck_days: '天',
  ai_daily_cost_limit_yuan: '元',
  ai_wrap_up_margin_seconds: '秒',
  ai_delegate_hint_reads: '次',
  ai_browse_daily_pages: '页'
}

// 行上写的值：带单位；按分存的写成元。
export function ruleValueText(setting: ValueShape & { key: string }, value: unknown): string {
  if (setting.kind !== 'integer') return settingValueText(setting, value)
  const n = Number(value)
  if (!Number.isFinite(n)) return settingValueText(setting, value)
  if (CENT_BUDGET_KEYS.has(setting.key)) return n === 0 ? '不限' : yuan(n / 100)
  if (setting.key === 'payroll_auto_lock_day') return `每月 ${n} 日`
  const unit = INTEGER_UNITS[setting.key]
  if (!unit) return settingValueText(setting, value)
  if (unit === '%') return `${n}%`
  if (n === 0 && setting.key === 'ai_daily_cost_limit_yuan') return '不限'
  if (setting.key === 'points_per_recharge_yuan') return n ? `每 ${n} 元积 1 分` : '不积分'
  return `${n} ${unit}`
}
