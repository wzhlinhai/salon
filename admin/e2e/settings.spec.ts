import { expect, test, type Locator, type Page } from '@playwright/test'
import { ownerToken } from './fixtures/seed'
import { addDays, choose, deferred, holdOp, loginOwner, loginRole, releaseStale } from './fixtures/ui'
import { api } from './helpers'

function settingCard(page: Page, key: string) {
  return page.locator(`[data-setting=${key}]`)
}

function section(page: Page, id: string) {
  return page.getByTestId(`settings-section-${id}`)
}

async function openEditor(page: Page, key: string) {
  const card = settingCard(page, key)
  await card.getByRole('button', { name: '修改', exact: true }).click()
  return card
}

async function tomorrowFromMin(scope: Page | Locator) {
  return addDays((await scope.getByLabel('生效日期').getAttribute('min'))!, 1)
}

async function fillBusinessDayEnd(page: Page, time: string, date: string) {
  await page.getByLabel('时间', { exact: true }).fill(time)
  await page.getByLabel('生效日期').fill(date)
}

async function saveWithDate(page: Page, date: string, dialogName?: string, button = '保存') {
  await page.getByLabel('生效日期', { exact: true }).fill(date)
  await page.getByRole('button', { name: button, exact: true }).click()
  if (dialogName) await expect(page.getByRole('dialog', { name: dialogName, exact: true })).toHaveCount(0)
}

