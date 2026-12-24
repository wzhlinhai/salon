import type { Locator, Page } from '@playwright/test'
import { expect } from '@playwright/test'
import { env } from './env'
import { navItems, onNavItem } from '../app/utils/nav'

export const owner = env.owner

const base = env.baseURL

export async function apiLogin(account: string, password: string): Promise<string> {
  const r = await fetch(`${base}/api/auth/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ account, password })
  })
  if (!r.ok) throw new Error(`login ${account}: ${r.status}`)
  return (await r.json()).token
}

export async function api<T = any>(token: string, op: string, body: object): Promise<T> {
  const r = await fetch(`${base}/api/ops/${op}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Authorization': `Bearer ${token}` },
    body: JSON.stringify(body)
  })
  if (!r.ok) throw new Error(`${op}: ${r.status} ${await r.text()}`)
  return r.json()
}

// 新顾客的手机号。建顾客按手机号查重：撞上别的用例的号，拿回来的就是那位顾客，用例就跟着时好时坏。
// 两个 worker 同一毫秒取 `137${Date.now()}` 会撞号，所以都从这里取：190–199 段只给这里用；第 3 位是并行序号，
// 同时跑的 worker 各用各的；后 8 位是毫秒时钟且只增不减（约 28 小时转一圈），同一进程连取不重，worker 重启后也从更晚的时刻接着取。
const phoneWorker = Number(process.env.TEST_PARALLEL_INDEX ?? 0) % 10
let lastPhone = 0
export function uniquePhone(): string {
  lastPhone = Math.max(lastPhone + 1, Date.now())
  return `19${phoneWorker}${String(lastPhone % 100_000_000).padStart(8, '0')}`
}

// 岗位等名称限 20 字，后缀用短的 base36 时间和随机数。
export function uniqueSuffix(): string {
  return Date.now().toString(36) + Math.random().toString(36).slice(2, 8)
}

// 由老板建一名有登录账号的员工。账号带时间戳，测试可以对同一个库反复运行。
export async function hire(roleName: string): Promise<{ id: string, name: string, account: string, password: string }> {
  const token = await apiLogin(owner.account, owner.password)
  const { roles } = await api<{ roles: { id: string, name: string }[] }>(token, 'list_role_options', {})
  const role = roles.find(r => r.name === roleName)
  if (!role) throw new Error(`no role ${roleName}`)
  const suffix = uniqueSuffix()
  const staff = await api<{ id: string }>(token, 'create_staff', { name: `${roleName}${suffix}`, number: suffix, role_ids: [role.id] })
  const account = `e2e-${suffix}`
  const password = `password-${suffix}`
  await api(token, 'set_staff_login', { staff_id: staff.id, login_account: account, password })
  return { id: staff.id, name: staff.name, account, password }
}

export async function login(page: Page, account: string, password: string) {
  await page.goto('/login')
  await page.getByLabel('账号').fill(account)
  await page.getByLabel('密码').fill(password)
  await page.getByRole('button', { name: '登录' }).click()
  await page.getByTestId('home-greeting').waitFor()
}

// 底栏切到一个区域。
export async function openArea(page: Page, area: string) {
  const link = page.getByTestId('area-nav').getByRole('link', { name: area, exact: true })
  await link.click()
  await expect(link).toHaveAttribute('aria-current', 'true')
}

// 看得到的导航项：把底栏每个区域点开一遍，按顶条的顺序列出；规则看目录，只有一页的区域没有顶条，就是打开的这页。
export async function navLabels(page: Page): Promise<string[]> {
  const labels: string[] = []
  const areas = await page.getByTestId('area-nav').getByRole('link').allTextContents()
  for (const area of areas) {
    await openArea(page, area.trim())
    const strip = page.getByTestId('page-nav')
    const names = area.trim() === '规则' ? page.getByTestId('rules-list').locator('[data-nav-label]') : strip.locator('[data-nav-label]')
    if (area.trim() === '规则') await names.first().waitFor()
    const found = await names.allTextContents()
    if (!found.length) found.push(navItems.find(item => onNavItem(item.to, new URL(page.url()).pathname))!.label)
    labels.push(...found.map(s => s.trim()))
  }
  return labels
}

// 看一天的页（预约、单据、日结）：等页面定下日子，点大日期打一个新的。
export const shownDay = (page: Page) => page.locator('h2[data-day]')

export async function showDay(page: Page, day: string) {
  await page.getByTestId('day-picker').click()
  const box = page.getByRole('textbox', { name: /^(营业日|日结日期)$/ })
  await box.fill(day)
  await box.press('Enter')
  await expect(shownDay(page)).toHaveAttribute('data-day', day)
  await expect(box).toHaveCount(0)
}

// 看一个月的页（考勤、工资表、团购对账）：点标题行的月份打一个新的。
export const shownMonth = (page: Page) => page.getByTestId('month-picker')

export async function showMonth(page: Page, month: string) {
  await shownMonth(page).click()
  const box = page.getByRole('textbox', { name: /^(月份|结算月)$/ })
  await box.fill(month)
  await box.press('Enter')
  await expect(shownMonth(page)).toHaveAttribute('data-month', month)
  await expect(box).toHaveCount(0)
}

export function cash(amount: string) {
  return [{ method: 'cash', amount }]
}

// 收进 ··· 菜单的操作：先点开菜单（trigger），再点菜单项。
export async function menuAction(page: Page, trigger: Locator, name: string) {
  await trigger.click()
  await page.getByRole('menuitem', { name, exact: true }).click()
}

// 顾客档案里卡的操作（充值以外都在卡面右上角的 ··· 里）。卡的明细从右侧滑出、盖着右栏，开着就先关掉。
export async function cardAction(page: Page, card: Locator, name: string) {
  const history = page.getByTestId('card-history')
  if (await history.count()) {
    await page.keyboard.press('Escape')
    await expect(history).toHaveCount(0)
  }
  await menuAction(page, card.getByRole('button', { name: / 的操作$/ }), name)
}

// 顾客档案页头的 ··· 菜单。
export async function customerAction(page: Page, name: string) {
  await menuAction(page, page.getByRole('button', { name: '顾客操作', exact: true }), name)
}
