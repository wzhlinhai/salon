import { expect, test, type Page } from '@playwright/test'
import { api, apiLogin, hire, login, owner } from './helpers'

test('各设置使用自己的选项标签', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/rotation')
  await page.locator('[data-setting=rotation_skip_when_serving_designated]').getByRole('button', { name: '修改', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '修改点牌跳牌' })).toContainText('系统默认：自动跳过')
})

// #27：老板修改设置并指定生效日期，页面显示已安排的修改和修改记录。
test('老板安排明天起的营业日结束时间，并在修改记录里看到', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/business')
  const card = page.locator('[data-setting=business_day_end]')
  await card.getByRole('button', { name: '修改' }).click()

  const tomorrow = await page.getByLabel('生效日期').getAttribute('min')
    .then(d => new Date(Date.parse(d! + 'T00:00:00Z') + 86400000).toISOString().slice(0, 10))
  await page.getByLabel('时间', { exact: true }).fill('02:00')
  await page.getByLabel('生效日期').fill(tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()

  await expect(page.getByText(`${tomorrow} 起改为 02:00`)).toBeVisible()
  await page.getByTestId('settings-section-changes').click()
  await expect(page).toHaveURL('/settings/changes')
  // 别的用例同时在改别的设置，修改记录的第一行不一定是这一条：找写着这次改动的那一行。
  const row = page.locator('table tbody tr').filter({ hasText: '营业日结束时间' }).filter({ hasText: tomorrow! })
  await expect(row.first()).toContainText('02:00')
})

test('店长能看到设置和系统默认做法，但不能修改', async ({ page }) => {
  const manager = await hire('店长')
  await login(page, manager.account, manager.password)
  await page.goto('/settings/business')
  const card = page.locator('[data-setting=business_hours]')
  await expect(card).toContainText('营业时段')
  await expect(card.getByRole('button', { name: '修改' })).toHaveCount(0)
  await expect(page.getByTestId('settings-section-changes')).toBeVisible()
})

test('看不了修改记录的人目录里没有这一组，直接打地址回到第一组', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await page.goto('/settings')
  await expect(page.getByTestId('settings-section-business')).toBeVisible()
  await expect(page.getByTestId('settings-section-changes')).toHaveCount(0)
  await page.goto('/settings/changes')
  await expect(page).toHaveURL('/settings')
  await expect(page.locator('[data-setting=store_name]')).toBeVisible()
  await expect(page.getByTestId('settings-changes')).toHaveCount(0)
})

