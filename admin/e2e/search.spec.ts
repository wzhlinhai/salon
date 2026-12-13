import { expect, test } from '@playwright/test'
import type { Locator, Page } from '@playwright/test'
import { api, apiLogin, login, owner, uniqueSuffix } from './helpers'

// 用方向键把高亮挪到这一行，停稳了才返回：列表换了内容（进出点名、搜索结果回来）会在下一两帧把高亮放回第一行，
// 看到高亮立刻按回车，CI 慢的时候会选中第一行（2026-12-12 PR #685 的 CI 碰到过一次）。
async function highlightByKeys(page: Page, option: Locator) {
  await expect(async () => {
    if (await option.getAttribute('data-highlighted') === null) await page.keyboard.press('ArrowDown')
    // eslint-disable-next-line no-restricted-syntax -- 列表要不要再把高亮放回第一行，事先看不出来；停一下再看高亮还在不在。
    await page.waitForTimeout(100)
    expect(await option.getAttribute('data-highlighted')).not.toBeNull()
  }).toPass()
}

test('Ctrl K 搜索页面和顾客并导航', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const phoneNumber = `138${String(Date.now()).slice(-8)}`
  const created = await api<{ customer: { id: string, name: string } }>(token, 'create_customer', {
    name: `搜索顾客${suffix}`,
    phone: phoneNumber
  })
  await login(page, owner.account, owner.password)

  await page.keyboard.press('Control+k')
  const dialog = page.getByRole('dialog', { name: '搜索' })
  await expect(dialog).toBeVisible()
  const input = dialog.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI')
  await input.fill('团购对账')
  await dialog.getByRole('option', { name: '团购对账', exact: true }).click()
  await expect(page).toHaveURL('/groupbuy-month')

  await page.keyboard.press('Control+k')
  await expect(dialog).toBeVisible()
  await input.fill(created.customer.name)
  const found = dialog.getByRole('option').filter({ hasText: phoneNumber })
  // 没有已结订单不代表顾客还没到店。
  await expect(found).toContainText(`${phoneNumber} · 暂无已结订单`)
  await found.click()
  await expect(page).toHaveURL(new RegExp(`/customers/${created.customer.id}$`))
  await expect(page.getByTestId('customer-profile').getByRole('heading', { name: created.customer.name, exact: true })).toBeVisible()
})

async function interceptAi(page: Page) {
  const sent: string[] = []
  await page.route('**/api/ops/send_ai_message', async (route) => {
    sent.push(route.request().postDataJSON().content)
    await route.abort()
  })
  return sent
}

test.describe('手机菜单里的搜索', () => {
  test.use({ hasTouch: true, viewport: { width: 390, height: 844 } })

  test('查顾客还没回来时回车不交给 AI，回来后回车打开档案', async ({ page }) => {
    const token = await apiLogin(owner.account, owner.password)
    const phone = `138${String(Date.now()).slice(-8)}`
    const { customer } = await api<{ customer: { id: string } }>(token, 'create_customer', { name: '搜索慢回包', phone })
    await login(page, owner.account, owner.password)
    const sent = await interceptAi(page)
    let release!: () => void
    const blocked = new Promise<void>((resolve) => {
      release = resolve
    })
    await page.route('**/api/ops/list_customer_overview', async (route) => {
      if (route.request().postDataJSON().query === phone) await blocked
      await route.continue()
    })
    await page.getByRole('button', { name: '打开侧边栏' }).tap()
    await page.getByTestId('search-button').filter({ visible: true }).tap()
    const search = page.getByRole('dialog', { name: '搜索', exact: true })
    const input = search.locator('input')
    const lookup = page.waitForRequest(r => r.url().endsWith('/list_customer_overview') && r.postDataJSON().query === phone)
    await input.fill(phone)
    await lookup
    try {
      await expect(search.getByRole('status')).toHaveText('正在查找顾客…')
      await expect(input).not.toHaveAttribute('aria-activedescendant', /.+/)
      await input.press('Enter')
      await expect(input).toHaveValue(phone)
      await expect(input).toBeFocused()
    } finally {
      release()
    }
    const result = search.getByRole('option').filter({ hasText: phone })
    await expect(result).toHaveAttribute('data-highlighted', '')
    await expect(input).toHaveAttribute('aria-activedescendant', (await result.getAttribute('id'))!)
    await input.press('Enter')
    await expect(page).toHaveURL(`/customers/${customer.id}`)
    expect(sent).toEqual([])
  })
})

