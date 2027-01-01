import type { components } from '~/utils/api'

export type PageContext = components['schemas']['PageContext']

export interface QuickStarter {
  label: string
  icon: string
  prefix?: string
  hint?: string
  ask?: string
}

// 全屏「问 AI」输入框下面的一类，选中后列出这一类能说的话。
export interface StarterGroup {
  label: string
  icon: string
  items: QuickStarter[]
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
    can('order.create') && { label: '开单', icon: 'i-lucide-receipt-text', prefix: '开单：', hint: '输入顾客、项目和服务人员，例如「陈女士 剪发 小王」' },
    can('booking.manage') && { label: '预约', icon: 'i-lucide-calendar-plus', prefix: '预约：', hint: '输入顾客、时间和项目，例如「陈女士 明天下午 3 点 剪发」' },
    can('card.sell') && { label: '会员卡充值', icon: 'i-lucide-credit-card', prefix: '充值：', hint: '输入顾客和金额，例如「陈女士 充 1000」' },
    can('report.view') && { label: '今日实收', icon: 'i-lucide-chart-column', ask: '查询今日实收，按付款方式列出' }
  ])
}

// 当前页面专属的建议；没有专属的或没权限时是空的。
function pageStarters(
  ctx: PageContext | undefined,
  routePath: string,
  can: (permission: string) => boolean
): QuickStarter[] {
  const isCustomer = ctx?.kind === 'customer' || /^\/customers\/[^/]+$/.test(routePath)
  if (isCustomer) {
    const list = pickAllowed([
      can('customer.view') && { label: '上次配方与偏好', icon: 'i-lucide-file-text', ask: '总结该顾客上次的服务项目、配方和偏好' },
      can('booking.manage') && { label: '为该顾客预约', icon: 'i-lucide-calendar-plus', prefix: '为该顾客预约：', hint: '输入时间和项目，例如「明天下午 3 点 剪发」' },
      can('customer.view') && { label: '查看卡余额', icon: 'i-lucide-credit-card', ask: '查询该顾客的会员卡余额和剩余次数' }
    ])
    if (list.length) return list
  }

  const isCashier = ctx?.page === '收银台' || (routePath === '/cashier' && ctx?.page !== '日结')
  if (isCashier) {
    const list = pickAllowed([
      can('order.create') && { label: '本单最优结账方式', icon: 'i-lucide-wallet', ask: '查询当前订单的最优结账方式和可用卡券' },
      can('order.create') && { label: '开单', icon: 'i-lucide-receipt-text', prefix: '开单：', hint: '输入顾客、项目和服务人员，例如「陈女士 剪发 小王」' },
      can('report.view') && { label: '今日实收', icon: 'i-lucide-chart-column', ask: '查询今日实收，按付款方式列出' }
    ])
    if (list.length) return list
  }

  const isBookings = ctx?.page === '预约看板' || routePath === '/bookings'
  if (isBookings) {
    const list = pickAllowed([
      can('booking.manage') && { label: '今日预约冲突与空档', icon: 'i-lucide-calendar-clock', ask: '查询今日预约冲突，以及各发型师的空档' },
      can('booking.manage') && { label: '预约', icon: 'i-lucide-calendar-plus', prefix: '预约：', hint: '输入顾客、时间和项目，例如「陈女士 明天下午 3 点 剪发」' },
      can('booking.manage') && { label: '今日未到店预约', icon: 'i-lucide-clock', ask: '查询今日未到店的预约顾客' }
    ])
    if (list.length) return list
  }

  const isClosing = ctx?.page === '日结'
  if (isClosing) {
    const list = pickAllowed([
      can('closing.daily') && { label: '核对今日异常单据', icon: 'i-lucide-calculator', ask: '核对今日异常单据、未结订单和未关联团购券' },
      can('report.view') && { label: '今日实收', icon: 'i-lucide-chart-column', ask: '查询今日实收，按付款方式列出' }
    ])
    if (list.length) return list
  }

  const isReports = routePath === '/reports' || routePath.startsWith('/reports/')
  if (isReports) {
    const list = pickAllowed([
      can('report.view') && { label: '本周与上周营收对比', icon: 'i-lucide-trending-up', ask: '对比本周与上周的营收和客单价' },
      can('report.view') && { label: '畅销项目', icon: 'i-lucide-chart-column', ask: '查询近一个月服务次数和营收最高的项目' }
    ])
    if (list.length) return list
  }

  return []
}

