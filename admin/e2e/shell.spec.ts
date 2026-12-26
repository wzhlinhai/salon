import { expect, test, type Locator } from '@playwright/test'
import { navItems } from '../app/utils/nav'
import { getBusinessDate, ownerToken } from './fixtures/seed'
import { loginOwner } from './fixtures/ui'
import { hire, login, openArea } from './helpers'

test('顶条列出当前区域的几页，底栏切区域；搜索图标不靠 Iconify 也画得出', async ({ page }) => {
  const iconifyRequests: string[] = []
  page.on('request', (request) => {
    if (/iconify/.test(new URL(request.url()).hostname)) iconifyRequests.push(request.url())
  })
  await page.setViewportSize({ width: 1024, height: 768 })
  await loginOwner(page)

  const strip = page.getByTestId('page-nav')
  await expect(strip.getByRole('link')).toHaveText(['今天', '收银', '预约', '轮牌', '单据'])
  await expect(strip.locator('[aria-current="page"]')).toHaveText('今天')
  await openArea(page, '生意')
  await expect(page).toHaveURL(/\/reports$/)
  await expect(strip.locator('[aria-current="page"]')).toHaveText('报表')
  await strip.getByRole('link', { name: '日结', exact: true }).click()
  await expect(page).toHaveURL(/\/closing$/)
  await expect(page.getByTestId('area-nav').locator('[aria-current="true"]')).toHaveText('生意')
  // 底栏的区域和顶条的第一页不同名：回到店面，落在「今天」那页。
  await openArea(page, '店面')
  await expect(page).toHaveURL('/')
  await expect(strip.locator('[aria-current="page"]')).toHaveText('今天')

  const search = page.getByRole('button', { name: '搜索', exact: true })
  // 图标没打包进来时按钮还在，但里面是空的。
  await expect(search.locator('svg > *')).not.toHaveCount(0)
  // 正文铺满整屏，左边没有别的东西。
  expect((await page.getByTestId('page-scroll').boundingBox())!.x).toBe(0)
  await search.click()
  await expect(page.getByRole('dialog', { name: '搜索', exact: true })).toBeVisible()
  expect(iconifyRequests).toEqual([])
})

test('规则目录把偶尔改一次的页面列全，每项说明管什么，点了就到', async ({ page }) => {
  await loginOwner(page)
  await openArea(page, '规则')
  await expect(page).toHaveURL(/\/rules$/)
  // 正文就是这份单子，顶条不再列一遍；顾客区只有一页，也不列。
  await expect(page.getByTestId('page-nav')).toHaveCount(0)
  const main = page.getByRole('main')
  for (const item of navItems.filter(row => row.area === '规则')) {
    await expect(main.locator(`a[href="${item.to}"]`)).toContainText(item.label)
  }
  await main.locator('a[href="/card-types"]').click()
  await expect(page).toHaveURL(/\/card-types$/)
  await expect(page.getByTestId('page-nav').locator('[aria-current="page"]')).toHaveText('卡类型')
})

test('手机底栏五格等宽，店面的五页一屏放得下，靠后的页面当前这项在屏幕里', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await loginOwner(page)
  const tabs = page.getByTestId('phone-nav').locator('a, button')
  await expect(tabs).toHaveText(['店面', '顾客', /问 AI/, '生意', /待处理/])
  const widths = await tabs.evaluateAll(all => all.map(el => Math.round(el.getBoundingClientRect().width)))
  expect(Math.max(...widths) - Math.min(...widths)).toBeLessThanOrEqual(1)
  for (const name of ['今天', '收银', '预约', '轮牌', '单据']) {
    await expect(page.getByTestId('page-nav').getByRole('link', { name, exact: true })).toBeInViewport({ ratio: 1 })
  }

  await tabs.filter({ hasText: '生意' }).click()
  await expect(page).toHaveURL(/\/reports$/)
  // 右边还有页时末尾淡出，滚到最后一页就不淡。
  const fade = () => page.getByTestId('page-nav').evaluate(el => getComputedStyle(el).getPropertyValue('--strip-fade'))
  await expect.poll(fade).toBe('24px')
  await page.goto('/payroll')
  const current = page.getByTestId('page-nav').locator('[aria-current="page"]')
  await expect(current).toHaveText('工资表')
  await expect(current).toBeInViewport({ ratio: 0.9 })
  await expect.poll(fade).toBe('0px')
  // 整页不横着滚。
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
})