test('搜索失败、查无匹配和改词后回车不发消息，Tab 到问 AI 后回车才发送', async ({ page }) => {
  await login(page, owner.account, owner.password)
  const sent = await interceptAi(page)
  await page.route('**/api/ops/list_customer_overview', route => route.request().postDataJSON().query === '查找失败甲'
    ? route.fulfill({ status: 503, json: { detail: '查找失败' } })
    : route.fulfill({ json: { items: [] } }))
  await page.keyboard.press('Control+k')
  const search = page.getByRole('dialog', { name: '搜索', exact: true })
  const input = search.locator('input')
  const ai = search.getByRole('button', { name: /^问 AI：/ })
  await input.fill('查找失败甲')
  await expect(search.getByRole('status')).toContainText('顾客没查出来')
  await input.press('Enter')
  await expect(input).toBeFocused()

  for (const words of ['未匹配乙', '明天下午谁有空']) {
    const lookup = page.waitForResponse(r => r.url().endsWith('/list_customer_overview') && r.request().postDataJSON().query === words)
    await input.fill(words)
    await lookup
    await expect(search.getByRole('status')).toHaveText('没有匹配结果')
    await expect(input).not.toHaveAttribute('aria-activedescendant', /.+/)
    await input.press('Enter')
    await expect(input).toBeFocused()
    expect(sent).toEqual([])
    await input.press('Tab')
    await expect(search.getByRole('button', { name: 'Esc 关闭' })).toBeFocused()
    await page.keyboard.press('Tab')
    await expect(ai).toBeFocused()
  }
  await page.keyboard.press('Enter')
  await expect.poll(() => sent).toEqual(['明天下午谁有空'])
})

test('没有查看顾客权限时 Ctrl K 不查顾客', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const role = await api<{ id: string }>(token, 'create_role', {
    name: `只打卡${suffix}`,
    permissions: [{ permission: 'attendance.clock' }]
  })
  const staff = await api<{ id: string }>(token, 'create_staff', { name: `只打卡${suffix}`, number: suffix, role_ids: [role.id] })
  const account = `search-${suffix}`
  const password = `password-${suffix}`
  await api(token, 'set_staff_login', { staff_id: staff.id, login_account: account, password })
  const searched: string[] = []
  page.on('request', (request) => {
    if (request.url().includes('/api/ops/list_customer_overview')) searched.push(request.url())
  })
  // 用假时钟把 300ms 防抖直接跑过去，不靠固定等待。
  await page.clock.install()
  await login(page, account, password)

  await page.keyboard.press('Control+k')
  const dialog = page.getByRole('dialog', { name: '搜索' })
  await expect(dialog).toBeVisible()
  const input = dialog.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI')
  await input.fill('首页')
  await expect(dialog.getByText('页面', { exact: true })).toBeVisible()
  await page.clock.runFor(1000)
  // 再和页面往返一次，确保防抖回调里如果发了请求，事件已经送到。
  await expect(input).toHaveValue('首页')
  expect(searched).toEqual([])
  await expect(dialog.getByText('顾客', { exact: true })).toHaveCount(0)
})

test('Ctrl K 换了词立即清掉上一词的顾客结果', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const phoneNumber = `139${String(Date.now()).slice(-8)}`
  const created = await api<{ customer: { name: string } }>(token, 'create_customer', { name: `换词顾客${suffix}`, phone: phoneNumber })
  // 第二个词的顾客查询故意拖慢，旧结果若没清掉就会留在列表里。
  let slow = false
  await page.route('**/api/ops/list_customer_overview', async (route) => {
    if (slow) await new Promise(resolve => setTimeout(resolve, 3000))
    await route.continue()
  })
  await login(page, owner.account, owner.password)
  await page.keyboard.press('Control+k')
  const dialog = page.getByRole('dialog', { name: '搜索' })
  const input = dialog.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI')
  await input.fill(created.customer.name)
  const option = dialog.getByRole('option').filter({ hasText: phoneNumber })
  await expect(option).toBeVisible()
  slow = true
  await input.fill('明天下午谁有空')
  await expect(dialog.getByRole('button', { name: '问 AI：明天下午谁有空' })).toBeVisible()
  await expect(option).toHaveCount(0, { timeout: 1000 })
})

test('Ctrl K 直接做：给搜到的顾客开单；搜不到的手机号就地新建，建好接着开单', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const number = `137${String(Date.now()).slice(-8)}`
  const created = await api<{ customer: { name: string } }>(token, 'create_customer', { name: `直做顾客${suffix}`, phone: number })
  await login(page, owner.account, owner.password)

  await page.keyboard.press('Control+k')
  const dialog = page.getByRole('dialog', { name: '搜索' })
  const input = dialog.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI')
  // 粘贴来的号码带空格也按手机号找到这位，不提示新建。
  await input.fill(`${number.slice(0, 3)} ${number.slice(3, 7)} ${number.slice(7)}`)
  await expect(dialog.getByRole('option').filter({ hasText: number })).toBeVisible()
  await expect(dialog.getByRole('option', { name: /新建顾客/ })).toHaveCount(0)
  await dialog.getByRole('option', { name: `给${created.customer.name}开单` }).click()
  await expect(page).toHaveURL(/\/cashier/)
  const order = page.getByRole('dialog', { name: '开单' })
  await expect(order).toContainText(created.customer.name)
  await order.getByRole('button', { name: '取消', exact: true }).click()

  // 没见过的手机号：最后一行「用这个号新建」，弹窗带着号码，只问怎么称呼。
  const fresh = `136${String(Date.now()).slice(-8)}`
  await page.keyboard.press('Control+k')
  await input.fill(fresh)
  await dialog.getByRole('option', { name: `用 ${fresh.slice(0, 3)} ${fresh.slice(3, 7)} ${fresh.slice(7)} 新建顾客` }).click()
  const form = page.getByRole('dialog', { name: '新顾客' })
  await expect(form.getByLabel('手机号', { exact: true })).toHaveValue(`${fresh.slice(0, 3)} ${fresh.slice(3, 7)} ${fresh.slice(7)}`)
  // 输完称呼按回车就是「建好，开单」。
  await form.getByLabel('称呼', { exact: true }).fill(`新客${suffix}`)
  await form.getByLabel('称呼', { exact: true }).press('Enter')
  await expect(page.getByRole('dialog', { name: '开单' })).toContainText(`新客${suffix}`)
})