// 按当前页面上下文和员工权限给出「问 AI」快捷入口；当前页无专属建议或无权限时退回常用入口。
export function contextualStarters(
  ctx: PageContext | undefined,
  routePath: string,
  can: (permission: string) => boolean
): QuickStarter[] {
  const list = pageStarters(ctx, routePath, can)
  return list.length ? list : defaultStarters(can)
}

// 全屏时按类分开列：当前页有专属建议就排第一类，其余固定；没权限的话不列，一类全没权限就不出这一类。
export function starterGroups(
  ctx: PageContext | undefined,
  routePath: string,
  can: (permission: string) => boolean
): StarterGroup[] {
  const groups: StarterGroup[] = [
    { label: '当前页面', icon: 'i-lucide-panel-top', items: pageStarters(ctx, routePath, can) },
    { label: '开单', icon: 'i-lucide-receipt-text', items: pickAllowed([
      can('order.create') && { label: '给顾客开单', icon: 'i-lucide-scissors', prefix: '开单：', hint: '输入顾客、项目和服务人员，例如「陈女士 剪发 小王」' },
      can('order.create') && { label: '照手写单开单', icon: 'i-lucide-image', prefix: '照图片里的单子开单', hint: '点「＋」加上手写单的照片，再发送' },
      can('order.create') && { label: '用团购券开单', icon: 'i-lucide-ticket', prefix: '用团购券开单：', hint: '先验好券，再输入平台、顾客和服务人员，例如「美团 陈女士 小王」' }
    ]) },
    { label: '预约', icon: 'i-lucide-calendar-plus', items: pickAllowed([
      can('booking.manage') && { label: '新建预约', icon: 'i-lucide-calendar-plus', prefix: '预约：', hint: '输入顾客、时间和项目，例如「陈女士 明天下午 3 点 剪发」' },
      can('booking.manage') && { label: '改约或取消', icon: 'i-lucide-calendar-sync', prefix: '改约：', hint: '输入顾客和新的时间；要取消就写「取消」和原因' },
      can('booking.manage') && { label: '查询今日空档', icon: 'i-lucide-calendar-clock', ask: '查询今日预约冲突，以及各发型师的空档' },
      can('booking.manage') && { label: '查询今日未到店的预约', icon: 'i-lucide-clock', ask: '查询今日未到店的预约顾客' }
    ]) },
    { label: '会员', icon: 'i-lucide-credit-card', items: pickAllowed([
      can('card.sell') && { label: '会员卡充值', icon: 'i-lucide-credit-card', prefix: '充值：', hint: '输入顾客和金额，例如「陈女士 充 1000」' },
      can('customer.view') && { label: '查询卡余额和剩余次数', icon: 'i-lucide-wallet', prefix: '查询卡余额和剩余次数：', hint: '输入顾客姓名或手机号' },
      can('customer.view') && { label: '查询上次做的项目和配方', icon: 'i-lucide-file-text', prefix: '查询上次的项目和配方：', hint: '输入顾客姓名或手机号' },
      can('customer.view') && can('customer.assign') && { label: '列出该回访的顾客', icon: 'i-lucide-phone', ask: '列出现在该回访的顾客和原因' }
    ]) },
    { label: '经营', icon: 'i-lucide-chart-column', items: pickAllowed([
      can('report.view') && { label: '查询今日实收', icon: 'i-lucide-banknote', ask: '查询今日实收，按付款方式列出' },
      can('report.view') && { label: '对比本周与上周的营收', icon: 'i-lucide-trending-up', ask: '对比本周与上周的营收和客单价' },
      can('report.view') && { label: '列出近一个月的畅销项目', icon: 'i-lucide-chart-column', ask: '查询近一个月服务次数和营收最高的项目' },
      can('report.view') && { label: '分析营业额下滑的原因', icon: 'i-lucide-search', ask: '对比近 30 天和之前 30 天的营业额，分析下滑的原因' }
    ]) },
    { label: '定时任务', icon: 'i-lucide-alarm-clock', items: pickAllowed([
      can('report.view') && { label: '每天报昨天的营业额', icon: 'i-lucide-banknote', prefix: '每天早上 9 点报昨天的营业额', hint: '可以改时间和内容，再发送' },
      can('booking.manage') && { label: '每天列出当天的预约', icon: 'i-lucide-calendar-days', prefix: '每天早上 9 点列出当天的预约', hint: '可以改时间和内容，再发送' },
      can('closing.daily') && { label: '每晚提醒我日结', icon: 'i-lucide-calculator', prefix: '每天晚上 9 点半提醒我日结', hint: '可以改时间和内容，再发送' }
    ]) }
  ]
  return groups.filter(group => group.items.length)
}
