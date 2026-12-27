import type { Locator, Page, Request, Route } from '@playwright/test'
import { expect } from '@playwright/test'
import { hire, login, owner } from '../helpers'

export async function loginAs(page: Page, user: { account: string, password: string }, path?: string) {
  // 收银页进行中的单先列 8 张；用例并行时单子很多，看到「展开全部」就展开，要找的那张才在。
  // 这时页面可能正好切走，按钮不在了就算了，不能一直等。
  await page.addLocatorHandler(page.locator('[data-testid="open-orders-toggle"][aria-expanded="false"]'), toggle => toggle.dispatchEvent('click', undefined, { timeout: 1000 }).catch(() => {}), { noWaitAfter: true })
  await login(page, user.account, user.password)
  if (path) await page.goto(path)
}

export function loginOwner(page: Page, path?: string) {
  return loginAs(page, owner, path)
}

export async function loginRole(page: Page, roleName: string, path?: string) {
  const user = await hire(roleName)
  await loginAs(page, user, path)
  return user
}

// 在页面内退出并换人登录，不整页刷新。
export async function switchUser(page: Page, account: string, password: string) {
  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '退出登录' }).click()
  await expect(page).toHaveURL(/\/login$/)
  await page.getByLabel('账号').fill(account)
  await page.getByLabel('密码').fill(password)
  await page.getByRole('button', { name: '登录' }).click()
  await page.getByTestId('home-greeting').waitFor()
}

export async function choose(page: Page, scope: Page | Locator, label: string, option: string | RegExp) {
  await scope.getByRole('combobox', { name: label, exact: true }).click()
  await page.getByRole('option', typeof option === 'string' ? { name: option, exact: true } : { name: option }).click()
}

export async function expectTexts(locator: Locator, ...texts: (string | RegExp)[]) {
  for (const text of texts) await expect(locator).toContainText(text)
}

export async function pickItem(dialog: Locator, itemName: string) {
  const picker = dialog.getByTestId('item-picker')
  const option = picker.getByRole('checkbox', { name: new RegExp(itemName) })
  await expect(picker.getByRole('checkbox').first()).toBeVisible()
  // 项目不超过 6 个时全摆着，没有搜索框。
  const search = picker.getByLabel('搜索项目')
  if (await search.count()) await search.fill(itemName)
  await option.click()
  await expect(option).toBeChecked()
  await expect(dialog.locator(`[data-testid="order-item-row"][data-item="${itemName}"]`)).toBeVisible()
}

// 收银台不替人选收款方式：先点一种，再点结账。
export async function payWith(scope: Page | Locator, method = '现金') {
  await scope.getByTestId('sale-payments').getByRole('radio', { name: method, exact: true }).click()
  await scope.getByTestId('checkout').click()
}

export async function stubPrint(page: Page) {
  await page.addInitScript(() => {
    window.print = () => {}
  })
}

export function deferred() {
  let resolve!: () => void
  const promise = new Promise<void>((r) => {
    resolve = r
  })
  return { promise, resolve }
}

export interface HoldOpOptions {
  times?: number
  once?: boolean
  match?: (body: Record<string, unknown>, route: Route) => boolean
  afterFetch?: boolean
  reply?: { status?: number, json?: object, body?: string, contentType?: string }
  abort?: boolean | string
}

// 登录后的页面一直开着收件箱推送长连接，`waitForLoadState('networkidle')` 永远等不到；
// 这里自己数在途请求（不算那条长连接），idle() 等它们都回来、再过一帧仍没有新请求才返回。要在触发请求的动作之前调用。
export function trackRequests(page: Page) {
  const pending = new Set<Request>()
  page.on('request', (r) => {
    if (!r.url().includes('/api/ai/inbox/stream')) pending.add(r)
  })
  const settled = (r: Request) => void pending.delete(r)
  page.on('requestfinished', settled)
  page.on('requestfailed', settled)
  // 跳转会掐掉旧页面还在路上的请求，浏览器不一定为它们发完成或失败事件。
  page.on('framenavigated', (frame) => {
    if (frame === page.mainFrame()) pending.clear()
  })
  return {
    async idle() {
      await expect.poll(() => [...pending].map(r => r.url())).toEqual([])
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
      await expect.poll(() => [...pending].map(r => r.url())).toEqual([])
    }
  }
}