test('手机上规则从右上角菜单里进，下面的页顶条是返回键加标题，主按钮在底栏上面', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await loginOwner(page)
  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '规则' }).click()
  await expect(page).toHaveURL(/\/rules$/)
  await page.getByRole('main').locator('a[href="/items"]').click()
  await expect(page).toHaveURL(/\/items$/)
  await expect(page.getByTestId('phone-title')).toHaveText('项目与价格')
  await expect(page.getByRole('heading', { level: 1, name: '项目与价格' })).toHaveCount(1)
  await expect(page.getByTestId('page-nav')).toHaveCount(0)

  const create = page.getByTestId('phone-action').getByRole('button', { name: '新建项目' })
  const box = (await create.boundingBox())!
  expect(box.height).toBeGreaterThanOrEqual(44)
  expect(box.y + box.height).toBeLessThanOrEqual((await page.getByTestId('phone-nav').boundingBox())!.y)
  // 拉回电脑宽度，同一个按钮回到标题行右边。
  await page.setViewportSize({ width: 1280, height: 800 })
  await expect(page.locator('#title-actions').getByRole('button', { name: '新建项目' })).toBeVisible()
  await expect(page.getByTestId('phone-action')).toBeHidden()

  await page.setViewportSize({ width: 390, height: 844 })
  await page.getByTestId('parent-crumb').click()
  await expect(page).toHaveURL(/\/rules$/)
  // 整页不横着滚。
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
})

test('个人菜单可以打卡、打开我的考勤并退出登录', async ({ page }) => {
  const front = await hire('前台')
  const businessDate = await getBusinessDate(await ownerToken())
  await login(page, front.account, front.password)

  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '打卡' }).click()
  await expect(page.locator('[data-slot="title"]').filter({ hasText: '已打卡' })).toBeVisible()

  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '我的考勤' }).click()
  const dialog = page.getByRole('dialog', { name: '我的考勤' })
  await expect(dialog).toBeVisible()
  await expect(dialog.getByText(businessDate)).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(dialog).not.toBeVisible()

  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '退出登录' }).click()
  await expect(page).toHaveURL(/\/login$/)
  expect(await page.evaluate(() => localStorage.getItem('salon_token'))).toBeNull()
})

test('页面骨架：后台页顶上一行标题，工作台页不放大标题；宽度只有铺满、表格、窄栏三档，同一档右边缘一样', async ({ page }) => {
  // 要把导航里每一页都打开一遍，开发服务器上第一次编译慢，默认的 60 秒不够。
  test.setTimeout(150_000)
  await page.setViewportSize({ width: 1366, height: 900 })
  await loginOwner(page)
  await expect(page.getByTestId('page-header')).toBeHidden()
  const main = page.locator('#main')
  const right = () => main.evaluate(element => Math.round(element.getBoundingClientRect().right))
  // 今天是铺满的画面，但第一行字的左边缘和其他页的标题对齐。
  const homeLeft = await page.getByTestId('home-greeting').evaluate(element => Math.round(element.getBoundingClientRect().left))
  const homeRight = await right()

  await page.goto('/staff')
  const header = page.getByTestId('page-header')
  await expect(header.getByRole('heading', { level: 1, name: '员工', exact: true })).toBeVisible()
  await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1)
  // 页面不铺说明小字；统计口径只有报表页有，收在标题旁的图标里。
  await expect(page.getByTestId('page-basis')).toHaveCount(0)
  expect(await header.getByRole('heading', { level: 1 }).evaluate(element => Math.round(element.getBoundingClientRect().left))).toBe(homeLeft)

  await page.goto('/inbox')
  await expect(header.getByRole('heading', { level: 1, name: '待处理', exact: true })).toBeVisible()
  const narrow = await header.evaluate(element => element.parentElement!.getBoundingClientRect().width)
  expect(narrow).toBeLessThanOrEqual(864)
  const narrowRight = await right()
  // 门店设置左边分组目录、右边一组，铺满。
  await page.goto('/settings')
  await expect(header.getByRole('heading', { level: 1, name: '门店设置', exact: true })).toBeVisible()
  const fullRight = await right()
  expect(homeRight).toBe(fullRight)
  await page.goto('/reports/business')
  await page.getByTestId('page-basis').click()
  await expect(page.getByTestId('page-basis-text')).toHaveText('实收不含办卡充值；撤单在撤单当日冲回。')
  // 表格页比窄栏宽、不铺满：行再长眼睛就要跨很远才对得上。
  await page.goto('/closing')
  await expect(main).toBeVisible()
  const tableRight = await right()
  expect(tableRight).toBeGreaterThan(narrowRight)
  expect(tableRight).toBeLessThan(fullRight)
  // 同一档的页面右边缘一样。
  const edges: [number, string[]][] = [
    [fullRight, ['/cashier', '/bookings', '/rotation', '/customers']],
    [tableRight, ['/reports/business', '/payroll', '/roles']],
    [narrowRight, ['/staff', '/items']]
  ]
  for (const [edge, pages] of edges) {
    for (const to of pages) {
      await page.goto(to)
      await expect(main).toBeVisible()
      expect(await right(), to).toBe(edge)
    }
  }

  // 导航里每一页（今天除外）都有标题；后台页看得见。
  // 工作台页（收银、预约、轮牌、报表）站着用：大标题只留给读屏，顶条已经写了是哪页（设计审查 P2-19）。
  // 日结、工资表打开在某一天、某个月时标题带上日子（「11 月 24 日日结」「11 月工资」），
  // 打开哪天看库里有没有没结的日子、有没有算过的月份，所以这两页两种写法都认。
  const dataTitles: Record<string, RegExp> = {
    '/closing': /^(日结|\d{1,2} 月 \d{1,2} 日日结)$/,
    '/payroll': /^(工资表|\d{1,2} 月工资)$/
  }
  const workbench = new Set(['/cashier', '/bookings', '/rotation', '/reports'])
  const pages = [{ label: '待处理', to: '/inbox' }, ...navItems.filter(n => n.to !== '/')]
  for (const item of pages) {
    await page.goto(item.to)
    const heading = page.getByRole('heading', { level: 1, name: dataTitles[item.to] ?? item.label, exact: true })
    await expect(heading).toHaveCount(1)
    if (workbench.has(item.to)) {
      expect(await heading.evaluate(h => h.getBoundingClientRect().height), item.to).toBeLessThanOrEqual(1)
      continue
    }
    await expect(heading).toBeVisible()
  }
})

