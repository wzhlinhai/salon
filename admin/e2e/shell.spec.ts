import { expect, test, type Locator } from '@playwright/test'
import { navItems } from '../app/utils/nav'
import { api, apiLogin, hire, login, owner } from './helpers'

test('侧栏每项都有图标、不请求 Iconify，收起后彻底隐藏且移到左边缘临时浮出', async ({ page }) => {
  const iconifyRequests: string[] = []
  page.on('request', (request) => {
    if (/iconify/.test(new URL(request.url()).hostname)) iconifyRequests.push(request.url())
  })
  await page.setViewportSize({ width: 1024, height: 768 })
  await login(page, owner.account, owner.password)

  const navLinks = page.locator('[data-testid="sidebar-nav"] a')
  // 侧栏每项一个 Lucide 线条图标（DESIGN.md 图标一节），图标随包发布，渲染出带路径的 svg。
  await expect(navLinks.first().locator('.side-icon')).toBeVisible()
  await expect.poll(() => navLinks.evaluateAll(links => links.every(link => !!link.querySelector('svg.side-icon :is(path, circle, rect, line, polyline)')))).toBe(true)

  const search = page.getByTestId('search-button')
  await expect(search).toContainText('搜索')
  const label = search.getByText('搜索', { exact: true })
  expect(await label.evaluate(element => element.scrollWidth <= element.clientWidth + 1)).toBe(true)

  // 收起后彻底隐藏，主区铺满整屏（左边缘贴到 0）。
  await page.getByTestId('sidebar-collapse').click()
  await expect(page.getByTestId('sidebar-collapse')).toHaveAttribute('aria-label', '展开侧栏')
  await expect(page.getByTestId('sidebar-collapse')).toBeVisible()
  await expect(navLinks.first()).toBeHidden()
  await expect(page.getByTestId('personal-menu')).toBeHidden()
  const panelBox = (await page.getByTestId('main-panel').boundingBox())!
  expect(panelBox.x).toBe(0)

  // 鼠标移到窗口最左边缘，侧栏临时浮出且不挤动主区；移回右侧后收回。
  await page.mouse.move(4, 200)
  await expect(navLinks.first().locator('.side-icon')).toBeVisible()
  await expect(page.getByTestId('personal-menu')).toBeVisible()
  expect((await page.getByTestId('main-panel').boundingBox())!.x).toBe(0)
  await page.mouse.move(600, 200)
  await expect(navLinks.first()).toBeHidden()
  expect(iconifyRequests).toEqual([])
})

test('个人菜单可以打卡、打开我的考勤并退出登录', async ({ page }) => {
  const front = await hire('前台')
  const token = await apiLogin(owner.account, owner.password)
  const settings = await api<{ business_date: string }>(token, 'get_settings', {})
  await login(page, front.account, front.password)

  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '打卡' }).click()
  await expect(page.locator('[data-slot="title"]').filter({ hasText: '已打卡' })).toBeVisible()

  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '我的考勤' }).click()
  const dialog = page.getByRole('dialog', { name: '我的考勤' })
  await expect(dialog).toBeVisible()
  await expect(dialog.getByText(settings.business_date)).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(dialog).not.toBeVisible()

  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '退出登录' }).click()
  await expect(page).toHaveURL(/\/login$/)
  expect(await page.evaluate(() => localStorage.getItem('salon_token'))).toBeNull()
})

