import { expect, test, type Page } from '@playwright/test'
import { checkoutOrder, createStaff, openOrder, ownerToken, seedShop } from './fixtures/seed'
import { abortOnce, deferred, holdOp, loginOwner, releaseStale } from './fixtures/ui'
import { api, cash, login, menuAction, uniqueSuffix } from './helpers'

// 员工名册的一行，按姓名精确找。
function staffRow(page: Page, name: string) {
  return page.getByTestId('staff-row').filter({ has: page.getByText(name, { exact: true }) })
}

// 员工详情：档案在页头的按钮里改，角色和登录账号在「资料」那一行里改。
const EDIT_BUTTONS = { 档案: '修改档案', 角色: '修改角色', 账号: '修改登录账号' } as const

const openEditor = (page: Page, kind: keyof typeof EDIT_BUTTONS) => page.getByRole('button', { name: EDIT_BUTTONS[kind], exact: true }).click()

test('员工页迟到的旧列表不覆盖第二次保存', async ({ page }) => {
  await loginOwner(page, '/staff')
  await expect(page.getByTestId('staff-row').first()).toBeVisible()
  const gate = await holdOp(page, 'list_staff', { once: true })
  const first = `第一次${Date.now().toString(36)}`
  const second = `${first}第二次`

  async function save(name: string) {
    await page.getByRole('button', { name: '新建员工', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: '新建员工', exact: true })
    await dialog.getByLabel('姓名', { exact: true }).fill(name)
    await dialog.getByLabel('编号', { exact: true }).fill(`编号${name}`)
    await dialog.getByRole('button', { name: '保存', exact: true }).click()
    await expect(dialog).toHaveCount(0)
  }

  await save(first)
  await gate.ready
  await save(second)
  await expect(page.getByText(second, { exact: true })).toBeVisible()
  await releaseStale(page, 'list_staff', gate)
  await expect(page.getByText(second, { exact: true })).toBeVisible()
})

for (const kind of ['档案', '角色', '账号'] as const) {
  test(`员工${kind}旧保存只刷新详情，不关闭重新打开的窗口`, async ({ page }) => {
    const token = await ownerToken()
    const suffix = uniqueSuffix()
    const a = await createStaff(token, `员工甲${suffix}`, `甲${suffix}`)
    await loginOwner(page, `/staff/${a.id}`)
    await expect(page.getByRole('heading', { level: 1, name: a.name })).toBeVisible()
    const blocked = deferred()
    const pending = deferred()
    const op = kind === '档案' ? 'update_staff' : kind === '角色' ? 'set_staff_roles' : 'set_staff_login'
    await page.route(`**/api/ops/${op}`, async (route) => {
      const response = await route.fetch()
      expect(response.ok()).toBe(true)
      // 回包前再改变甲的编号，详情刷新必须读到这个值。
      await api(token, 'update_staff', { staff_id: a.id, name: kind === '档案' ? `${a.name}改` : a.name, number: `刷新${suffix}` })
      pending.resolve()
      await blocked.promise
      await route.fulfill({ response })
    })
    await openEditor(page, kind)
    const title = kind === '档案' ? '修改档案' : `${kind === '角色' ? '设置角色' : '登录账号'}：${a.name}`
    const dialog = page.getByRole('dialog', { name: title, exact: true })
    if (kind === '档案') await dialog.getByLabel('姓名', { exact: true }).fill(`${a.name}改`)
    if (kind === '账号') {
      await dialog.getByLabel('账号', { exact: true }).fill(`guard-${suffix}`)
      await dialog.getByLabel('新密码（至少 8 位）', { exact: true }).fill('guard-password')
    }
    await dialog.getByRole('button', { name: '保存', exact: true }).click()
    await pending.promise
    await dialog.getByRole('button', { name: '关闭', exact: true }).click()
    await expect(dialog).toHaveCount(0)
    // 重新打开同一个窗口：迟到的旧保存只刷新详情，不关它、不报成功。
    await openEditor(page, kind)
    await expect(dialog).toBeVisible()
    if (kind === '档案') await dialog.getByLabel('编号', { exact: true }).fill(`新开${suffix}`)
    blocked.resolve()
    await expect(page.getByTestId('staff-fields')).toContainText(`刷新${suffix}`)
    await expect(dialog).toBeVisible()
    if (kind === '档案') await expect(dialog.getByLabel('编号', { exact: true })).toHaveValue(`新开${suffix}`)
    await expect(page.getByText(kind === '档案' ? '已保存' : kind === '角色' ? '角色已更新' : '登录账号已设置', { exact: true })).toHaveCount(0)
  })
}

