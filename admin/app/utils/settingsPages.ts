// 门店设置页的分组目录、改过几项、业绩比例并表和搜索（工单 #425）。分组和顺序由后端目录给，这里只在前后加上页面自己的几组。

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
}

// 门店名排第一，顾客来源和修改记录排在后端分组之后；修改记录只给能看修改记录的人。
export function settingSections(groups: { key: string, label: string }[], canViewChanges: boolean, canBrowse: boolean, canViewTrends = false): SettingSection[] {
  return [
    { key: 'store', label: '门店' },
    ...groups.map(g => ({ key: g.key, label: g.label })),
    { key: 'sources', label: '顾客来源' },
    // 行业趋势的关键词表和公众号名单（#641）：看得到趋势报表（report.view）的人才看得到名单。
    ...(canViewTrends ? [{ key: 'trends', label: '行业趋势' }] : []),
    // 连接美团、点评商家后台（#559）：只给有 platform.browse 的人。
    ...(canBrowse ? [{ key: 'platforms', label: '商家后台' }] : []),
    ...(canViewChanges ? [{ key: 'changes', label: '修改记录' }] : [])
  ]
}

// 地址里的组不存在时回第一组。
export function currentSection(sections: SettingSection[], wanted: string | undefined): SettingSection | undefined {
  return sections.find(s => s.key === wanted) ?? sections[0]
}

// 改过几项：这一天执行的不是系统默认做法的项数。
export function changedCount(items: SettingLike[]): number {
  return items.filter(s => !s.is_default).length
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
  { key: 'direct', label: 'AI 直接执行', match: k => k.startsWith('ai_direct_') },
  { key: 'budget', label: '预算与运行限制', match: k => k.startsWith('ai_budget_') || k.startsWith('ai_daily_cost') || k.startsWith('ai_wrap_up') || k.startsWith('ai_delegate_') || k.startsWith('ai_browse_') }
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