test('页面骨架：后台页顶上插画加标题，工作台页不放插画和大标题；宽度只有铺满和窄栏两档，右边缘各页一样', async ({ page }) => {
  // 要把侧栏每一页都打开一遍，开发服务器上第一次编译慢，默认的 60 秒不够。
  test.setTimeout(150_000)
  await page.setViewportSize({ width: 1366, height: 900 })
  await login(page, owner.account, owner.password)
  await expect(page.getByTestId('page-header')).toBeHidden()
  const main = page.locator('#main')
  const right = () => main.evaluate(element => Math.round(element.getBoundingClientRect().right))
  const left = () => main.evaluate(element => Math.round(element.getBoundingClientRect().left))
  // 首页不再自己居中收窄：内容的左右边缘和其他页一样（量首页内容本身，不量外面的 #main）。
  const homeBox = await page.getByTestId('home-greeting').evaluate(element => element.parentElement!.getBoundingClientRect())
  const homeLeft = Math.round(homeBox.left)
  const homeRight = Math.round(homeBox.right)

  await page.goto('/staff')
  const header = page.getByTestId('page-header')
  await expect(header.getByRole('heading', { level: 1, name: '员工', exact: true })).toBeVisible()
  await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1)
  // 说明只写标题说不清的事；员工页没有说明，那一行不占位置。
  await expect(page.getByTestId('page-description')).toBeHidden()
  const wide = await header.evaluate(element => element.parentElement!.getBoundingClientRect().width)
  const fullRight = await right()
  expect(await left()).toBe(homeLeft)
  expect(homeRight).toBe(fullRight)

  await page.goto('/inbox')
  await expect(header.getByRole('heading', { level: 1, name: '待处理', exact: true })).toBeVisible()
  const narrow = await header.evaluate(element => element.parentElement!.getBoundingClientRect().width)
  expect(narrow).toBeLessThanOrEqual(800)
  expect(wide).toBeGreaterThan(narrow)
  // 门店设置左边分组目录、右边一组，用宽版。
  await page.goto('/settings')
  await expect(header.getByRole('heading', { level: 1, name: '门店设置', exact: true })).toBeVisible()
  expect(await header.evaluate(element => element.parentElement!.getBoundingClientRect().width)).toBe(wide)
  // 随数据变的半句接在说明末尾，不另起一行。
  await expect(page.getByTestId('page-description')).toHaveText(/^修改从选定的日期开始执行，之前的业务和已经下的单不受影响。今天是营业日 \d{4}-\d{2}-\d{2}。$/)
  // 宽表、工作台和别的铺满页右边缘一样（不再有单独的 wide 档）。
  for (const to of ['/reports/business', '/cashier', '/bookings', '/rotation', '/customers']) {
    await page.goto(to)
    await expect(main).toBeVisible()
    expect(await right(), to).toBe(fullRight)
  }

  // 侧栏每一页（首页除外）都有标题；后台页顶上是插画加标题，插画各不相同。
  // 工作台页（收银、预约、轮牌）站着用：不放插画，大标题只留给读屏，面包屑已经写了是哪页（设计审查 P2-19）。
  // 日结、工资表打开在某一天、某个月时标题带上日子（「11 月 24 日日结」「11 月工资」），
  // 打开哪天看库里有没有没结的日子、有没有算过的月份，所以这两页两种写法都认。
  const dataTitles: Record<string, RegExp> = {
    '/closing': /^(日结|\d{1,2} 月 \d{1,2} 日日结)$/,
    '/payroll': /^(工资表|\d{1,2} 月工资)$/
  }
  const workbench = new Set(['/cashier', '/bookings', '/rotation'])
  const arts = new Set<string>()
  const pages = [{ label: '待处理', to: '/inbox' }, ...navItems.filter(n => n.to !== '/')]
  for (const item of pages) {
    await page.goto(item.to)
    const heading = page.getByRole('heading', { level: 1, name: dataTitles[item.to] ?? item.label, exact: true })
    await expect(heading).toHaveCount(1)
    if (workbench.has(item.to)) {
      await expect(header.getByTestId('page-art')).toHaveCount(0)
      expect(await heading.evaluate(h => h.getBoundingClientRect().height), item.to).toBeLessThanOrEqual(1)
      continue
    }
    await expect(heading).toBeVisible()
    await expect(header.getByTestId('page-art')).toBeVisible()
    // 插画背后的色块要真有颜色：标签色变量没输出时 fill 落空，只剩网点。
    expect(await header.getByTestId('page-art').evaluate(svg => getComputedStyle(svg.querySelector('path')!).fill)).not.toBe('none')
    arts.add((await header.getByTestId('page-art').getAttribute('data-art'))!)
  }
  expect(arts.size).toBe(pages.length - workbench.size)
})

test('侧栏配置类分组默认收起，当前页所在组展开，点组名切换并记住', async ({ page }) => {
  await page.setViewportSize({ width: 1366, height: 900 })
  await login(page, owner.account, owner.password)
  await page.evaluate(() => localStorage.removeItem('salon-nav-folded'))
  await page.goto('/staff')
  const nav = page.getByTestId('sidebar-nav')
  const settingsGroup = nav.getByRole('button', { name: '设置', exact: true })
  await expect(settingsGroup).toHaveAttribute('aria-expanded', 'false')
  await expect(nav.getByRole('link', { name: '门店设置' })).toBeHidden()
  await expect(nav.getByRole('button', { name: '员工', exact: true })).toHaveAttribute('aria-expanded', 'true')

  await settingsGroup.click()
  await expect(settingsGroup).toHaveAttribute('aria-expanded', 'true')
  await expect(nav.getByRole('link', { name: '门店设置' })).toBeVisible()
  await page.reload()
  await expect(nav.getByRole('link', { name: '门店设置' })).toBeVisible()

  // 收起「项目与卡」后打开组里的页面，这个组照样展开。
  const itemsGroup = nav.getByRole('button', { name: '项目与卡', exact: true })
  await expect(itemsGroup).toHaveAttribute('aria-expanded', 'false')
  await page.goto('/items')
  await expect(itemsGroup).toHaveAttribute('aria-expanded', 'true')
  await expect(nav.getByRole('link', { name: '卡类型' })).toBeVisible()

  // 收起侧栏后鼠标移到左边缘浮出，收起的组照样收着；点开进入页面后自动收回浮出。
  await page.goto('/staff')
  await page.getByTestId('sidebar-collapse').click()
  await page.mouse.move(4, 200)
  await expect(nav.getByRole('link', { name: '卡类型' })).toBeHidden()
  await expect(nav.getByRole('link', { name: '员工' })).toBeVisible()
  await nav.getByRole('button', { name: '项目与卡', exact: true }).click()
  await nav.getByRole('link', { name: '卡类型' }).click()
  await expect(page).toHaveURL(/\/card-types$/)
  await expect(nav.getByRole('link', { name: '卡类型' })).toBeHidden()
  await page.getByTestId('sidebar-collapse').click()
})