test('Ctrl K 搜到不止一位顾客时，「直接做」先列出搜到的人让你点名，给点到的那位开单、约时间，退回来搜索词还在', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix().slice(-6)
  const people: { id: string, name: string, phone: string }[] = []
  for (const [index, name] of [`点名甲${suffix}`, `点名乙${suffix}`].entries()) {
    const res = await api<{ customer: { id: string, name: string, phone: string } }>(token, 'create_customer', { name, phone: `135${String(Date.now() + index).slice(-8)}` })
    people.push(res.customer)
  }
  const chosen = people[1]!
  await login(page, owner.account, owner.password)

  await page.keyboard.press('Control+k')
  const dialog = page.getByRole('dialog', { name: '搜索' })
  const input = dialog.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI')
  await input.fill(suffix)
  for (const person of people) await expect(dialog.getByRole('option').filter({ hasText: person.phone })).toBeVisible()
  // 动作行不写某一位的名字：写了名字，高亮停在另一位那行时就对不上（外部审查报的问题）。
  await expect(dialog.getByRole('option', { name: /^给点名.+开单/ })).toHaveCount(0)
  await expect(dialog.getByText('Tab 切换顾客')).toHaveCount(0)

  // 方向键走到「选一位顾客开单」，回车列出搜到的人（带手机号），再选第二位回车。
  const order = dialog.getByRole('option', { name: /^选一位顾客开单/ })
  await highlightByKeys(page, order)
  await page.keyboard.press('Enter')
  const pick = dialog.getByRole('option').filter({ hasText: chosen.phone })
  await expect(pick).toBeVisible()
  await expect(dialog.getByRole('option').filter({ hasText: people[0]!.phone })).toBeVisible()
  // 点名的框里不带原来的搜索词；退回来（空框按退格，或点「返回搜索结果」）还是刚才的词和结果，不用重新输。
  const box = dialog.locator('input').first()
  await expect(box).toHaveValue('')
  await expect(box).toHaveAttribute('placeholder', '选给哪位开单')
  await box.press('Backspace')
  await expect(box).toHaveValue(suffix)
  await expect(order).toBeVisible()
  for (const person of people) await expect(dialog.getByRole('option').filter({ hasText: person.phone }).first()).toBeVisible()
  await order.click()
  await expect(box).toHaveAttribute('placeholder', '选给哪位开单')
  await dialog.getByRole('option', { name: '返回搜索结果' }).click()
  await expect(box).toHaveValue(suffix)
  await expect(order).toBeVisible()
  // 再用键盘进去，选第二位回车（先点一下搜索框：鼠标停在列表上会把高亮抢走）。
  await box.click()
  await highlightByKeys(page, order)
  await page.keyboard.press('Enter')
  await expect(box).toHaveAttribute('placeholder', '选给哪位开单')
  await highlightByKeys(page, pick)
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(/\/cashier/)
  await expect(page.getByRole('dialog', { name: '开单' })).toContainText(chosen.name)
  await page.getByRole('dialog', { name: '开单' }).getByRole('button', { name: '取消', exact: true }).click()

  // 约时间同样先点名。
  await page.keyboard.press('Control+k')
  await input.fill(suffix)
  await dialog.getByRole('option', { name: /^选一位顾客约时间/ }).click()
  await expect(box).toHaveAttribute('placeholder', '选给哪位约时间')
  await dialog.getByRole('option').filter({ hasText: chosen.phone }).click()
  await expect(page).toHaveURL(/\/bookings/)
  await expect(page.getByRole('dialog', { name: '代约', exact: true })).toContainText(chosen.phone)
})

test('Ctrl K 每次打开都重读员工；读不出来时说一声，手上的名单照样能找', async ({ page }) => {
  await login(page, owner.account, owner.password)
  const dialog = page.getByRole('dialog', { name: '搜索' })
  const input = dialog.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI')
  await page.keyboard.press('Control+k')
  await input.fill('王老板')
  await expect(dialog.getByRole('option', { name: /王老板/ }).first()).toBeVisible()
  await page.keyboard.press('Escape')

  let asked = 0
  await page.route('**/api/ops/list_staff', (route) => {
    asked++
    return route.abort()
  })
  await page.keyboard.press('Control+k')
  await expect(page.getByText('员工加载失败', { exact: true })).toBeVisible()
  expect(asked).toBe(1)
  await input.fill('王老板')
  await expect(dialog.getByRole('option', { name: /王老板/ }).first()).toBeVisible()
})
