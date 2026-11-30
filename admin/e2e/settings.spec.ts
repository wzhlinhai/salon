import { expect, test } from '@playwright/test'
import { api, apiLogin, hire, login, owner } from './helpers'

test('各设置使用自己的选项标签', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings')
  await page.locator('[data-setting=rotation_skip_when_serving_designated]').getByRole('button', { name: '修改', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '修改点牌跳牌' })).toContainText('系统默认：自动跳过')
})

// #27：老板修改设置并指定生效日期，页面显示已安排的修改和修改记录。
test('老板安排明天起的营业日结束时间，并在修改记录里看到', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings')
  const card = page.locator('[data-setting=business_day_end]')
  await card.getByRole('button', { name: '修改' }).click()

  const tomorrow = await page.getByLabel('生效日期').getAttribute('min')
    .then(d => new Date(Date.parse(d! + 'T00:00:00Z') + 86400000).toISOString().slice(0, 10))
  await page.getByLabel('时间', { exact: true }).fill('02:00')
  await page.getByLabel('生效日期').fill(tomorrow)
  await page.getByRole('button', { name: '保存', exact: true }).click()

  await expect(page.getByText(`${tomorrow} 起改为 02:00`)).toBeVisible()
  // 别的用例同时在改别的设置，修改记录的第一行不一定是这一条：找写着这次改动的那一行。
  const row = page.locator('table tbody tr').filter({ hasText: '营业日结束时间' }).filter({ hasText: tomorrow! })
  await expect(row.first()).toContainText('02:00')
})

test('店长能看到设置和系统默认做法，但不能修改', async ({ page }) => {
  const manager = await hire('店长')
  await login(page, manager.account, manager.password)
  await page.goto('/settings')
  const card = page.locator('[data-setting=business_hours]')
  await expect(card).toContainText('营业时段')
  await expect(card.getByRole('button', { name: '修改' })).toHaveCount(0)
})

test('设置页迟到的旧 get_settings 不覆盖新结果', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings')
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
  await page.goto('/settings')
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
  await page.goto('/settings')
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
  await page.goto('/settings')
  const choice = page.locator('[data-setting=member_price_rule]')
  await choice.getByRole('button', { name: '修改', exact: true }).click()
  await page.getByRole('combobox', { name: '做法', exact: true }).click()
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
  await page.goto('/settings')
  await page.locator('[data-setting=card_refund_fee_percent]').getByRole('button', { name: '修改', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '修改退卡手续费', exact: true }).getByLabel('退卡手续费', { exact: true })).toBeVisible()
})

test('业绩九项设置由目录显示', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings')
  for (const [key, label] of [
    ['performance_split', '多人分业绩'],
    ['performance_ratio_cash', '现金业绩比例'],
    ['performance_ratio_unionpay', '银联业绩比例'],
    ['performance_ratio_wechat', '微信业绩比例'],
    ['performance_ratio_alipay', '支付宝业绩比例'],
    ['performance_ratio_debt', '挂账业绩比例'],
    ['performance_ratio_card_principal', '卡余额本金业绩比例'],
    ['performance_ratio_card_bonus', '卡余额赠送金业绩比例'],
    ['performance_ratio_red_packet', '红包业绩比例']
  ]) {
    const card = page.locator(`[data-setting="${key}"]`)
    await expect(card).toContainText(label!)
    await expect(card.getByRole('button', { name: '修改', exact: true })).toBeVisible()
  }
})

// #23：小票抬头是单行文字，用带 maxlength 的输入框编辑并读回。
test('小票抬头用文字编辑并显示', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/settings')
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
  await page.goto('/settings')
  const card = page.locator('[data-setting=performance_split]')
  await card.getByRole('button', { name: '修改', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改多人分业绩', exact: true })
  await dialog.getByRole('combobox', { name: '做法', exact: true }).click()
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
  await page.goto('/settings')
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
  await page.goto('/settings')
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
  await page.goto('/settings')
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
  await page.goto('/settings')
  await expect(page.locator('[data-setting=business_hours]')).toBeVisible()
  await expect(page.locator('[data-setting=ai_usage]')).toHaveCount(0)
})