test('问 AI 各种宽度都在底栏、不压正文，关闭后焦点回来；正文是 main 地标', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await loginOwner(page, '/cashier')
  await expect(page.getByRole('main')).toHaveCount(1)
  await expect(page.getByRole('main')).toContainText('收银')
  const fab = page.getByTestId('ai-fab')
  await expect(fab).toBeVisible()

  const mobile = (await fab.boundingBox())!
  const bottomOf = (box: { y: number, height: number }) => box.y + box.height
  expect(mobile.y).toBeGreaterThanOrEqual(bottomOf((await page.getByTestId('page-scroll').boundingBox())!))
  expect(mobile.width).toBeGreaterThanOrEqual(44)
  expect(mobile.height).toBeGreaterThanOrEqual(44)
  await fab.press('Enter')
  await expect(page.getByRole('dialog', { name: '问 AI' })).toBeVisible()
  await expect(fab).toBeHidden()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog', { name: '问 AI' })).toHaveCount(0)
  // 按钮开着面板时只是藏起来，关掉面板焦点回到它身上。
  await expect(fab).toBeFocused()

  await page.setViewportSize({ width: 1024, height: 768 })
  await expect(fab).toBeVisible()
  const desktop = (await fab.boundingBox())!
  expect(desktop.x).toBeLessThan(48)
  expect(desktop.y).toBeGreaterThanOrEqual(bottomOf((await page.getByTestId('page-scroll').boundingBox())!))
  await expect(page.getByTestId('say-input')).toBeVisible()
  // 键盘走到输入框要看得见焦点框。
  await page.getByTestId('say-input').focus()
  await expect(page.getByTestId('say-input')).toHaveCSS('outline-style', 'solid')

  await page.setViewportSize({ width: 1366, height: 900 })
  await expect(fab).toBeVisible()
})

test.describe('窄屏触控', () => {
  test.use({ hasTouch: true, viewport: { width: 390, height: 844 } })

  test('问 AI 不截走小票设置、AI 设置和角色权限右侧的点按', async ({ page }) => {
    await loginOwner(page)

    async function tapEditor(button: Locator, title: string) {
      await expect(button).toBeVisible()
      // 只滚到能看见，不让自动重试把被遮挡的按钮挪到屏幕中央。按实际坐标点一次。
      await button.evaluate(el => el.scrollIntoView({ block: 'nearest', inline: 'end' }))
      const box = (await button.boundingBox())!
      await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2)
      const editor = page.getByRole('dialog', { name: title, exact: true })
      await expect(editor).toBeVisible()
      await page.keyboard.press('Escape')
      await expect(editor).toHaveCount(0)
    }

    const edit = (key: string) => page.locator(`[data-setting="${key}"]`).getByRole('button', { name: '修改', exact: true })
    await page.goto('/settings/receipt')
    await tapEditor(edit('receipt_show_customer_name'), '修改小票显示顾客姓名')
    await tapEditor(edit('receipt_show_card_balance'), '修改小票显示卡余额')
    await page.goto('/settings/ai')
    await tapEditor(edit('ai_handover_max_reminders'), '修改交办最多提醒次数')
    await page.goto('/roles')
    await tapEditor(page.getByRole('button', { name: /^发型师：改单/ }), '编辑「发型师」')
  })
})

test('今天和带页头按钮的页面之间来回切，不出未处理的错误', async ({ page }) => {
  // 今天不画页头；页头里的 #title-actions 被拆掉时，旧页面传送过去的按钮一更新就报错（开发模式会弹错误层挡住页面）。
  const pageErrors: string[] = []
  page.on('pageerror', error => pageErrors.push(error.message))
  await loginOwner(page)
  const nav = page.getByRole('navigation').first()
  for (let i = 0; i < 6; i++) {
    for (const [name, path] of [['收银', '/cashier'], ['今天', '/'], ['轮牌', '/rotation'], ['今天', '/']] as const) {
      await nav.getByRole('link', { name, exact: true }).click()
      await expect(page).toHaveURL(path)
    }
  }
  await expect(page.getByRole('link', { name: '收银', exact: true }).first()).toBeVisible()
  expect(pageErrors).toEqual([])
})