test('新建员工断网后恢复并可重试', async ({ page }) => {
  await loginOwner(page, '/staff')
  await page.getByRole('button', { name: '新建员工', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '新建员工', exact: true })
  const name = `重试员工${Date.now()}`
  await dialog.getByLabel('姓名', { exact: true }).fill(name)
  await dialog.getByLabel('编号', { exact: true }).fill(`编号${name}`)
  await abortOnce(page, 'create_staff')
  const button = dialog.getByRole('button', { name: '保存', exact: true })
  await button.click()
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await expect(button).toBeEnabled()
  await button.click()
  await expect(dialog).toHaveCount(0)
  await expect(page.getByText(name, { exact: true })).toBeVisible()
})

test('员工名册第一次没读出来时原地给重试，点了就出来', async ({ page }) => {
  await loginOwner(page)
  await abortOnce(page, 'list_staff')
  await page.goto('/staff')
  const failed = page.getByTestId('load-error')
  await expect(failed).toContainText('员工加载失败')
  await failed.getByRole('button', { name: '重试', exact: true }).click()
  await expect(failed).toHaveCount(0)
  await expect(page.getByTestId('staff-row').first()).toBeVisible()
})

test('员工档案可以设置顾客在小程序预约', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const created = await createStaff(token, `可约员工${suffix}`, suffix)
  await loginOwner(page, '/staff')
  // 点一行进员工详情，标题上面的返回回到名册。
  await staffRow(page, created.name).click()
  await expect(page).toHaveURL(`/staff/${created.id}`)
  const field = page.locator('[data-field="小程序预约"]')
  await expect(field).toHaveText('不开放')
  await openEditor(page, '档案')
  const dialog = page.getByRole('dialog', { name: '修改档案', exact: true })
  const checkbox = dialog.getByRole('switch', { name: '顾客可在小程序预约', exact: true })
  await expect(checkbox).not.toBeChecked()
  await checkbox.check()
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expect(field).toHaveText('开放')
  await page.getByTestId('parent-crumb').click()
  await expect(page).toHaveURL('/staff')
})

test('一个人身兼几个岗位和角色，名册和详情都写全', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const { roles } = await api<{ roles: { id: string, name: string }[] }>(token, 'list_role_options', {})
  const ids = ['店长', '发型师'].map(name => roles.find(r => r.name === name)!.id)
  const created = await createStaff(token, `兼职员工${suffix}`, suffix, ids)
  await loginOwner(page, '/staff')
  const row = staffRow(page, created.name)
  for (const job of ['店长', '发型师']) await expect(row.getByTestId('staff-jobs')).toContainText(job)
  await row.click()
  for (const job of ['店长', '发型师']) await expect(page.locator('[data-field="角色"]')).toContainText(job)
})