test('侧栏头部和顶栏在同一条水平线上，收起后彻底隐藏且展开按钮在顶栏最左边', async ({ page }) => {
  await page.setViewportSize({ width: 1366, height: 900 })
  await login(page, owner.account, owner.password)
  const toggle = page.getByTestId('sidebar-collapse')
  const crumb = page.getByTestId('main-panel').locator('p').first()
  await expect(toggle).toHaveAttribute('aria-label', '收起侧栏')
  // 展开：门店名、收起按钮、顶栏面包屑三者垂直中线对齐；收起按钮在门店名右边、侧栏内。
  const store = (await page.getByTestId('store-name').boundingBox())!
  const before = (await toggle.boundingBox())!
  const crumbBefore = (await crumb.boundingBox())!
  const side = (await page.getByTestId('main-panel').boundingBox())!
  const centerY = (box: { y: number, height: number }) => box.y + box.height / 2
  expect(Math.abs(centerY(before) - centerY(store))).toBeLessThan(2)
  expect(Math.abs(centerY(crumbBefore) - centerY(store))).toBeLessThan(2)
  expect(before.x).toBeGreaterThan(store.x)
  expect(before.x + before.width).toBeLessThanOrEqual(side.x)
  await toggle.click()
  // 收起：侧栏彻底隐藏（主区左边缘贴到 0），展开按钮和面包屑在顶栏同一条水平线上。
  await expect(toggle).toHaveAttribute('aria-label', '展开侧栏')
  const panel = (await page.getByTestId('main-panel').boundingBox())!
  const after = (await toggle.boundingBox())!
  const crumbAfter = (await crumb.boundingBox())!
  expect(panel.x).toBe(0)
  expect(after.x).toBeGreaterThanOrEqual(panel.x)
  expect(after.x - panel.x).toBeLessThan(24)
  expect(after.width).toBe(before.width)
  expect(Math.abs(centerY(after) - centerY(crumbAfter))).toBeLessThan(2)
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-label', '收起侧栏')
})

test('问 AI 窄屏在顶栏、大屏在右下角，关闭后焦点回来；正文是 main 地标', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await login(page, owner.account, owner.password)
  await page.goto('/cashier')
  await expect(page.getByRole('main')).toHaveCount(1)
  await expect(page.getByRole('main')).toContainText('收银')
  const fab = page.getByTestId('ai-fab')
  await expect(fab).toBeVisible()

  // 滚到底后正文的下沿要在圆钮上沿之上，最后一个按钮才点得到。
  async function clearOfFab(selector: string) {
    await page.locator(selector).evaluate((el) => {
      let node: HTMLElement | null = el
      while (node) {
        node.scrollTop = node.scrollHeight
        node = node.parentElement
      }
    })
    const fabBox = (await fab.boundingBox())!
    const box = (await page.locator(selector).boundingBox())!
    expect(box.y + box.height).toBeLessThanOrEqual(fabBox.y)
  }

  const mobile = (await fab.boundingBox())!
  expect(mobile.y + mobile.height).toBeLessThanOrEqual((await page.getByRole('main').boundingBox())!.y)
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
  expect(desktop.x + desktop.width).toBeGreaterThan(1024 - 48)
  expect(desktop.y + desktop.height).toBeGreaterThan(768 - 48)
  await clearOfFab('main')
  await page.goto('/bookings')
  await expect(fab).toBeVisible()
  await expect(page.locator('[data-booking-grid] > div.min-w-max')).toBeVisible()
  await clearOfFab('[data-booking-grid] > div.min-w-max')

  await page.setViewportSize({ width: 1366, height: 900 })
  await expect(fab).toBeVisible()
})

test.describe('窄屏触控', () => {
  test.use({ hasTouch: true, viewport: { width: 390, height: 844 } })

  test('问 AI 不截走小票设置、AI 设置和角色权限右侧的点按', async ({ page }) => {
    await login(page, owner.account, owner.password)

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

test('首页和带页头按钮的页面之间来回切，不出未处理的错误', async ({ page }) => {
  // 首页不画页头；页头里的 #title-actions 被拆掉时，旧页面传送过去的按钮一更新就报错（开发模式会弹错误层挡住页面）。
  const pageErrors: string[] = []
  page.on('pageerror', error => pageErrors.push(error.message))
  await login(page, owner.account, owner.password)
  const nav = page.getByRole('navigation').first()
  for (let i = 0; i < 6; i++) {
    for (const [name, path] of [['收银', '/cashier'], ['首页', '/'], ['轮牌', '/rotation'], ['首页', '/']] as const) {
      await nav.getByRole('link', { name, exact: true }).click()
      await expect(page).toHaveURL(path)
    }
  }
  await expect(page.getByRole('link', { name: '收银', exact: true }).first()).toBeVisible()
  expect(pageErrors).toEqual([])
})