test('设置页迟到的旧 get_settings 不覆盖新结果', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/business')
  const card = page.locator('[data-setting=business_day_end]')
  await expect(card).toBeVisible()
  let releaseOld!: () => void
  const blocked = new Promise<void>((resolve) => {
    releaseOld = resolve
  })
  let startedOld!: () => void
  const started = new Promise<void>((resolve) => {
    startedOld = resolve
  })
  let requests = 0
  await page.route('**/api/ops/get_settings', async (route) => {
    if (++requests === 1) {
      const response = await route.fetch()
      startedOld()
      await blocked
      await route.fulfill({ response })
    } else {
      await route.continue()
    }
  })
  await card.getByRole('button', { name: '修改', exact: true }).click()
  const tomorrow = await page.getByLabel('生效日期').getAttribute('min')
    .then(d => new Date(Date.parse(d! + 'T00:00:00Z') + 86400000).toISOString().slice(0, 10))
  await page.getByLabel('时间', { exact: true }).fill('01:15')
  await page.getByLabel('生效日期').fill(tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await started
  await expect(page.getByRole('dialog', { name: '修改营业日结束时间', exact: true })).toHaveCount(0)
  await card.getByRole('button', { name: '修改', exact: true }).click()
  await page.getByLabel('时间', { exact: true }).fill('02:15')
  await page.getByLabel('生效日期').fill(tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(card).toContainText(`${tomorrow} 起改为 02:15`)
  const lateResponse = page.waitForResponse(r => r.url().endsWith('/api/ops/get_settings'))
  releaseOld()
  await (await lateResponse).finished()
  // eslint-disable-next-line no-restricted-syntax -- 旧设置被丢弃后没有可观察的状态变化，响应接收完成也不能确认页面回调已执行。
  await page.waitForTimeout(500)
  await expect(card).toContainText(`${tomorrow} 起改为 02:15`)
  await expect(card).not.toContainText(`${tomorrow} 起改为 01:15`)
})

test('设置页顾客来源迟到的旧列表不覆盖第二次保存', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const seed = await api(token, 'create_customer_source', { name: `来源种子${Date.now()}` })
  await login(page, owner.account, owner.password)
  await page.goto('/settings/sources')
  const card = page.locator('[data-setting=customer_sources]')
  await expect(card.getByRole('textbox', { name: `顾客来源 ${seed.name}`, exact: true })).toHaveValue(seed.name)
  let releaseOld!: () => void
  const blocked = new Promise<void>((resolve) => {
    releaseOld = resolve
  })
  let startedOld!: () => void
  const started = new Promise<void>((resolve) => {
    startedOld = resolve
  })
  let requests = 0
  await page.route('**/api/ops/list_customer_sources', async (route) => {
    if (++requests === 1) {
      const response = await route.fetch()
      startedOld()
      await blocked
      await route.fulfill({ response })
    } else {
      await route.continue()
    }
  })
  const first = `第一次${Date.now()}`
  const second = `${first}第二次`

  async function save(name: string) {
    await card.getByLabel('新顾客来源', { exact: true }).fill(name)
    await card.getByRole('button', { name: '添加', exact: true }).click()
    await expect(card.getByLabel('新顾客来源', { exact: true })).toHaveValue('')
  }

  await save(first)
  await started
  await save(second)
  await expect(card.getByRole('textbox', { name: `顾客来源 ${second}`, exact: true })).toHaveValue(second)
  const lateResponse = page.waitForResponse(r => r.url().endsWith('/api/ops/list_customer_sources'))
  releaseOld()
  await (await lateResponse).finished()
  // eslint-disable-next-line no-restricted-syntax -- 旧列表被丢弃后没有可观察的状态变化，响应接收完成也不能确认页面回调已执行。
  await page.waitForTimeout(500)
  await expect(card.getByRole('textbox', { name: `顾客来源 ${second}`, exact: true })).toHaveValue(second)
})

test('设置旧保存只刷新列表，不关闭另一个设置窗口', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/business')
  const card = page.locator('[data-setting=business_day_end]')
  await card.getByRole('button', { name: '修改', exact: true }).click()
  const tomorrow = await page.getByLabel('生效日期').getAttribute('min')
    .then(d => new Date(Date.parse(d! + 'T00:00:00Z') + 86400000).toISOString().slice(0, 10))
  let release!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  let started!: () => void
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  await page.route('**/api/ops/change_setting', async (route) => {
    const response = await route.fetch()
    started()
    await blocked
    await route.fulfill({ response })
  })
  await page.getByLabel('时间', { exact: true }).fill('03:45')
  await page.getByLabel('生效日期', { exact: true }).fill(tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await pending
  await page.getByRole('dialog', { name: '修改营业日结束时间', exact: true }).getByRole('button', { name: '关闭', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '修改营业日结束时间', exact: true })).toHaveCount(0)
  await page.locator('[data-setting=business_hours]').getByRole('button', { name: '修改', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改营业时段', exact: true })
  await expect(dialog.getByLabel('开门', { exact: true })).toBeVisible()
  const open = await dialog.getByLabel('开门', { exact: true }).inputValue()
  release()
  await expect(card).toContainText(`${tomorrow} 起改为 03:45`)
  await expect(dialog).toBeVisible()
  await expect(dialog.getByLabel('开门', { exact: true })).toHaveValue(open)
  await expect(page.getByText(`已保存，${tomorrow} 起执行`, { exact: true })).toHaveCount(0)
})

test('修改会员价取价和充值积分', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/cashier')
  const choice = page.locator('[data-setting=member_price_rule]')
  await choice.getByRole('button', { name: '修改', exact: true }).click()
  await page.getByRole('combobox', { name: '选项', exact: true }).click()
  await page.getByRole('option', { name: '取较低价', exact: true }).click()
  const tomorrow = await page.getByLabel('生效日期').getAttribute('min')
    .then(d => new Date(Date.parse(d! + 'T00:00:00Z') + 86400000).toISOString().slice(0, 10))
  await page.getByLabel('生效日期', { exact: true }).fill(tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '修改会员价取价', exact: true })).toHaveCount(0)
  await expect(choice).toContainText(`${tomorrow} 起改为 取较低价`)
  const integer = page.locator('[data-setting=points_per_recharge_yuan]')
  await integer.getByRole('button', { name: '修改', exact: true }).click()
  await page.getByLabel('充值积分', { exact: true }).fill('10')
  await page.getByLabel('生效日期', { exact: true }).fill(tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '修改充值积分', exact: true })).toHaveCount(0)
  await expect(integer).toContainText('10')
  for (const [card, name] of [[choice, '修改会员价取价'], [integer, '修改充值积分']] as const) {
    await card.getByRole('button', { name: '修改', exact: true }).click()
    await page.getByLabel('生效日期', { exact: true }).fill(tomorrow)
    await page.getByRole('button', { name: '恢复系统默认', exact: true }).click()
    await expect(page.getByRole('dialog', { name, exact: true })).toHaveCount(0)
    await expect(card).toContainText('系统默认')
  }
})