test('员工名册默认只列在职，停用的收在「已停用」里，点进去可以恢复', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const kept = await createStaff(token, `在职员工${suffix}`, `在${suffix}`)
  const gone = await createStaff(token, `停用员工${suffix}`, `停${suffix}`)
  await api(token, 'deactivate_staff', { staff_id: gone.id })
  await loginOwner(page, '/staff')
  await expect(staffRow(page, kept.name)).toBeVisible()
  await expect(staffRow(page, gone.name)).toHaveCount(0)
  await page.getByRole('button', { name: /^已停用 \d+ 人$/ }).click()
  await page.getByTestId('staff-idle').getByRole('link', { name: gone.name }).click()

  const title = page.getByRole('heading', { level: 1 })
  await expect(title).toContainText('已停用')
  await expect(page.locator('[data-field="登录账号"]')).toHaveText('未开通账号')
  await menuAction(page, page.getByRole('main').getByRole('button', { name: '更多', exact: true }), '恢复')
  await expect(page.getByText('已恢复', { exact: true })).toBeVisible()
  await expect(title).not.toContainText('已停用')
  await page.goto('/staff')
  await expect(staffRow(page, gone.name)).toBeVisible()
})

test('有业绩但工资都是零：写未设置提成，大数字换成项目业绩；月初还没业绩时照常写工资', async ({ page }) => {
  let performance = '1200.00'
  await page.route('**/api/ops/get_payroll', async (route) => {
    const response = await route.fetch()
    const payroll = await response.json()
    await route.fulfill({ response, json: { ...payroll, locked: false, lines: [], totals: { ...payroll.totals, total: '0.00' } } })
  })
  await page.route('**/api/ops/get_staff_report', async (route) => {
    const response = await route.fetch()
    const report = await response.json()
    await route.fulfill({ response, json: { ...report, totals: { ...report.totals, item_performance: performance } } })
  })
  await loginOwner(page, '/staff')
  await expect(page.getByTestId('pay-unset')).toContainText('未设置底薪和提成')
  await expect(page.getByTestId('pay-unset').getByRole('link', { name: '设置提成', exact: true })).toBeVisible()
  await expect(page.getByRole('main')).toContainText('¥1,200.00')
  await expect(page.getByTestId('staff-row').locator('td[data-col="total"]')).toHaveCount(0)

  performance = '0.00'
  await page.reload()
  await expect(page.getByTestId('staff-row').first()).toBeVisible()
  await expect(page.getByTestId('pay-unset')).toHaveCount(0)
})

test('新建员工空着保存：写清哪格没填；编号重复也写在编号那一格', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  await createStaff(token, `占号${suffix}`, `占${suffix}`)
  await loginOwner(page, '/staff')
  await page.getByRole('button', { name: '新建员工', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '新建员工', exact: true })
  const save = dialog.getByRole('button', { name: '保存', exact: true })
  await save.click()
  await expect(dialog.locator('[data-field="name"]')).toContainText('请填写姓名')
  await expect(dialog.locator('[data-field="number"]')).toContainText('请填写编号')
  await expect(dialog.getByLabel('姓名', { exact: true })).toBeFocused()
  await dialog.getByLabel('姓名', { exact: true }).fill(`重号${suffix}`)
  await dialog.getByLabel('编号', { exact: true }).fill(`占${suffix}`)
  await save.click()
  await expect(dialog.locator('[data-field="number"]')).toContainText('员工编号已存在')
  await expect(dialog).toBeVisible()
})

