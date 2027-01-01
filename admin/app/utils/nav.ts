export interface NavItem {
  label: string
  icon: string
  to: string
  permission: string | string[]
  // 并进这一页的旧页面叫什么：全局搜索里输旧名字也能到，to 写旧网址，并过去以后由 movedTo 转到新位置。
  also?: { label: string, to: string, permission?: string | string[] }[]
}

// 员工页谁能进：管人、管考勤、管工资、看业绩的，进去后每列按各自的权限显示。
export const STAFF_PERMISSIONS = ['staff.manage', 'attendance.manage', 'payroll.manage', 'performance.view']
export const CASHIER_PERMISSIONS = ['order.create', 'closing.daily', 'aftersales.manage']

// 七个入口，按店长一天的工作分：现在店里怎样、接下来谁来、收钱、这位客人、这位员工、这个月生意、怎么定规矩。
// permission 为空表示登录即可见。
export const navItems: NavItem[] = [
  { label: '今天', icon: 'i-lucide-house', to: '/', permission: '', also: [{ label: '待处理', to: '/inbox' }, { label: '轮牌', to: '/rotation', permission: 'queue.view' }] },
  { label: '预约', icon: 'i-lucide-calendar', to: '/bookings', permission: 'booking.manage' },
  {
    label: '收银',
    icon: 'i-lucide-receipt',
    to: '/cashier',
    permission: CASHIER_PERMISSIONS,
    also: [
      { label: '日结', to: '/closing', permission: 'closing.daily' },
      { label: '单据', to: '/orders', permission: 'order.create' },
      { label: '售后', to: '/aftersales', permission: 'aftersales.manage' }
    ]
  },
  { label: '顾客', icon: 'i-lucide-user', to: '/customers', permission: 'customer.view' },
  {
    label: '员工',
    icon: 'i-lucide-users',
    to: '/staff',
    permission: STAFF_PERMISSIONS,
    also: [{ label: '考勤', to: '/attendance', permission: 'attendance.manage' }, { label: '工资表', to: '/payroll', permission: 'payroll.manage' }]
  },
  {
    label: '经营',
    icon: 'i-lucide-chart-column',
    to: '/reports',
    permission: 'report.view',
    also: [
      { label: '营业报表', to: '/reports/business' },
      { label: '项目报表', to: '/reports/items' },
      { label: '卡与储值', to: '/reports/card-balances' },
      { label: '团购对账', to: '/groupbuy-month' }
    ]
  },
  {
    label: '设置',
    icon: 'i-lucide-settings',
    to: '/settings',
    permission: '',
    also: [
      { label: '项目与价格', to: '/settings/items', permission: 'settings.manage' },
      { label: '卡与储值', to: '/settings/card-types', permission: 'settings.manage' },
      { label: '团购', to: '/settings/groupbuy-deals', permission: 'settings.manage' },
      { label: '业绩与提成', to: '/settings/commission', permission: 'settings.manage' },
      { label: '岗位与级别', to: '/settings/options', permission: 'staff.manage' },
      { label: '班次', to: '/settings/shifts', permission: 'attendance.manage' },
      { label: '角色与权限', to: '/settings/roles', permission: 'role.manage' },
      { label: 'AI 记忆', to: '/settings/ai-memory' },
      { label: '门店流程', to: '/settings/ai-skills' },
      { label: 'AI 成效', to: '/settings/ai-results', permission: 'report.view' }
    ]
  }
]

// 手机底栏放得下的入口数，正中间是问 AI；其余的进右上角菜单。
export const PHONE_TABS = 4

export function onNavItem(to: string, path: string) {
  return to === '/' ? path === '/' : path === to || path.startsWith(`${to}/`)
}

// 只看得到自己业绩的人（发型师）：员工这一项就是自己那一页。
export function navFor(can: (permission: string | string[]) => boolean, onlySelf: boolean): NavItem[] {
  return navItems
    .filter(item => !item.permission || can(item.permission))
    .map(item => item.to === '/staff' && onlySelf ? { ...item, label: '我的业绩', icon: 'i-lucide-chart-column', also: undefined } : item)
}