test('退卡手续费编辑使用自己的标签', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/cashier')
  await page.locator('[data-setting=card_refund_fee_percent]').getByRole('button', { name: '修改', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '修改退卡手续费', exact: true }).getByLabel('退卡手续费', { exact: true })).toBeVisible()
})

// 只核对页面实际交出的修改，不改共用门店的售后期限和业绩比例。
async function captureSettingWrites(page: Page) {
  const writes: unknown[] = []
  await page.route('**/api/ops/change_setting*', async (route) => {
    const body = route.request().postDataJSON()
    writes.push(body)
    await route.fulfill({ json: body })
  })
  return writes
}

test('售后期限清空不提交，明确填 0 才按当天售后保存', async ({ page }) => {
  await login(page, owner.account, owner.password)
  const writes = await captureSettingWrites(page)
  await page.goto('/settings/aftersale')
  await page.locator('[data-setting=aftersale_window_days]').getByRole('button', { name: '修改' }).click()
  const dialog = page.getByRole('dialog', { name: '修改售后期限' })
  const days = dialog.getByLabel('售后期限', { exact: true })
  const save = dialog.getByRole('button', { name: '保存', exact: true })
  const date = await dialog.getByLabel('生效日期').inputValue()
  await expect(days).toHaveValue('30')
  await days.fill('')
  await expect(save).toBeDisabled()
  await expect(days).toHaveAttribute('aria-invalid', 'true')
  await expect(dialog.getByText('请填写数字')).toBeVisible()
  await save.dispatchEvent('click')
  await days.fill('0')
  await expect(dialog).toContainText('只能当天售后')
  await save.click()
  await expect(dialog).toHaveCount(0)
  expect(writes).toEqual([{ key: 'aftersale_window_days', value: 0, effective_from: date }])
})