test('员工详情列出做过的项目和服务过的顾客，点名字进顾客档案', async ({ page }) => {
  const { token, staff: stylist, item, customer } = await seedShop('累计')
  const order = await openOrder(token, { customerId: customer.id, designated: true, itemId: item.id, staffId: stylist.id })
  await checkoutOrder(token, order.id, cash(order.net))

  // 发型师本人看得到自己的累计；刚做一单，用时不画。
  await login(page, stylist.account, stylist.password)
  await page.goto(`/staff/${stylist.id}`)
  const items = page.getByTestId('staff-items')
  await expect(items.getByRole('listitem')).toHaveText([new RegExp(`${item.name}.*主做 1 次`)])
  await items.getByRole('button', { name: '统计口径' }).click()
  await expect(page.getByTestId('page-basis-text')).toContainText('满 20 单后显示用时')
  await page.keyboard.press('Escape')
  await expect(items).not.toContainText('记录不足')
  const customers = page.getByTestId('staff-customers')
  await expect(customers.locator('dd')).toHaveText(['1 位', '1 位'])

  // 攒够单以后：写现在的用时，和全店、和自己之前比；没攒够的那项写记录不足。
  const row = { item_id: item.id, item_name: item.name, lead_count: 60, assist_count: 0 }
  await page.route('**/api/ops/get_staff_history', route => route.fulfill({ json: {
    items: [
      { ...row, timing: { samples: 30, minutes: 38, previous_minutes: 44, store_minutes: 42 } },
      { ...row, item_id: customer.id, item_name: '烫发', lead_count: 3, timing: { samples: 3, minutes: null, previous_minutes: null, store_minutes: null } }
    ],
    customers: { served: 1, designated: 1, repeat: 1 },
    regulars: [{ customer_id: customer.id, name: customer.name, visits: 2, last_visit: '2026-01-05' }]
  } }))
  await page.reload()
  await expect(items.getByRole('listitem').first()).toContainText('38 分钟')
  await expect(items.getByRole('listitem').first()).toContainText('全店 42 分钟，比之前快 6 分钟')
  await expect(items.getByRole('listitem').last()).toContainText('记录不足')
  await customers.getByRole('link', { name: new RegExp(customer.name) }).click()
  await expect(page).toHaveURL(new RegExp(`/customers/${customer.id}`))
  await expect(page.getByRole('heading', { level: 1, name: customer.name })).toBeVisible()
})

test('员工的项目和顾客记录读取失败时可以重试', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const staff = await createStaff(token, `员工${suffix}`, `累${suffix}`)
  await abortOnce(page, 'get_staff_history')
  await loginOwner(page, `/staff/${staff.id}`)
  const error = page.getByTestId('load-error').filter({ hasText: '项目和顾客记录加载失败' })
  await error.getByRole('button', { name: '重试', exact: true }).click()
  // 新来的人两边都是空的，读到以后整块不出现，直接看这个月。
  await expect(error).toHaveCount(0)
  await expect(page.getByTestId('staff-history')).toHaveCount(0)
  await expect(page.getByTestId('pay-total')).toBeVisible()
})

test('看过的员工再点开先显示上次的，读到新的原地换；这次没读到就写加载失败', async ({ page }) => {
  const { token, staff: stylist, item, customer } = await seedShop('回看')
  const order = await openOrder(token, { customerId: customer.id, itemId: item.id, staffId: stylist.id })
  await checkoutOrder(token, order.id, cash(order.net))
  await loginOwner(page, '/staff')
  const open = () => staffRow(page, stylist.name).getByRole('link', { name: stylist.name, exact: true }).click()
  const back = () => page.getByTestId('parent-crumb').click()
  const items = page.getByTestId('staff-items')
  await open()
  await expect(items).toContainText('主做 1 次')

  const again = await openOrder(token, { customerId: customer.id, itemId: item.id, staffId: stylist.id })
  await checkoutOrder(token, again.id, cash(again.net))
  await back()
  // 鼠标路过别人那一行也会提前读，只拦这一位的。
  const gate = await holdOp(page, 'get_staff_history', { once: true, match: body => body.staff_id === stylist.id })
  await open()
  // 新的还在路上：先看到上次的，不画占位。
  await expect(items).toContainText('主做 1 次')
  await expect(page.getByTestId('list-skeleton')).toHaveCount(0)
  gate.release()
  await expect(items).toContainText('主做 2 次')

  await back()
  await expect(staffRow(page, stylist.name)).toBeVisible()
  await page.route('**/api/ops/get_staff_history', route => route.abort())
  await open()
  await expect(page.getByTestId('load-error').filter({ hasText: '项目和顾客记录加载失败' })).toBeVisible()
  await expect(items).toHaveCount(0)
})