// 扣住指定业务操作的请求或响应，由调用方决定放行时机。
export async function holdOp(page: Page, operation: string, opts: HoldOpOptions = {}) {
  const ready = deferred()
  const gate = deferred()
  const afterFetch = opts.afterFetch ?? true
  let matched = false
  await page.route(`**/api/ops/${operation}`, async (route) => {
    if (opts.once && matched) {
      await route.continue()
      return
    }
    if (opts.match && !opts.match((route.request().postDataJSON() ?? {}) as Record<string, unknown>, route)) {
      await route.continue()
      return
    }
    matched = true
    if (opts.reply || opts.abort || !afterFetch) {
      ready.resolve()
      await gate.promise
      if (opts.reply) await route.fulfill(opts.reply)
      else if (opts.abort) await route.abort(typeof opts.abort === 'string' ? opts.abort : undefined)
      else await route.continue()
      return
    }
    const response = await route.fetch()
    ready.resolve()
    await gate.promise
    await route.fulfill({ response })
  }, opts.times ? { times: opts.times } : undefined)
  return { ready: ready.promise, release: () => gate.resolve() }
}

// 放行被扣住的旧响应并等待回调执行完毕，用于验证旧响应被前端丢弃。
export async function releaseStale(page: Page, operation: string | undefined, gate: { release: () => void }, match?: (body: Record<string, unknown>) => unknown) {
  const response = operation
    ? page.waitForResponse(r => r.url().endsWith(`/api/ops/${operation}`) && (!match || Boolean(match((r.request().postDataJSON() ?? {}) as Record<string, unknown>))))
    : undefined
  gate.release()
  if (response) await (await response).finished()
  // eslint-disable-next-line no-restricted-syntax -- 丢弃旧响应没有可观察的状态变化，等待页面回调执行完毕后再断言。
  await page.waitForTimeout(500)
}

export function abortOnce(page: Page, operation: string, errorCode?: string) {
  return page.route(`**/api/ops/${operation}`, route => route.abort(errorCode), { times: 1 })
}

export function pushRoute(page: Page, path: string) {
  return page.evaluate((next) => {
    window.history.pushState({}, '', next)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }, path)
}

export function addDays(isoDate: string, days: number): string {
  const [year, month, day] = isoDate.split('-').map(Number)
  return new Date(Date.UTC(year!, month! - 1, day! + days)).toISOString().slice(0, 10)
}

export function previousMonth(month: string): string {
  const [year, m] = month.split('-').map(Number)
  return m === 1 ? `${year! - 1}-12` : `${year}-${String(m! - 1).padStart(2, '0')}`
}

// 拼音选字时按的回车，两种浏览器各派发一次：Chrome 的 keydown 还在选字中（isComposing）；
// Safari 先结束选字，随后的 keydown 只剩 keyCode 229。松开时的 keyup 两边都是普通回车。
export async function pressComposingEnter(input: Locator) {
  await input.evaluate((el) => {
    const fire = (type: string, init: KeyboardEventInit) =>
      el.dispatchEvent(new KeyboardEvent(type, { key: 'Enter', code: 'Enter', bubbles: true, cancelable: true, ...init }))
    for (const isComposing of [true, false]) {
      fire('keydown', { keyCode: 229, isComposing })
      fire('keyup', { keyCode: 13 })
    }
  })
}

// 从现在起记下某个业务操作收到的请求内容，按发出的先后。
export function recordOp(page: Page, operation: string) {
  const bodies: Record<string, unknown>[] = []
  page.on('request', (r) => {
    if (r.url().endsWith(`/api/ops/${operation}`)) bodies.push(r.postDataJSON())
  })
  return bodies
}

// 收银页已结账的单、待审批的售后：点一行在原位展开，明细和操作都在里面。
export async function openRow(row: Locator) {
  const head = row.locator('button[aria-expanded]').first()
  if (await head.getAttribute('aria-expanded') !== 'true') await head.click()
}

// 今天页的待处理先列 5 条：全部展开，点开这一条（提醒带着草稿的，按提醒的 id 找）。
export async function openInbox(page: Page, id: string) {
  await expect(page.getByTestId('inbox-rows')).toBeVisible()
  const all = page.getByTestId('inbox-all')
  if (await all.count() && await all.getAttribute('aria-expanded') !== 'true') await all.click()
  const row = page.locator(`[data-inbox="${id}"]`)
  await row.locator('button[aria-expanded="false"]').click()
  await expect(row.getByTestId('inbox-detail')).toBeVisible()
  return row
}

// 今天页照片墙上的一位员工：先放两排，人多时展开全部再找。
export async function findTile(page: Page, staffId: string) {
  const tile = page.locator(`[data-testid="floor-row"][data-staff="${staffId}"]`)
  const folded = page.locator('[data-testid="wall-toggle"][aria-expanded="false"]')
  // 单据比照片晚到：刚看见这位，别人的单一读回来又把他挤到两排之外，所以没看见就再展开一次。
  await expect(async () => {
    await expect(tile.or(folded).first()).toBeVisible()
    if (!await tile.count()) await folded.click()
    await expect(tile).toBeVisible({ timeout: 1000 })
  }).toPass()
  return tile
}
