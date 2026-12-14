import { expect, test, type Locator, type Page } from '@playwright/test'
import { api, apiLogin, login, owner, uniquePhone, uniqueSuffix } from './helpers'

// 只扣住这一次响应，后续请求照常返回；测试自己决定什么时候让旧响应回到页面。
async function holdResponse(page: Page, operation: string, reply?: { status: number, json: object }) {
  const ready = Promise.withResolvers<undefined>()
  const gate = Promise.withResolvers<undefined>()
  await page.route(`**/api/ops/${operation}`, async (route) => {
    const result = reply ?? { response: await route.fetch() }
    ready.resolve(undefined)
    await gate.promise
    await route.fulfill(result)
  }, { times: 1 })
  return { ready: ready.promise, release: () => gate.resolve(undefined) }
}

async function addAlias(dialog: Locator, alias: string) {
  const input = dialog.getByLabel('别名', { exact: true })
  await input.fill(alias)
  await input.press('Enter')
  await expect(dialog).toContainText(alias)
}

for (const failAlias of [false, true]) {
  test(`新建甲后打开乙：甲的${failAlias ? '别名写入失败不能把乙变成编辑甲' : '保存只写入当时提交的别名'}`, async ({ page }) => {
    const token = await apiLogin(owner.account, owner.password)
    const suffix = uniqueSuffix()
    const a = `甲${suffix}`
    const b = `乙${suffix}`
    await login(page, owner.account, owner.password)
    await page.goto('/staff')
    await expect(page.getByTestId('staff-row').first()).toBeVisible()
    const held = failAlias
      ? await holdResponse(page, 'set_staff_aliases', { status: 422, json: { detail: '别名没有保存' } })
      : await holdResponse(page, 'create_staff')
    const open = page.getByRole('button', { name: '新建员工', exact: true })
    const dialog = page.getByRole('dialog', { name: '新建员工', exact: true })

    async function fill(name: string) {
      await open.click()
      await dialog.getByLabel('姓名', { exact: true }).fill(name)
      await dialog.getByLabel('编号', { exact: true }).fill(name)
      await addAlias(dialog, `阿${name}`)
    }

    await fill(a)
    await dialog.getByRole('button', { name: '保存', exact: true }).click()
    await held.ready
    await dialog.getByRole('button', { name: '取消' }).click()
    await expect(dialog).toHaveCount(0)
    await fill(b)
    held.release()
    await expect(page.getByTestId('staff-row').filter({ hasText: a })).toBeVisible()
    await expect(dialog).toBeVisible()
    await expect(dialog.getByLabel('姓名', { exact: true })).toHaveValue(b)
    await expect(dialog).toContainText(`阿${b}`)
    const { staff } = await api<{ staff: { name: string, aliases: string[] }[] }>(token, 'list_staff', {})
    expect(staff.find(s => s.name === a)?.aliases).toEqual(failAlias ? [] : [`阿${a}`])
    expect(staff.some(s => s.name === b)).toBe(false)
  })
}

test('同一顾客关窗重开：只写提交的别名，不关闭新表单', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const saved = `已提交${suffix}`
  const draft = `新草稿${suffix}`
  const { customer } = await api(token, 'create_customer', { name: `顾客${suffix}`, phone: uniquePhone() })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const edit = page.getByRole('button', { name: '修改资料', exact: true })
  const dialog = page.getByRole('dialog', { name: '修改顾客资料', exact: true })
  const held = await holdResponse(page, 'update_customer_profile')
  await edit.click()
  await addAlias(dialog, saved)
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await held.ready
  await dialog.getByRole('button', { name: '取消' }).click()
  await expect(dialog).toHaveCount(0)
  await edit.click()
  await addAlias(dialog, draft)
  held.release()
  await expect(page.getByTestId('customer-aliases')).toHaveText(`也叫 ${saved}`)
  await expect(dialog).toBeVisible()
  await expect(dialog).toContainText(draft)
  await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeEnabled()
  expect((await api(token, 'get_customer', { id: customer.id })).aliases).toEqual([saved])
})

test('切换业绩区间后，不能用旧表的员工行打开新期间的明细', async ({ page }) => {
  await login(page, owner.account, owner.password)

  function summary(amount: string) {
    const row = {
      staff: { id: 'test-stylist', name: '小许' }, item_performance: amount, cash_performance: amount, card_performance: '0',
      consume_performance: '0', labor_performance: '0', sale_performance: '0', commission_total: '0', service_item_lines: 1,
      guest_total: '1', guest_designated: '0', guest_not_designated: '1', guest_male: '0', guest_female: '1'
    }
    return { rows: [row], totals: { ...row, staff: null } }
  }

  await page.route('**/api/ops/get_staff_report', route => route.fulfill({ json: summary('300') }))
  await page.route('**/api/ops/list_performance', (route) => {
    const day = route.request().postDataJSON().date_from
    const amount = day === '2025-03-01' ? '300.00' : '120.00'
    return route.fulfill({ json: { entries: [{
      id: day, kind: 'item', method: 'cash', item_name: '护理', business_date: day, amount,
      paid_amount: amount, ratio: 100, category_ratio: 100, reversal: false
    }] } })
  })
  await page.route('**/api/ops/list_commissions', route => route.fulfill({ json: { entries: [] } }))
  await page.goto('/reports/staff?from=2025-03-01&to=2025-03-31')
  const row = page.getByTestId('staff-table').locator('tr[data-staff=小许]')
  const detail = page.getByTestId('staff-detail')
  await expect(row).toContainText('¥300')
  await row.click()
  await expect(detail).toContainText('项目 ¥300')
  const held = await holdResponse(page, 'get_staff_report', { status: 200, json: summary('120') })
  await page.getByTestId('range-earlier').click()
  await held.ready
  await expect(row).toHaveCount(0)
  await expect(detail).toHaveCount(0)
  held.release()
  await expect(row).toContainText('¥120')
  await row.click()
  await expect(detail).toContainText('项目 ¥120')
  await expect(detail.getByTestId('staff-performance-list')).toContainText('2025-02-01')
  await expect(detail.getByTestId('staff-performance-list')).toContainText('¥120.00')

  // 换回原来区间时，即使服务返回 200 但正文损坏，也不能恢复上期的表格。
  await page.route('**/api/ops/get_staff_report', route => route.fulfill({
    status: 200, contentType: 'application/json', body: '{'
  }), { times: 1 })
  await page.getByTestId('range-later').click()
  const error = page.getByTestId('load-error')
  await expect(error).toContainText('报表加载失败')
  await expect(row).toHaveCount(0)
  await error.getByRole('button', { name: '重试', exact: true }).click()
  await expect(row).toContainText('¥300')
})

