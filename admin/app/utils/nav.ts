// 报表入口：有其中任一权限就能进，里面按每张报表各自的权限列出（发型师有 performance.view，只看得到员工业绩）。
export const REPORT_PERMISSIONS = ['report.view', 'performance.view']

export type NavArea = '今天' | '顾客' | '生意' | '规则'

export interface NavItem {
  label: string
  icon: string
  to: string
  permission: string | string[]
  area: NavArea
  // 规则目录（/rules）里的一句说明，只有「规则」区的写。
  about?: string
}

// 四个区域（底栏）。今天是站着用的，生意是店长每天看的，规则是偶尔改一次的；点区域到它的第一页，规则到目录页。
export const NAV_AREAS: NavArea[] = ['今天', '顾客', '生意', '规则']
// 手机底栏每格一个图标；规则不在手机底栏上，用在右上角菜单里。
export const AREA_ICONS: Record<NavArea, string> = { 今天: 'i-lucide-calendar-clock', 顾客: 'i-lucide-user', 生意: 'i-lucide-chart-column', 规则: 'i-lucide-sliders-horizontal' }
export const RULES_PATH = '/rules'

// 导航项。permission 为空表示登录即可见。同一区域的排在一起，顶上那条按这个顺序列。
export const navItems: NavItem[] = [
  { label: '今天', icon: 'i-lucide-house', to: '/', permission: '', area: '今天' },
  { label: '收银', icon: 'i-lucide-receipt', to: '/cashier', permission: 'order.create', area: '今天' },
  { label: '预约', icon: 'i-lucide-calendar', to: '/bookings', permission: 'booking.manage', area: '今天' },
  { label: '轮牌', icon: 'i-lucide-list-ordered', to: '/rotation', permission: 'queue.view', area: '今天' },
  { label: '单据', icon: 'i-lucide-scroll-text', to: '/orders', permission: 'order.create', area: '今天' },
  { label: '顾客', icon: 'i-lucide-user', to: '/customers', permission: 'customer.view', area: '顾客' },
  { label: '报表', icon: 'i-lucide-chart-column', to: '/reports', permission: REPORT_PERMISSIONS, area: '生意' },
  { label: '日结', icon: 'i-lucide-calculator', to: '/closing', permission: 'closing.daily', area: '生意' },
  { label: '售后', icon: 'i-lucide-undo-2', to: '/aftersales', permission: 'aftersales.manage', area: '生意' },
  { label: '团购对账', icon: 'i-lucide-file-check', to: '/groupbuy-month', permission: 'report.view', area: '生意' },
  { label: '考勤', icon: 'i-lucide-clock', to: '/attendance', permission: 'attendance.manage', area: '生意' },
  { label: '工资表', icon: 'i-lucide-wallet', to: '/payroll', permission: 'payroll.manage', area: '生意' },
  { label: '项目与价格', icon: 'i-lucide-scissors', to: '/items', permission: 'settings.manage', area: '规则', about: '做什么、多少钱、做多久' },
  { label: '卡类型', icon: 'i-lucide-credit-card', to: '/card-types', permission: 'settings.manage', area: '规则', about: '储值卡、次卡怎么卖、怎么扣' },
  { label: '团购商品', icon: 'i-lucide-ticket', to: '/groupbuy-deals', permission: 'settings.manage', area: '规则', about: '平台上的券对应店里哪个项目' },
  { label: '员工', icon: 'i-lucide-users', to: '/staff', permission: 'staff.manage', area: '规则', about: '谁在店里、用哪个账号' },
  { label: '提成规则', icon: 'i-lucide-percent', to: '/commission', permission: 'settings.manage', area: '规则', about: '做一单分多少' },
  { label: '级别与岗位', icon: 'i-lucide-layers', to: '/options', permission: 'staff.manage', area: '规则', about: '总监、助理这些叫法和档位' },
  { label: '角色与权限', icon: 'i-lucide-shield', to: '/roles', permission: 'role.manage', area: '规则', about: '谁能看、谁能改' },
  { label: '门店设置', icon: 'i-lucide-settings', to: '/settings', permission: '', area: '规则', about: '店名、营业时间和各种开关' },
  { label: 'AI 记忆', icon: 'i-lucide-brain', to: '/ai-memory', permission: '', area: '规则', about: 'AI 记住了店里哪些事' },
  { label: 'AI 运行记录', icon: 'i-lucide-history', to: '/ai-runs', permission: '', area: '规则', about: 'AI 做过什么、怎么做的' }
]

export function onNavItem(to: string, path: string) {
  return to === '/' ? path === '/' : path === to || path.startsWith(`${to}/`)
}

// 这一页归哪个区域；待处理、无权限这类不属于任何区域的是 null。
export function navAreaOf(path: string): NavArea | null {
  if (path === RULES_PATH) return '规则'
  return navItems.find(item => onNavItem(item.to, path))?.area ?? null
}

// 待处理（待确认的草稿和 AI 提醒）在底栏和搜索里用同一个图标。
export const INBOX_ICON = 'i-lucide-inbox'