test('搜索结果里的业绩比例也不能留空，恢复默认仍单独提交 null', async ({ page }) => {
  await login(page, owner.account, owner.password)
  const writes = await captureSettingWrites(page)
  await page.goto('/settings')
  await page.getByTestId('settings-search').fill('现金业绩比例')
  await page.getByTestId('settings-results').getByRole('button', { name: '修改', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改现金业绩比例' })
  const input = dialog.getByLabel('现金业绩比例', { exact: true })
  const date = await dialog.getByLabel('生效日期').inputValue()
  await input.fill('')
  const save = dialog.getByRole('button', { name: '保存', exact: true })
  await expect(save).toBeDisabled()
  await expect(input).toHaveAttribute('aria-invalid', 'true')
  await expect(dialog.getByText('请填写数字')).toBeVisible()
  await save.dispatchEvent('click')
  await dialog.getByRole('button', { name: '恢复系统默认' }).click()
  await expect(dialog).toHaveCount(0)
  expect(writes).toEqual([{ key: 'performance_ratio_cash', value: null, effective_from: date }])
})

// #425：多人分业绩照常一行；各支付方式业绩比例合成一行小表，表里每项一行、整张表一个「修改」。
test('业绩比例合成一张小表', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/performance')
  const split = page.locator('[data-setting=performance_split]')
  await expect(split).toContainText('多人分业绩')
  await expect(split.getByRole('button', { name: '修改', exact: true })).toBeVisible()
  const table = page.getByTestId('ratio-table')
  for (const [key, name] of [
    ['performance_ratio_cash', '现金'],
    ['performance_ratio_unionpay', '银联'],
    ['performance_ratio_wechat', '微信'],
    ['performance_ratio_alipay', '支付宝'],
    ['performance_ratio_debt', '挂账'],
    ['performance_ratio_card_principal', '卡余额本金'],
    ['performance_ratio_card_bonus', '卡余额赠送金'],
    ['performance_ratio_red_packet', '红包']
  ]) {
    const row = table.locator(`tr[data-setting="${key}"]`)
    await expect(row.locator('td').first()).toHaveText(name!)
    await expect(row.getByRole('button')).toHaveCount(0)
  }
  await expect(page.locator('[data-setting=performance_ratios]').getByRole('button', { name: '修改各支付方式业绩比例', exact: true })).toHaveCount(1)
})

test('业绩比例一次改几项：只交改了的，同一天起执行', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  await login(page, owner.account, owner.password)
  await page.goto('/settings/performance')
  await page.getByRole('button', { name: '修改各支付方式业绩比例', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改各支付方式业绩比例', exact: true })
  await expect(dialog.getByTestId('ratio-dirty')).toHaveText('没有修改')
  await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeDisabled()
  const tomorrow = await dialog.getByLabel('生效日期').getAttribute('min')
    .then(d => new Date(Date.parse(d! + 'T00:00:00Z') + 86400000).toISOString().slice(0, 10))
  // 清空一格不能当成 0 交上去：不让保存，直到填上。
  await dialog.getByLabel('现金比例', { exact: true }).fill('')
  await expect(dialog.getByTestId('ratio-dirty')).toHaveText('有比例未填写')
  await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeDisabled()
  await expect(dialog.getByLabel('现金比例', { exact: true })).toHaveAttribute('aria-invalid', 'true')
  await dialog.getByLabel('现金比例', { exact: true }).fill('101')
  await expect(dialog).toContainText('请填写 0 到 100 的整数')
  await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeDisabled()
  await dialog.getByLabel('现金比例', { exact: true }).fill('0')
  await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeEnabled()
  await dialog.getByLabel('现金比例', { exact: true }).fill('90')
  await dialog.getByLabel('银联比例', { exact: true }).fill('80')
  await dialog.getByLabel('生效日期', { exact: true }).fill(tomorrow)
  await expect(dialog.getByTestId('ratio-dirty')).toHaveText('已修改 2 项')
  const sent = page.waitForRequest(r => r.url().endsWith('/api/ops/change_settings'))
  try {
    await dialog.getByRole('button', { name: '保存', exact: true }).click()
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
  await login(page, owner.account, owner.password)
  await page.goto('/settings/receipt')
  const card = page.locator('[data-setting=receipt_header]')
  await expect(card).toContainText('小票抬头')
  await card.getByRole('button', { name: '修改', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改小票抬头', exact: true })
  const input = dialog.getByLabel('小票抬头', { exact: true })
  await expect(input).toHaveAttribute('maxlength', '60')
  await input.fill('本店小票')
  const tomorrow = await page.getByLabel('生效日期').getAttribute('min')
    .then(d => new Date(Date.parse(d! + 'T00:00:00Z') + 86400000).toISOString().slice(0, 10))
  await page.getByLabel('生效日期', { exact: true }).fill(tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expect(card).toContainText(`${tomorrow} 起改为 本店小票`)
})

test('多人分业绩可以选择每人各记全额', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/performance')
  const card = page.locator('[data-setting=performance_split]')
  await card.getByRole('button', { name: '修改', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改多人分业绩', exact: true })
  await dialog.getByRole('combobox', { name: '选项', exact: true }).click()
  await page.getByRole('option', { name: '每人各记全额', exact: true }).click()
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(card).toContainText('每人各记全额')
})

test('老板改门店名，侧栏跟着变；店长看不到修改', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const original = (await api<{ name: string }>(token, 'get_store', {})).name
  const renamed = `${original}改`
  try {
    await login(page, owner.account, owner.password)
    await page.goto('/settings')
    const card = page.locator('[data-setting=store_name]')
    await expect(card).toContainText(original)
    await card.getByRole('button', { name: '修改门店名' }).click()
    const dialog = page.getByRole('dialog', { name: '修改门店名' })
    await expect(dialog.getByRole('button', { name: '保存' })).toBeDisabled()
    await dialog.getByLabel('门店名').fill(renamed)
    await dialog.getByRole('button', { name: '保存' }).click()
    await expect(dialog).toHaveCount(0)
    await expect(card).toContainText(renamed)
    await expect(page.getByTestId('store-name')).toHaveText(renamed)
  } finally {
    await api(token, 'rename_store', { name: original })
  }

  const manager = await hire('店长')
  await login(page, manager.account, manager.password)
  await page.goto('/settings')
  await expect(page.locator('[data-setting=store_name]')).toContainText(original)
  await expect(page.getByRole('button', { name: '修改门店名' })).toHaveCount(0)
})

test('保存设置时连点只改一次', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/business')
  await page.locator('[data-setting=business_day_end]').getByRole('button', { name: '修改' }).click()
  const tomorrow = await page.getByLabel('生效日期').getAttribute('min')
    .then(d => new Date(Date.parse(d! + 'T00:00:00Z') + 86400000).toISOString().slice(0, 10))
  await page.getByLabel('时间', { exact: true }).fill('02:30')
  await page.getByLabel('生效日期').fill(tomorrow)
  let release!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  let calls = 0
  await page.route('**/api/ops/change_setting', async (route) => {
    calls++
    await blocked
    await route.continue()
  })
  const save = page.getByRole('dialog', { name: '修改营业日结束时间', exact: true }).getByRole('button', { name: '保存', exact: true })
  await save.dispatchEvent('click')
  await expect(save).toBeDisabled()
  await save.dispatchEvent('click')
  release()
  await expect(page.getByText(`${tomorrow} 起改为 02:30`)).toBeVisible()
  expect(calls).toBe(1)
})

// #405：老板看到近 7 个营业日的 AI 用量和合计；没配单价时不出花费列；店长看不到。
test('老板看 AI 用量：7 个营业日加合计，没配单价不显示花费', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/ai')
  const usage = page.locator('[data-setting=ai_usage]')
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
  await login(page, owner.account, owner.password)
  await page.goto('/settings/ai')
  const usage = page.locator('[data-setting=ai_usage]')
  await expect(usage.locator('thead')).toContainText('估算花费')
  const first = usage.locator('tbody tr').first()
  await expect(first).toContainText('12,000')
  await expect(first).toContainText('75%')
  await expect(first).toContainText('¥0.0123')
  await expect(usage.locator('tbody tr').nth(1)).toContainText('—')
})

test('店长看不到 AI 用量', async ({ page }) => {
  const manager = await hire('店长')
  await login(page, manager.account, manager.password)
  await page.goto('/settings/ai')
  await expect(page.getByTestId('settings-changed')).toBeVisible()
  await expect(page.locator('[data-setting=ai_usage]')).toHaveCount(0)
})

// #425：左边分组目录，右边一次一组，地址带组。
test('点目录换组，地址跟着变；地址里的组不存在回第一组', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings')
  await expect(page.getByTestId('settings-section-store')).toHaveAttribute('aria-current', 'page')
  await expect(page.locator('[data-setting=store_name]')).toBeVisible()
  await page.getByTestId('settings-section-performance').click()
  await expect(page).toHaveURL('/settings/performance')
  await expect(page.getByTestId('settings-section-performance')).toHaveAttribute('aria-current', 'page')
  await expect(page.getByTestId('settings-section-store')).not.toHaveAttribute('aria-current', 'page')
  await expect(page.locator('[data-setting=performance_split]')).toBeVisible()
  await expect(page.locator('[data-setting=business_day_end]')).toHaveCount(0)
  await expect(page.locator('[data-setting=store_name]')).toHaveCount(0)
  await page.goto('/settings/nope')
  await expect(page).toHaveURL('/settings')
  await expect(page.locator('[data-setting=store_name]')).toBeVisible()
})

test('搜索设置跨组找，清空回到原来那组', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings/receipt')
  const search = page.getByRole('textbox', { name: '搜索设置', exact: true })
  await search.fill('营业日结束')
  const results = page.getByTestId('settings-results')
  await expect(results.getByRole('heading')).toContainText('1 项')
  const row = results.locator('[data-setting=business_day_end]')
  await expect(row.getByTestId('setting-group-label')).toHaveText('营业')
  await expect(page.getByTestId('settings-sections').locator('[aria-current=page]')).toHaveCount(0)
  await search.fill('没有这种设置')
  await expect(results).toContainText('没有找到和「没有这种设置」有关的设置')
  await search.fill('')
  await expect(results).toHaveCount(0)
  await expect(page.locator('[data-setting=receipt_header]')).toBeVisible()
  await expect(page.getByTestId('settings-section-receipt')).toHaveAttribute('aria-current', 'page')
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
  await login(page, owner.account, owner.password)
  await page.goto('/settings/receipt')
  await expect(page.getByTestId('settings-changed')).toHaveText('改过 2 项')
  await expect(page.getByTestId('settings-section-count-receipt')).toHaveText('2')
  await expect(page.getByTestId('settings-section-count-aftersale')).toHaveCount(0)
  await page.getByTestId('settings-section-aftersale').click()
  await expect(page.getByTestId('settings-changed')).toHaveText('都是系统默认')
})

test('窄屏上分组目录变成顶上一行标签', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await login(page, owner.account, owner.password)
  await page.goto('/settings')
  const store = await page.getByTestId('settings-section-store').boundingBox()
  const business = await page.getByTestId('settings-section-business').boundingBox()
  expect(business!.y).toBe(store!.y)
  expect(business!.x).toBeGreaterThan(store!.x)
  const nav = await page.getByTestId('settings-sections').boundingBox()
  const first = await page.locator('[data-setting=store_name]').boundingBox()
  expect(first!.y).toBeGreaterThan(nav!.y + nav!.height - 1)
  await page.getByTestId('settings-section-ai').click()
  await expect(page).toHaveURL('/settings/ai')
  // 直接打开靠后的一组，当前标签自己滚进来。
  await page.goto('/settings/changes')
  await expect(page.getByTestId('settings-section-changes')).toHaveAttribute('aria-current', 'page')
  await expect(page.getByTestId('settings-section-changes')).toBeInViewport({ ratio: 1 })
})

test('Ctrl K 搜到设置项，跳到那一组并亮一下那一行', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.keyboard.press('Control+k')
  const dialog = page.getByRole('dialog', { name: '搜索' })
  await dialog.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI').fill('小票抬头')
  await dialog.getByRole('option').filter({ hasText: '小票抬头' }).first().click()
  await expect(page).toHaveURL('/settings/receipt?item=receipt_header')
  const row = page.locator('[data-setting=receipt_header]')
  await expect(row).toHaveClass(/bg-hover/)
  await expect(row).not.toHaveClass(/bg-hover/, { timeout: 5000 })
})