test('交错添加关键词和公众号，迟到的旧名单不删新行，提交后输入的下一项还在', async ({ page }) => {
  const suffix = uniqueSuffix()
  const word = `卷发${suffix}`
  const account = `美业${suffix}`
  await login(page, owner.account, owner.password)
  await page.goto('/settings/trends')
  const keywords = page.locator('[data-setting=trend_keywords]')
  const accounts = page.locator('[data-setting=trend_accounts]')
  const input = keywords.getByRole('textbox', { name: '新关键词' })
  const send = keywords.getByRole('button', { name: '添加', exact: true })
  await input.fill(word)
  const adding = await holdResponse(page, 'add_trend_keywords')
  const old = await holdResponse(page, 'list_trend_accounts')
  await send.click()
  await adding.ready
  await input.fill('下一条关键词')
  adding.release()
  await old.ready
  await accounts.getByRole('textbox', { name: '新公众号' }).fill(account)
  await accounts.getByRole('button', { name: '添加', exact: true }).click()
  const added = accounts.getByTestId('trend-list-row').filter({ hasText: account })
  await expect(added).toBeVisible()
  old.release()
  // 第一条添加必须等刷新返回才解除 saving；等它恢复可点再检查两张名单。
  await expect(send).toBeEnabled()
  await expect(input).toHaveValue('下一条关键词')
  await expect(added).toBeVisible()
  await keywords.getByRole('button', { name: `删除 ${word}`, exact: true }).click()
  await expect(keywords.getByText(word, { exact: true })).toHaveCount(0)
  await accounts.getByRole('button', { name: `删除 ${account}`, exact: true }).click()
  await expect(added).toHaveCount(0)
})

for (const reopen of [false, true]) {
  test(`商家后台的旧输入回包不清空${reopen ? '新会话的输入' : '同一会话里接着输入的字'}`, async ({ page }) => {
    await login(page, owner.account, owner.password)
    await page.route('**/api/ops/list_platform_connections', route => route.fulfill({ json: {
      enabled: true, platforms: [{ platform: 'meituan', label: '美团', status: 'not_connected' }]
    } }))
    let session = 0
    await page.route('**/api/ops/start_platform_login', route => route.fulfill({ json: { session_id: String(++session) } }))
    await page.route('**/api/ops/screenshot_platform_login', route => route.fulfill({ json: {
      png: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII='
    } }))
    await page.route('**/api/ops/type_platform_login', route => route.fulfill({ json: {} }))
    const held = await holdResponse(page, 'type_platform_login', { status: 200, json: {} })
    await page.goto('/settings/platforms')
    const open = page.getByRole('button', { name: '连接美团', exact: true })
    const dialog = page.getByRole('dialog', { name: '连接美团', exact: true })
    const input = dialog.getByLabel('输入到登录页')
    const send = dialog.getByRole('button', { name: '输入', exact: true })
    await open.click()
    await input.fill('第一条')
    await send.click()
    await held.ready
    if (reopen) {
      await dialog.getByRole('button', { name: '取消' }).click()
      await expect(dialog).toHaveCount(0)
      await open.click()
    }
    await input.fill('第二条')
    const late = page.waitForResponse('**/api/ops/type_platform_login')
    held.release()
    await (await late).finished()
    await expect(dialog.getByRole('button', { name: '回车', exact: true })).toBeEnabled()
    await expect(input).toHaveValue('第二条')
    const sent = page.waitForRequest('**/api/ops/type_platform_login')
    await send.click()
    expect((await sent).postDataJSON()).toMatchObject({ session_id: reopen ? '2' : '1', text: '第二条' })
    await expect(input).toHaveValue('')
  })
}

test('AI 用量重试遇到损坏的响应，还能再试并读到合计', async ({ page }) => {
  await login(page, owner.account, owner.password)
  let calls = 0
  await page.route('**/api/ops/ai_usage_summary', (route) => {
    calls++
    if (calls === 1) return route.fulfill({ status: 503, json: { detail: '暂时不可用' } })
    if (calls === 2) return route.fulfill({ status: 200, contentType: 'application/json', body: '{' })
    return route.continue()
  })
  await page.goto('/settings/ai')
  const usage = page.locator('[data-setting=ai_usage]')
  await expect(usage).toContainText('暂时不可用')
  const retry = usage.getByRole('button', { name: '重试', exact: true })
  await retry.click()
  await expect(usage).toContainText('操作失败')
  await expect(retry).toBeEnabled()
  await retry.click()
  await expect(usage.locator('[data-usage-total]')).toContainText('合计')
  expect(calls).toBe(3)
})