test('鼠标停在名册上就先读，点进去每样只读一次', async ({ page }) => {
  const { staff: stylist, customer } = await seedShop('提前')
  await loginOwner(page, '/staff')
  const calls: string[] = []
  page.on('request', (request) => {
    const op = request.url().split('/api/ops/')[1]
    if (op) calls.push(op)
  })
  const count = (op: string) => calls.filter(call => call === op).length

  // 页面有常开的推送连接，等不到网络空闲：半秒内没有新请求就算读完。
  async function settled() {
    let before = -1
    await expect.poll(() => {
      const quiet = calls.length === before
      before = calls.length
      return quiet
    }, { intervals: [500] }).toBe(true)
  }

  async function hoverThenOpen(row: ReturnType<typeof staffRow>, name: string, early: string[]) {
    await expect(row).toBeVisible()
    await settled()
    calls.length = 0
    await row.hover()
    await expect.poll(() => early.filter(op => !count(op))).toEqual([])
    await row.getByText(name, { exact: true }).click()
    await expect(page.getByRole('heading', { level: 1, name })).toBeVisible()
    await settled()
    expect(early.filter(op => count(op) !== 1)).toEqual([])
  }

  await hoverThenOpen(staffRow(page, stylist.name), stylist.name, ['get_settings', 'list_staff', 'get_staff_history', 'get_payroll', 'list_base_salaries', 'list_payroll_adjustments'])

  await page.goto('/customers')
  await page.getByLabel('搜索顾客', { exact: true }).fill(customer.name)
  const row = page.getByTestId('customer-row').filter({ hasText: customer.name })
  await hoverThenOpen(row, customer.name, ['get_settings', 'get_customer', 'list_customer_overview', 'list_service_history', 'list_customer_cards'])
})

test('助理看自己的业绩：客数是零写「—」，写「暂无主做的顾客」；没设提成方案写「未设置」', async ({ page }) => {
  const { staff } = await seedShop('协助')
  let missing = true
  await page.route('**/api/ops/get_staff_report', async (route) => {
    const response = await route.fetch()
    const report = await response.json()
    const row = { ...report.totals, staff: { id: staff.id, name: staff.name }, item_performance: '300.00', commission_total: '0.00', service_item_lines: 1191, guest_total: '0', guest_designated: '0' }
    await route.fulfill({ response, json: { rows: [row], totals: { ...row, staff: null } } })
  })
  await page.route('**/api/ops/list_commissions', async (route) => {
    const response = await route.fetch()
    await route.fulfill({ response, json: { ...await response.json(), entries: [], total: '0.00', scheme_missing: missing } })
  })
  await page.route('**/api/ops/get_staff_history', route => route.fulfill({ json: {
    items: [{ item_id: staff.id, item_name: '烫发', lead_count: 0, assist_count: 191, timing: { samples: 0, minutes: null, previous_minutes: null, store_minutes: null } }],
    customers: { served: 0, designated: 0, repeat: 0 }, regulars: []
  } }))
  await login(page, staff.account, staff.password)
  const today = page.getByTestId('commission-unset')
  await expect(today).toHaveText(/提成\s*未设置/)
  await page.goto(`/staff/${staff.id}`)
  const month = page.getByTestId('staff-summary')
  await expect(month).toContainText(/服务项次\s*1,191\s*次/)
  await expect(month).toContainText(/预计提成\s*—\s*未设置提成方案/)
  await expect(month).toContainText(/服务顾客\s*—\s*本月没有主做/)
  await expect(month).not.toContainText('指定')
  await expect(page.getByTestId('staff-history')).toContainText('暂无主做的顾客')

  // 设了方案、这个月确实没有提成：照常写零。
  missing = false
  await page.reload()
  await expect(month).toContainText(/预计提成\s*¥0/)
  // 页面上的数到了，别的请求可能还在回：等它们回完再收尾。
  await page.unrouteAll({ behavior: 'wait' })
})
