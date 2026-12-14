import type { components } from '~/utils/api'

export type PageContext = components['schemas']['PageContext']

export interface QuickStarter {
  label: string
  icon: string
  prefix?: string
  hint?: string
  ask?: string
}

const PAGE = /^[\p{Script=Han}A-Za-z0-9·]{1,20}$/u
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const DATE = /^\d{4}-\d{2}-\d{2}$/

// 只留格式对的部分：后端按格式拒掉整句话，宁可少带也不能让员工发不出去。
// 种类和编号要一起给才带；什么都没剩就不带。
export function cleanPageContext(ctx: PageContext | undefined): PageContext | undefined {
  if (!ctx) return undefined
  const out: PageContext = {}
  if (ctx.page && PAGE.test(ctx.page)) out.page = ctx.page
  if (ctx.kind && ctx.id && UUID.test(ctx.id)) {
    out.kind = ctx.kind
    out.id = ctx.id
  }
  if (ctx.date && DATE.test(ctx.date)) out.date = ctx.date
  return Object.keys(out).length ? out : undefined
}

function pickAllowed(items: Array<QuickStarter | false>): QuickStarter[] {
  return items.filter((item): item is QuickStarter => !!item)
}

function defaultStarters(can: (permission: string) => boolean): QuickStarter[] {
  return pickAllowed([
    can('order.create') && { label: '开单', icon: 'i-lucide-receipt-text', prefix: '开单：', hint: '说顾客、项目和做的人，比如「陈女士 剪发 小王做」' },
    can('booking.manage') && { label: '预约', icon: 'i-lucide-calendar-plus', prefix: '预约：', hint: '说顾客、时间和项目，比如「陈女士 明天下午 3 点 剪发」' },
    can('card.sell') && { label: '会员卡充值', icon: 'i-lucide-credit-card', prefix: '充值：', hint: '说顾客和金额，比如「陈女士 充 1000」' },
    can('report.view') && { label: '今天收了多少', icon: 'i-lucide-chart-column', ask: '今天实收多少？按付款方式分开说' }
  ])
}

// 按当前页面上下文和员工权限给出「问 AI」快捷入口；当前页无专属建议或无权限时退回常用入口。
export function contextualStarters(
  ctx: PageContext | undefined,
  routePath: string,
  can: (permission: string) => boolean
): QuickStarter[] {
  const isCustomer = ctx?.kind === 'customer' || /^\/customers\/[^/]+$/.test(routePath)
  if (isCustomer) {
    const list = pickAllowed([
      can('customer.view') && { label: '总结她上次配方和偏好', icon: 'i-lucide-file-text', ask: '总结这位顾客上次做的项目、配方和偏好' },
      can('booking.manage') && { label: '帮她预约', icon: 'i-lucide-calendar-plus', prefix: '帮这位顾客预约：', hint: '说时间和项目，比如「明天下午 3 点 剪发」' },
      can('customer.view') && { label: '查看卡余额', icon: 'i-lucide-credit-card', ask: '查看这位顾客的会员卡余额和剩余次数' }
    ])
    if (list.length) return list
  }

  const isCashier = ctx?.page === '收银台' || routePath === '/cashier'
  if (isCashier) {
    const list = pickAllowed([
      can('order.create') && { label: '帮这张单选最优结账方式', icon: 'i-lucide-wallet', ask: '帮当前这张单看看最合适的结账方式和可用卡券' },
      can('order.create') && { label: '开单', icon: 'i-lucide-receipt-text', prefix: '开单：', hint: '说顾客、项目和做的人，比如「陈女士 剪发 小王做」' },
      can('report.view') && { label: '今天收了多少', icon: 'i-lucide-chart-column', ask: '今天实收多少？按付款方式分开说' }
    ])
    if (list.length) return list
  }

  const isBookings = ctx?.page === '预约看板' || routePath === '/bookings'
  if (isBookings) {
    const list = pickAllowed([
      can('booking.manage') && { label: '查今天冲突和空档', icon: 'i-lucide-calendar-clock', ask: '查一下今天预约有没有撞时间，以及各发型师的空档' },
      can('booking.manage') && { label: '预约', icon: 'i-lucide-calendar-plus', prefix: '预约：', hint: '说顾客、时间和项目，比如「陈女士 明天下午 3 点 剪发」' },
      can('booking.manage') && { label: '今天还有几位没到', icon: 'i-lucide-clock', ask: '今天预约里还有哪几位顾客还没到店？' }
    ])
    if (list.length) return list
  }

  const isClosing = ctx?.page === '日结' || routePath === '/closing'
  if (isClosing) {
    const list = pickAllowed([
      can('closing.daily') && { label: '核对今日异常单据', icon: 'i-lucide-calculator', ask: '帮我核对今天有没有异常单据、未结单或未关联团购券' },
      can('report.view') && { label: '今天收了多少', icon: 'i-lucide-chart-column', ask: '今天实收多少？按付款方式分开说' }
    ])
    if (list.length) return list
  }

  const isReports = routePath === '/reports' || routePath.startsWith('/reports/')
  if (isReports) {
    const list = pickAllowed([
      can('report.view') && { label: '对比本周和上周营收', icon: 'i-lucide-trending-up', ask: '对比一下本周和上周的营收和客单价变化' },
      can('report.view') && { label: '哪些项目卖得最好', icon: 'i-lucide-chart-column', ask: '最近一个月哪些服务项目做得最多、营收最高？' }
    ])
    if (list.length) return list
  }

  return defaultStarters(can)
}
