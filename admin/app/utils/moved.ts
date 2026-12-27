import type { LocationQuery } from 'vue-router'

// 旧网址并到了哪里：收藏的链接、AI 提醒里带的地址照样能打开。查询参数原样带过去。
const SETTINGS_PAGES = ['items', 'card-types', 'groupbuy-deals', 'commission', 'options', 'roles', 'ai-memory']
// 设置页以前的分组并到了哪一页。
const RENAMED: Record<string, string> = {
  business: 'store',
  sources: 'store',
  trends: '',
  aftersale: 'cashier',
  receipt: 'cashier',
  performance: 'commission',
  platforms: 'groupbuy-deals'
}
const REPORT_SECTIONS: Record<string, string> = {
  'business': '',
  'items': 'items',
  'sources': 'sources',
  'cards': 'cards',
  'stored-value': 'cards',
  'card-balances': 'cards',
  'debts': 'debts'
}

// 已经重做好的页面。只有目标页在这里，旧网址才转过去；没重做的旧页面照常打开。
export const REBUILT: string[] = ['/', '/staff', '/reports', '/cashier', '/settings']

export interface Moved { path: string, query: LocationQuery, hash?: string }

export function movedTo(path: string, query: LocationQuery = {}): Moved | null {
  const clean = path.length > 1 ? path.replace(/\/+$/, '') : path
  switch (clean) {
    case '/rotation':
      return { path: '/', query: {} }
    case '/inbox':
    case '/drafts':
    case '/reminders':
      return { path: '/', query: {}, hash: '#inbox' }
    case '/orders':
      return { path: '/cashier', query: query.date ? { date: query.date } : {} }
    case '/closing':
      return { path: '/cashier', query: { ...(query.date ? { date: query.date } : {}), view: 'close' } }
    case '/aftersales':
      return query.order ? { path: '/cashier', query: { aftersale: query.order } } : { path: '/cashier', query: {}, hash: '#aftersales' }
    case '/attendance':
      return query.tab === 'shifts' ? { path: '/settings/shifts', query: {} } : { path: '/staff', query: {} }
    case '/payroll':
    case '/reports/staff':
    case '/reports/wages':
      return { path: '/staff', query: {} }
    case '/groupbuy-month':
      return { path: '/reports', query, hash: '#groupbuy' }
    case '/rules':
    case '/ai-runs':
      return { path: '/settings', query: {} }
  }
  const renamed = clean.startsWith('/settings/') ? RENAMED[clean.slice('/settings/'.length)] : undefined
  if (renamed !== undefined) return { path: renamed ? `/settings/${renamed}` : '/settings', query }
  const [, first, second] = clean.split('/')
  if (first && !second && SETTINGS_PAGES.includes(first)) return { path: `/settings/${first}`, query }
  if (first === 'reports' && second) {
    const hash = REPORT_SECTIONS[second]
    return { path: '/reports', query, hash: hash ? `#${hash}` : undefined }
  }
  return null
}

// 目标页还没重做时不转，免得旧功能找不到。
export function redirectFor(path: string, query: LocationQuery = {}, rebuilt = REBUILT): Moved | null {
  const moved = movedTo(path, query)
  return moved && rebuilt.includes(`/${moved.path.split('/')[1]}`) ? moved : null
}
