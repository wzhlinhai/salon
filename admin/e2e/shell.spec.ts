import { expect, test, type Locator } from '@playwright/test'
import { navItems } from '../app/utils/nav'
import { assertRedlines } from './fixtures/redline'
import { getBusinessDate, ownerToken } from './fixtures/seed'
import { loginOwner } from './fixtures/ui'
import { hire, login, navLink, openNav } from './helpers'

test('侧栏七个入口，点了就到，旧网址算在并进去的那一项；搜索图标不靠 Iconify 也画得出', async ({ page }) => {
  const iconifyRequests: string[] = []
  page.on('request', (request) => {
    if (/iconify/.test(new URL(request.url()).hostname)) iconifyRequests.push(request.url())
  })
  await loginOwner(page)

  const nav = page.getByTestId('side-nav')
  await expect(nav.locator('[data-nav-label]')).toHaveText(['今天', '预约', '收银', '顾客', '员工', '经营', '设置'])
  await expect(nav.locator('[aria-current="page"] [data-nav-label]')).toHaveText('今天')
  await openNav(page, '员工')
  await expect(page).toHaveURL(/\/staff$/)
  await page.goto('/orders')
  await expect(nav.locator('[aria-current="page"] [data-nav-label]')).toHaveText('收银')

  const search = page.getByRole('button', { name: '搜索', exact: true })
  // 图标没打包进来时按钮还在，但里面是空的。
  await expect(search.locator('svg > *')).not.toHaveCount(0)
  await search.click()
  await expect(page.getByRole('dialog', { name: '搜索', exact: true })).toBeVisible()
  expect(iconifyRequests).toEqual([])
})

// 手机布局等电脑端七页做完再按新结构重写这两条。
test.fixme('手机底栏五格等宽，店面的五页一屏放得下，靠后的页面当前这项在屏幕里', async ({ page }) => {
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

test.fixme('手机上规则从右上角菜单里进，下面的页顶条是返回键加标题，主按钮在底栏上面', async ({ page }) => {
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

test('登录页的问候跟着钟点换，开着过夜到早上不还是晚上好', async ({ browser }) => {
  const context = await browser.newContext({ storageState: { cookies: [], origins: [] } })
  const page = await context.newPage()
  await page.clock.install({ time: new Date('2026-12-30T23:10:00+08:00') })
  await page.goto('/login')
  const greeting = page.getByTestId('login-greeting')
  await expect(greeting).toHaveText('晚上好，夜猫子')
  await page.clock.fastForward('09:00:00')
  await expect(greeting).toHaveText('早，新的一天')
  await context.close()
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

test('页面骨架：每页顶上一行标题，左边缘和今天页的日期对齐，换页时正文宽度不变，横纵红线对齐', async ({ page }) => {
  // 要把导航里每一页都打开一遍，开发服务器上第一次编译慢，默认的 60 秒不够。
  test.setTimeout(150_000)
  await page.setViewportSize({ width: 1366, height: 900 })
  await loginOwner(page)
  await expect(page.getByTestId('page-header')).toBeHidden()
  await expect(page.getByTestId('home-greeting')).toBeVisible()
  const main = page.locator('#main')
  const left = (heading: Locator) => heading.evaluate(element => Math.round(element.getBoundingClientRect().left))
  const right = () => main.evaluate(element => Math.round(element.getBoundingClientRect().right))
  const homeLeft = await left(page.getByTestId('home-greeting'))
  const homeRight = await right()
  await assertRedlines(page, '/ (1366)')

  const pages = navItems.filter(n => n.to !== '/')
  for (const item of pages) {
    await page.goto(item.to)
    const heading = page.getByRole('heading', { level: 1, name: item.label, exact: true })
    await expect(heading, item.to).toHaveCount(1)
    expect(await right(), item.to).toBe(homeRight)
    if (item.to !== '/bookings' && item.to !== '/settings') {
      await expect(heading, item.to).toBeVisible()
      expect(await left(heading), item.to).toBe(homeLeft)
    }
    if (item.to === '/settings') await expect(page.getByTestId('settings-search')).toBeVisible()
    await assertRedlines(page, `${item.to} (1366)`)
  }

  // 窄桌面（<=1150px）收起成纯图标侧栏，图标中心和左下角头像中心照样对齐、不横向溢出。
  await page.setViewportSize({ width: 1024, height: 768 })
  await page.goto('/')
  await expect(page.getByTestId('home-greeting')).toBeVisible()
  await assertRedlines(page, '/ (1024)')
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
  expect(desktop.y).toBeGreaterThanOrEqual(bottomOf((await page.getByTestId('page-scroll').boundingBox())!))
  await expect(page.getByTestId('say-input')).toBeVisible()
  // 键盘走到输入框要看得见焦点框，画在整条胶囊上。
  await page.getByTestId('say-input').focus()
  await expect(page.getByTestId('say-form')).toHaveCSS('outline-style', 'solid')

  await page.setViewportSize({ width: 1366, height: 900 })
  await expect(fab).toBeVisible()

  // 电脑上从输入框的位置往上长，不挡后面的页面：点导航照常换页，面板还开着；Esc 关掉。
  const form = (await page.getByTestId('say-form').boundingBox())!
  await fab.click()
  const panel = page.getByRole('dialog', { name: '问 AI' })
  await expect(panel.getByTestId('ai-input')).toBeFocused()
  await expect.poll(async () => {
    const box = (await panel.boundingBox())!
    return [Math.round(box.x - form.x), Math.round(bottomOf(box) - bottomOf(form))]
  }).toEqual([0, 0])
  await navLink(page, '顾客').click()
  await expect(page).toHaveURL('/customers')
  await expect(panel).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(panel).toHaveCount(0)
})

test('今天和带页头按钮的页面之间来回切，不出未处理的错误', async ({ page }) => {
  // 今天不画页头；页头里的 #title-actions 被拆掉时，旧页面传送过去的按钮一更新就报错（开发模式会弹错误层挡住页面）。
  const pageErrors: string[] = []
  page.on('pageerror', error => pageErrors.push(error.message))
  await loginOwner(page)
  for (let i = 0; i < 6; i++) {
    for (const [name, path] of [['收银', '/cashier'], ['今天', '/'], ['员工', '/staff'], ['今天', '/']] as const) {
      await navLink(page, name).click()
      await expect(page).toHaveURL(path)
    }
  }
  await expect(navLink(page, '收银')).toBeVisible()
  expect(pageErrors).toEqual([])
})