async function saveBusinessDayEnd(page: Page, time: string, date?: string) {
  await openEditor(page, 'business_day_end')
  const tomorrow = date ?? await tomorrowFromMin(page)
  await fillBusinessDayEnd(page, time, tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  return tomorrow
}

// 只核对页面实际交出的修改，不改共用门店的售后期限和业绩比例。
async function openCaptured(page: Page, path: string) {
  await loginOwner(page)
  const writes: unknown[] = []
  await page.route('**/api/ops/change_setting*', async (route) => {
    const body = route.request().postDataJSON()
    writes.push(body)
    await route.fulfill({ json: body })
  })
  await page.goto(path)
  return writes
}

async function expectBlankNumberRejected(dialog: Locator, input: Locator) {
  const save = dialog.getByRole('button', { name: '保存', exact: true })
  await input.fill('')
  await expect(save).toBeDisabled()
  await expect(input).toHaveAttribute('aria-invalid', 'true')
  await expect(dialog.getByText('请填写数字')).toBeVisible()
  await save.dispatchEvent('click')
  return save
}

test('各设置使用自己的选项标签', async ({ page }) => {
  await loginOwner(page, '/settings/rotation')
  await openEditor(page, 'rotation_skip_when_serving_designated')
  await expect(page.getByRole('dialog', { name: '修改点牌跳牌' })).toContainText('系统默认：自动跳过')
})

// #27：老板修改设置并指定生效日期，页面显示已安排的修改和修改记录。
test('老板安排明天起的营业日结束时间，并在修改记录里看到', async ({ page }) => {
  await loginOwner(page, '/settings/business')
  const tomorrow = await saveBusinessDayEnd(page, '02:00')
  await expect(page.getByText(`${tomorrow} 起改为 02:00`)).toBeVisible()
  await section(page, 'changes').click()
  await expect(page).toHaveURL('/settings/changes')
  // 别的用例同时在改别的设置，修改记录的第一行不一定是这一条：找写着这次改动的那一行。
  const row = page.locator('table tbody tr').filter({ hasText: '营业日结束时间' }).filter({ hasText: tomorrow })
  await expect(row.first()).toContainText('02:00')
})

test('店长能看到设置和系统默认做法，但不能修改', async ({ page }) => {
  await loginRole(page, '店长', '/settings/business')
  const card = settingCard(page, 'business_hours')
  await expect(card).toContainText('营业时段')
  await expect(card.getByRole('button', { name: '修改' })).toHaveCount(0)
  await expect(section(page, 'changes')).toBeVisible()
})

test('看不了修改记录的人目录里没有这一组，直接打地址回到第一组', async ({ page }) => {
  await loginRole(page, '发型师', '/settings')
  await expect(section(page, 'business')).toBeVisible()
  await expect(section(page, 'changes')).toHaveCount(0)
  await page.goto('/settings/changes')
  await expect(page).toHaveURL('/settings')
  await expect(settingCard(page, 'store_name')).toBeVisible()
  await expect(page.getByTestId('settings-changes')).toHaveCount(0)
})

test('设置页迟到的旧 get_settings 不覆盖新结果', async ({ page }) => {
  await loginOwner(page, '/settings/business')
  const card = settingCard(page, 'business_day_end')
  await expect(card).toBeVisible()
  const held = await holdOp(page, 'get_settings', { once: true })
  const tomorrow = await saveBusinessDayEnd(page, '01:15')
  await held.ready
  await expect(page.getByRole('dialog', { name: '修改营业日结束时间', exact: true })).toHaveCount(0)
  await saveBusinessDayEnd(page, '02:15', tomorrow)
  await expect(card).toContainText(`${tomorrow} 起改为 02:15`)
  await releaseStale(page, 'get_settings', held)
  await expect(card).toContainText(`${tomorrow} 起改为 02:15`)
  await expect(card).not.toContainText(`${tomorrow} 起改为 01:15`)
})

test('设置页顾客来源迟到的旧列表不覆盖第二次保存', async ({ page }) => {
  const token = await ownerToken()
  const seed = await api(token, 'create_customer_source', { name: `来源种子${Date.now()}` })
  await loginOwner(page, '/settings/sources')
  const card = settingCard(page, 'customer_sources')
  await expect(card.getByRole('textbox', { name: `顾客来源 ${seed.name}`, exact: true })).toHaveValue(seed.name)
  const held = await holdOp(page, 'list_customer_sources', { once: true })
  const first = `第一次${Date.now()}`
  const second = `${first}第二次`

  async function save(name: string) {
    await card.getByLabel('新顾客来源', { exact: true }).fill(name)
    await card.getByRole('button', { name: '添加', exact: true }).click()
    await expect(card.getByLabel('新顾客来源', { exact: true })).toHaveValue('')
  }

  await save(first)
  await held.ready
  await save(second)
  const secondBox = card.getByRole('textbox', { name: `顾客来源 ${second}`, exact: true })
  await expect(secondBox).toHaveValue(second)
  await releaseStale(page, 'list_customer_sources', held)
  await expect(secondBox).toHaveValue(second)
})

test('设置旧保存只刷新列表，不关闭另一个设置窗口', async ({ page }) => {
  await loginOwner(page, '/settings/business')
  const card = await openEditor(page, 'business_day_end')
  const tomorrow = await tomorrowFromMin(page)
  const held = await holdOp(page, 'change_setting')
  await fillBusinessDayEnd(page, '03:45', tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await held.ready
  const endDialog = page.getByRole('dialog', { name: '修改营业日结束时间', exact: true })
  await endDialog.getByRole('button', { name: '关闭', exact: true }).click()
  await expect(endDialog).toHaveCount(0)
  await openEditor(page, 'business_hours')
  const dialog = page.getByRole('dialog', { name: '修改营业时段', exact: true })
  await expect(dialog.getByLabel('开门', { exact: true })).toBeVisible()
  const open = await dialog.getByLabel('开门', { exact: true }).inputValue()
  held.release()
  await expect(card).toContainText(`${tomorrow} 起改为 03:45`)
  await expect(dialog).toBeVisible()
  await expect(dialog.getByLabel('开门', { exact: true })).toHaveValue(open)
  await expect(page.getByText(`已保存，${tomorrow} 起执行`, { exact: true })).toHaveCount(0)
})

test('修改会员价取价和充值积分', async ({ page }) => {
  await loginOwner(page, '/settings/cashier')
  const choice = await openEditor(page, 'member_price_rule')
  await choose(page, page, '选项', '取较低价')
  const tomorrow = await tomorrowFromMin(page)
  await saveWithDate(page, tomorrow, '修改会员价取价')
  await expect(choice).toContainText(`${tomorrow} 起改为 取较低价`)
  const integer = await openEditor(page, 'points_per_recharge_yuan')
  await page.getByLabel('充值积分', { exact: true }).fill('10')
  await saveWithDate(page, tomorrow, '修改充值积分')
  await expect(integer).toContainText('10')
  for (const [card, name] of [[choice, '修改会员价取价'], [integer, '修改充值积分']] as const) {
    await card.getByRole('button', { name: '修改', exact: true }).click()
    await saveWithDate(page, tomorrow, name, '恢复系统默认')
    await expect(card).toContainText('系统默认')
  }
})

test('退卡手续费编辑使用自己的标签', async ({ page }) => {
  await loginOwner(page, '/settings/cashier')
  await openEditor(page, 'card_refund_fee_percent')
  await expect(page.getByRole('dialog', { name: '修改退卡手续费', exact: true }).getByLabel('退卡手续费', { exact: true })).toBeVisible()
})

test('售后期限清空不提交，明确填 0 才按当天售后保存', async ({ page }) => {
  const writes = await openCaptured(page, '/settings/aftersale')
  await openEditor(page, 'aftersale_window_days')
  const dialog = page.getByRole('dialog', { name: '修改售后期限' })
  const days = dialog.getByLabel('售后期限', { exact: true })
  const date = await dialog.getByLabel('生效日期').inputValue()
  await expect(days).toHaveValue('30')
  const save = await expectBlankNumberRejected(dialog, days)
  await days.fill('0')
  await expect(dialog).toContainText('只能当天售后')
  await save.click()
  await expect(dialog).toHaveCount(0)
  expect(writes).toEqual([{ key: 'aftersale_window_days', value: 0, effective_from: date }])
})

test('搜索结果里的业绩比例也不能留空，恢复默认仍单独提交 null', async ({ page }) => {
  const writes = await openCaptured(page, '/settings')
  await page.getByTestId('settings-search').fill('现金业绩比例')
  await page.getByTestId('settings-results').getByRole('button', { name: '修改', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改现金业绩比例' })
  const input = dialog.getByLabel('现金业绩比例', { exact: true })
  const date = await dialog.getByLabel('生效日期').inputValue()
  await expectBlankNumberRejected(dialog, input)
  await dialog.getByRole('button', { name: '恢复系统默认' }).click()
  await expect(dialog).toHaveCount(0)
  expect(writes).toEqual([{ key: 'performance_ratio_cash', value: null, effective_from: date }])
})

// #425：多人分业绩照常一行；各支付方式业绩比例合成一行小表，表里每项一行、整张表一个「修改」。
test('业绩比例合成一张小表', async ({ page }) => {
  await loginOwner(page, '/settings/performance')
  const split = settingCard(page, 'performance_split')
  await expect(split).toContainText('多人分业绩')
  await expect(split.getByRole('button', { name: '修改', exact: true })).toBeVisible()
  const table = page.getByTestId('ratio-table')
  const ratios = [
    ['performance_ratio_cash', '现金'], ['performance_ratio_unionpay', '银联'],
    ['performance_ratio_wechat', '微信'], ['performance_ratio_alipay', '支付宝'],
    ['performance_ratio_debt', '挂账'], ['performance_ratio_card_principal', '卡余额本金'],
    ['performance_ratio_card_bonus', '卡余额赠送金'], ['performance_ratio_red_packet', '红包']
  ] as const
  for (const [key, name] of ratios) {
    const row = table.locator(`tr[data-setting="${key}"]`)
    await expect(row.locator('td').first()).toHaveText(name)
    await expect(row.getByRole('button')).toHaveCount(0)
  }
  await expect(settingCard(page, 'performance_ratios').getByRole('button', { name: '修改各支付方式业绩比例', exact: true })).toHaveCount(1)
})

test('业绩比例一次改几项：只交改了的，同一天起执行', async ({ page }) => {
  const token = await ownerToken()
  await loginOwner(page, '/settings/performance')
  await page.getByRole('button', { name: '修改各支付方式业绩比例', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改各支付方式业绩比例', exact: true })
  const save = dialog.getByRole('button', { name: '保存', exact: true })
  const cashInput = dialog.getByLabel('现金比例', { exact: true })
  await expect(dialog.getByTestId('ratio-dirty')).toHaveText('没有修改')
  await expect(save).toBeDisabled()
  const tomorrow = await tomorrowFromMin(dialog)
  // 清空一格不能当成 0 交上去：不让保存，直到填上。
  await cashInput.fill('')
  await expect(dialog.getByTestId('ratio-dirty')).toHaveText('有比例未填写')
  await expect(save).toBeDisabled()
  await expect(cashInput).toHaveAttribute('aria-invalid', 'true')
  await cashInput.fill('101')
  await expect(dialog).toContainText('请填写 0 到 100 的整数')
  await expect(save).toBeDisabled()
  await cashInput.fill('0')
  await expect(save).toBeEnabled()
  await cashInput.fill('90')
  await dialog.getByLabel('银联比例', { exact: true }).fill('80')
  await dialog.getByLabel('生效日期', { exact: true }).fill(tomorrow)
  await expect(dialog.getByTestId('ratio-dirty')).toHaveText('已修改 2 项')
  const sent = page.waitForRequest(r => r.url().endsWith('/api/ops/change_settings'))
  try {
    await save.click()
    expect((await sent).postDataJSON()).toEqual({
      effective_from: tomorrow,
      changes: [{ key: 'performance_ratio_cash', value: 90 }, { key: 'performance_ratio_unionpay', value: 80 }]
    })
    await expect(dialog).toHaveCount(0)
    await expect(page.getByText(`已保存 2 项，${tomorrow} 起执行`, { exact: true })).toBeVisible()
    const table = page.getByTestId('ratio-table')
    await expect(table.locator('tr[data-setting=performance_ratio_cash]')).toContainText(`已安排 ${tomorrow} 起改为 90%`)
    await expect(table.locator('tr[data-setting=performance_ratio_unionpay]')).toContainText(`已安排 ${tomorrow} 起改为 80%`)
    await expect(table.locator('tr[data-setting=performance_ratio_wechat]')).not.toContainText('已安排')
  } finally {
    // 明天起的比例会影响别的用例按明天算的业绩，改回系统默认。
    await api(token, 'change_settings', {
      effective_from: tomorrow,
      changes: [{ key: 'performance_ratio_cash', value: null }, { key: 'performance_ratio_unionpay', value: null }]
    })
  }
})

// #23：小票抬头是单行文字，用带 maxlength 的输入框编辑并读回。
test('小票抬头用文字编辑并显示', async ({ page }) => {
  await loginOwner(page, '/settings/receipt')
  const card = settingCard(page, 'receipt_header')
  await expect(card).toContainText('小票抬头')
  await openEditor(page, 'receipt_header')
  const input = page.getByRole('dialog', { name: '修改小票抬头', exact: true }).getByLabel('小票抬头', { exact: true })
  await expect(input).toHaveAttribute('maxlength', '60')
  await input.fill('本店小票')
  const tomorrow = await tomorrowFromMin(page)
  await saveWithDate(page, tomorrow, '修改小票抬头')
  await expect(card).toContainText(`${tomorrow} 起改为 本店小票`)
})

test('多人分业绩可以选择每人各记全额', async ({ page }) => {
  await loginOwner(page, '/settings/performance')
  const card = await openEditor(page, 'performance_split')
  const dialog = page.getByRole('dialog', { name: '修改多人分业绩', exact: true })
  await choose(page, dialog, '选项', '每人各记全额')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(card).toContainText('每人各记全额')
})

test('老板改门店名，右上角跟着变；店长看不到修改', async ({ page }) => {
  const token = await ownerToken()
  const original = (await api<{ name: string }>(token, 'get_store', {})).name
  const renamed = `${original}改`
  try {
    await loginOwner(page, '/settings')
    const card = settingCard(page, 'store_name')
    await expect(card).toContainText(original)
    await card.getByRole('button', { name: '修改门店名' }).click()
    const dialog = page.getByRole('dialog', { name: '修改门店名' })
    await expect(dialog.getByRole('button', { name: '保存' })).toBeDisabled()
    await dialog.getByLabel('门店名').fill(renamed)
    await dialog.getByRole('button', { name: '保存' }).click()
    await expect(dialog).toHaveCount(0)
    await expect(card).toContainText(renamed)
    await expect(page).toHaveTitle(new RegExp(` - ${renamed}$`))
    await page.getByTestId('personal-menu').click()
    await expect(page.getByRole('menu')).toContainText(renamed)
  } finally {
    await api(token, 'rename_store', { name: original })
  }

  await loginRole(page, '店长', '/settings')
  await expect(settingCard(page, 'store_name')).toContainText(original)
  await expect(page.getByRole('button', { name: '修改门店名' })).toHaveCount(0)
})

test('保存设置时连点只改一次', async ({ page }) => {
  await loginOwner(page, '/settings/business')
  await openEditor(page, 'business_day_end')
  const tomorrow = await tomorrowFromMin(page)
  await fillBusinessDayEnd(page, '02:30', tomorrow)
  const gate = deferred()
  let calls = 0
  await page.route('**/api/ops/change_setting', async (route) => {
    calls++
    await gate.promise
    await route.continue()
  })
  const save = page.getByRole('dialog', { name: '修改营业日结束时间', exact: true }).getByRole('button', { name: '保存', exact: true })
  await save.dispatchEvent('click')
  await expect(save).toBeDisabled()
  await save.dispatchEvent('click')
  gate.resolve()
  await expect(page.getByText(`${tomorrow} 起改为 02:30`)).toBeVisible()
  expect(calls).toBe(1)
})

// #405：老板看到近 7 个营业日的 AI 用量和合计；没配单价时不出花费列；店长看不到。
test('老板看 AI 用量：7 个营业日加合计，没配单价不显示花费', async ({ page }) => {
  await loginOwner(page, '/settings/ai')
  const usage = settingCard(page, 'ai_usage')
  await expect(usage.getByRole('heading', { name: 'AI 用量' })).toBeVisible()
  await expect(usage.locator('tbody tr')).toHaveCount(8)
  await expect(usage.locator('[data-usage-total]')).toContainText('合计')
  await expect(usage.locator('thead')).not.toContainText('估算花费')
})

test('AI 用量配了单价时显示花费和缓存命中率', async ({ page }) => {
  const zero = { calls: 0, failures: 0, input_tokens: 0, cached_input_tokens: 0, output_tokens: 0, cache_hit_rate: null, estimated_cost: null }
  const used = { calls: 3, failures: 1, input_tokens: 12000, cached_input_tokens: 9000, output_tokens: 800, cache_hit_rate: 0.75, estimated_cost: '0.0123' }
  const days = Array.from({ length: 7 }, (_, i) => ({ ...(i === 0 ? used : zero), day: `2026-01-0${7 - i}`, by_run_kind: [] }))
  await page.route('**/api/ops/ai_usage_summary', route => route.fulfill({ json: { days, total: used, by_run_kind: [] } }))
  await loginOwner(page, '/settings/ai')
  const usage = settingCard(page, 'ai_usage')
  await expect(usage.locator('thead')).toContainText('估算花费')
  const first = usage.locator('tbody tr').first()
  for (const text of ['12,000', '75%', '¥0.0123']) await expect(first).toContainText(text)
  await expect(usage.locator('tbody tr').nth(1)).toContainText('—')
})

test('店长看不到 AI 用量', async ({ page }) => {
  await loginRole(page, '店长', '/settings/ai')
  await expect(page.getByTestId('settings-changed')).toBeVisible()
  await expect(settingCard(page, 'ai_usage')).toHaveCount(0)
})

// #425：左边分组目录，右边一次一组，地址带组。
test('点目录换组，地址跟着变；地址里的组不存在回第一组', async ({ page }) => {
  await loginOwner(page, '/settings')
  await expect(section(page, 'store')).toHaveAttribute('aria-current', 'page')
  await expect(settingCard(page, 'store_name')).toBeVisible()
  await section(page, 'performance').click()
  await expect(page).toHaveURL('/settings/performance')
  await expect(section(page, 'performance')).toHaveAttribute('aria-current', 'page')
  await expect(section(page, 'store')).not.toHaveAttribute('aria-current', 'page')
  await expect(settingCard(page, 'performance_split')).toBeVisible()
  await expect(settingCard(page, 'business_day_end')).toHaveCount(0)
  await expect(settingCard(page, 'store_name')).toHaveCount(0)
  await page.goto('/settings/nope')
  await expect(page).toHaveURL('/settings')
  await expect(settingCard(page, 'store_name')).toBeVisible()
})

test('搜索设置跨组找，清空回到原来那组', async ({ page }) => {
  await loginOwner(page, '/settings/receipt')
  const search = page.getByRole('textbox', { name: '搜索设置', exact: true })
  await search.fill('营业日结束')
  const results = page.getByTestId('settings-results')
  await expect(results.getByRole('heading')).toContainText('1 项')
  await expect(results.locator('[data-setting=business_day_end]').getByTestId('setting-group-label')).toHaveText('营业')
  await expect(page.getByTestId('settings-sections').locator('[aria-current=page]')).toHaveCount(0)
  await search.fill('没有这种设置')
  await expect(results).toContainText('没有找到和「没有这种设置」有关的设置')
  await search.fill('')
  await expect(results).toHaveCount(0)
  await expect(settingCard(page, 'receipt_header')).toBeVisible()
  await expect(section(page, 'receipt')).toHaveAttribute('aria-current', 'page')
})

test('每组写改过几项，目录上也标数', async ({ page }) => {
  // 别的用例同时在改设置，真实数会变：把读回来的小票组改成两项不是默认、其余是默认再看。
  await page.route('**/api/ops/get_settings', async (route) => {
    const response = await route.fetch()
    const body = await response.json()
    let marked = 0
    for (const s of body.settings) {
      if (s.group === 'receipt') s.is_default = marked++ >= 2
      if (s.group === 'aftersale') s.is_default = true
    }
    await route.fulfill({ response, json: body })
  })
  await loginOwner(page, '/settings/receipt')
  await expect(page.getByTestId('settings-changed')).toHaveText('改过 2 项')
  await expect(section(page, 'count-receipt')).toHaveText('2')
  await expect(section(page, 'count-aftersale')).toHaveCount(0)
  await section(page, 'aftersale').click()
  await expect(page.getByTestId('settings-changed')).toHaveText('都是系统默认')
})

test('窄屏上分组目录变成顶上一行标签', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await loginOwner(page, '/settings')
  const store = await section(page, 'store').boundingBox()
  const business = await section(page, 'business').boundingBox()
  expect(business!.y).toBe(store!.y)
  expect(business!.x).toBeGreaterThan(store!.x)
  const nav = await page.getByTestId('settings-sections').boundingBox()
  const first = await settingCard(page, 'store_name').boundingBox()
  expect(first!.y).toBeGreaterThan(nav!.y + nav!.height - 1)
  await section(page, 'ai').click()
  await expect(page).toHaveURL('/settings/ai')
  // 直接打开靠后的一组，当前标签自己滚进来。
  await page.goto('/settings/changes')
  await expect(section(page, 'changes')).toHaveAttribute('aria-current', 'page')
  await expect(section(page, 'changes')).toBeInViewport({ ratio: 1 })
})

test('Ctrl K 搜到设置项，跳到那一组并亮一下那一行', async ({ page }) => {
  await loginOwner(page)
  await page.keyboard.press('Control+k')
  const dialog = page.getByRole('dialog', { name: '搜索' })
  await dialog.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI').fill('小票抬头')
  await dialog.getByRole('option').filter({ hasText: '小票抬头' }).first().click()
  await expect(page).toHaveURL('/settings/receipt?item=receipt_header')
  const row = settingCard(page, 'receipt_header')
  await expect(row).toHaveClass(/bg-hover/)
  await expect(row).not.toHaveClass(/bg-hover/, { timeout: 5000 })
})
