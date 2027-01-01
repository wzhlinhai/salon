import { expect, test, type Locator, type Page } from '@playwright/test'
import { ownerToken } from './fixtures/seed'
import { addDays, deferred, holdOp, loginOwner, loginRole, releaseStale } from './fixtures/ui'
import { api } from './helpers'

function settingCard(page: Page, key: string) {
  return page.locator(`[data-setting=${key}]`)
}

function section(page: Page, id: string) {
  return page.getByTestId(`settings-section-${id}`)
}

// 点那一行在原地展开，返回展开的那块。
async function openEditor(page: Page, key: string) {
  const card = settingCard(page, key)
  await card.locator('button[aria-expanded]').click()
  const panel = card.locator('form')
  await expect(panel).toBeVisible()
  return { card, panel }
}

async function tomorrowFromMin(scope: Page | Locator) {
  return addDays((await scope.getByLabel('生效日期').getAttribute('min'))!, 1)
}

async function saveWithDate(panel: Locator, date: string, button: string | RegExp = '保存') {
  await panel.getByLabel('生效日期', { exact: true }).fill(date)
  await panel.getByRole('button', typeof button === 'string' ? { name: button, exact: true } : { name: button }).click()
  await expect(panel).toHaveCount(0)
}

async function saveBusinessDayEnd(page: Page, time: string, date?: string) {
  const { panel } = await openEditor(page, 'business_day_end')
  const tomorrow = date ?? await tomorrowFromMin(panel)
  await panel.getByLabel('时间', { exact: true }).fill(time)
  await saveWithDate(panel, tomorrow)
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

async function expectBlankNumberRejected(panel: Locator, input: Locator) {
  const save = panel.getByRole('button', { name: '保存', exact: true })
  await input.fill('')
  await expect(save).toBeDisabled()
  await expect(input).toHaveAttribute('aria-invalid', 'true')
  await expect(panel.getByText('请填写数字')).toBeVisible()
  await save.dispatchEvent('click')
  return save
}

test('点一行在原地展开，写自己的选项和说明；只有开和关的直接放开关', async ({ page }) => {
  await loginOwner(page, '/settings/rotation')
  const { panel } = await openEditor(page, 'rotation_skip_when_serving_designated')
  await expect(panel.getByRole('radio', { name: '自动跳过', exact: true })).toBeVisible()
  await expect(panel.getByRole('button', { name: '保存', exact: true })).toBeVisible()
  // 再点另一行，前一行收起来。
  await openEditor(page, 'rotation_half_rule')
  await expect(panel).toHaveCount(0)

  const writes = await openCaptured(page, '/settings/cashier')
  const cash = settingCard(page, 'collection_channel_cash').getByRole('switch')
  const before = await cash.getAttribute('aria-checked')
  await cash.click()
  await expect.poll(() => writes.length).toBe(1)
  expect(writes[0]).toMatchObject({ key: 'collection_channel_cash', value: before === 'true' ? 'off' : 'on' })
})

// #27：老板修改设置并指定生效日期，页面显示已安排的修改和修改记录。
test('老板安排明天起的营业日结束时间，并在修改记录里看到', async ({ page }) => {
  await loginOwner(page, '/settings/store')
  const tomorrow = await saveBusinessDayEnd(page, '02:00')
  await expect(page.getByText(`${tomorrow} 起改为 02:00`)).toBeVisible()
  await section(page, 'changes').click()
  await expect(page).toHaveURL('/settings/changes')
  // 别的用例同时在改别的设置，修改记录的第一行不一定是这一条：找写着这次改动的那一行。
  const row = page.locator('table tbody tr').filter({ hasText: '营业日结束时间' }).filter({ hasText: tomorrow })
  await expect(row.first()).toContainText('02:00')
})

test('店长能看到设置和系统默认做法，但不能修改', async ({ page }) => {
  await loginRole(page, '店长', '/settings/store')
  const card = settingCard(page, 'business_hours')
  await expect(card).toContainText('营业时段')
  await expect(card.getByRole('button')).toHaveCount(0)
  await expect(section(page, 'changes')).toBeVisible()
  await section(page, 'ai').click()
  await expect(page.locator('[data-ai-subgroup="confirm"]')).toContainText('高风险草稿双人确认')
  await expect(page.getByRole('main').getByRole('switch', { name: '高风险草稿双人确认' })).toHaveCount(0)
})

test('看不了修改记录的人目录里没有这一页，直接打地址说没有权限', async ({ page }) => {
  await loginRole(page, '发型师', '/settings')
  await expect(section(page, 'booking')).toBeVisible()
  await expect(section(page, 'changes')).toHaveCount(0)
  await expect(section(page, 'items')).toHaveCount(0)
  await page.goto('/settings/changes')
  await expect(page).toHaveURL('/forbidden')
})

test('设置页迟到的旧 get_settings 不覆盖新结果', async ({ page }) => {
  await loginOwner(page, '/settings/store')
  const card = settingCard(page, 'business_day_end')
  await expect(card).toBeVisible()
  const held = await holdOp(page, 'get_settings', { once: true })
  const tomorrow = await saveBusinessDayEnd(page, '01:15')
  await held.ready
  await saveBusinessDayEnd(page, '02:15', tomorrow)
  await expect(card).toContainText(`${tomorrow} 起改为 02:15`)
  await releaseStale(page, 'get_settings', held)
  await expect(card).toContainText(`${tomorrow} 起改为 02:15`)
  await expect(card).not.toContainText(`${tomorrow} 起改为 01:15`)
})

test('设置页顾客来源迟到的旧列表不覆盖第二次保存', async ({ page }) => {
  const token = await ownerToken()
  const seed = await api(token, 'create_customer_source', { name: `来源种子${Date.now()}` })
  await loginOwner(page, '/settings/store')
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

test('旧保存只刷新列表，不关闭后来展开的另一行', async ({ page }) => {
  await loginOwner(page, '/settings/store')
  const { card, panel } = await openEditor(page, 'business_day_end')
  const tomorrow = await tomorrowFromMin(panel)
  const held = await holdOp(page, 'change_setting')
  await panel.getByLabel('时间', { exact: true }).fill('03:45')
  await panel.getByLabel('生效日期', { exact: true }).fill(tomorrow)
  await panel.getByRole('button', { name: '保存', exact: true }).click()
  await held.ready
  const other = await openEditor(page, 'business_hours')
  await expect(panel).toHaveCount(0)
  const open = await other.panel.getByLabel('开门', { exact: true }).inputValue()
  held.release()
  await expect(card).toContainText(`${tomorrow} 起改为 03:45`)
  await expect(other.panel).toBeVisible()
  await expect(other.panel.getByLabel('开门', { exact: true })).toHaveValue(open)
  await expect(page.getByText(`已保存，${tomorrow} 起执行`, { exact: true })).toHaveCount(0)
})

test('修改会员价取价和充值积分', async ({ page }) => {
  await loginOwner(page, '/settings/card-types')
  const choice = await openEditor(page, 'member_price_rule')
  const tomorrow = await tomorrowFromMin(choice.panel)
  await choice.panel.getByRole('radio', { name: '取较低价', exact: true }).click()
  await saveWithDate(choice.panel, tomorrow)
  await expect(choice.card).toContainText(`${tomorrow} 起改为 取较低价`)
  const integer = await openEditor(page, 'points_per_recharge_yuan')
  await integer.panel.getByLabel('充值积分', { exact: true }).fill('10')
  await saveWithDate(integer.panel, tomorrow)
  await expect(integer.card).toContainText(`${tomorrow} 起改为 每 10 元积 1 分`)
  for (const key of ['member_price_rule', 'points_per_recharge_yuan']) {
    const { card, panel } = await openEditor(page, key)
    await saveWithDate(panel, tomorrow, /^恢复默认/)
    await expect(card).not.toContainText(key === 'member_price_rule' ? '起改为 取较低价' : '起改为 每 10 元积 1 分')
  }
})

test('退卡手续费编辑使用自己的标签', async ({ page }) => {
  await loginOwner(page, '/settings/card-types')
  const { panel } = await openEditor(page, 'card_refund_fee_percent')
  await expect(panel.getByLabel('退卡手续费', { exact: true })).toBeVisible()
})

test('售后期限清空不提交，明确填 0 才按当天售后保存', async ({ page }) => {
  const writes = await openCaptured(page, '/settings/cashier')
  const { panel: dialog } = await openEditor(page, 'aftersale_window_days')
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
  // 已经是默认值时不出「恢复默认」：把现金那项改成不是默认再看。
  await page.route('**/api/ops/get_settings', async (route) => {
    const response = await route.fetch()
    const body = await response.json()
    for (const s of body.settings) if (s.key === 'performance_ratio_cash') s.is_default = false
    await route.fulfill({ response, json: body })
  })
  const writes = await openCaptured(page, '/settings')
  await page.getByTestId('settings-search').fill('现金业绩比例')
  const { panel: dialog } = await openEditor(page, 'performance_ratio_cash')
  const input = dialog.getByLabel('现金业绩比例', { exact: true })
  const date = await dialog.getByLabel('生效日期').inputValue()
  await expectBlankNumberRejected(dialog, input)
  await dialog.getByRole('button', { name: /^恢复默认/ }).click()
  await expect(dialog).toHaveCount(0)
  expect(writes).toEqual([{ key: 'performance_ratio_cash', value: null, effective_from: date }])
})

// #425：多人分业绩照常一行；各支付方式业绩比例合成一行小表，表里每项一行、整张表一个「修改」。
test('业绩比例合成一张小表', async ({ page }) => {
  await loginOwner(page, '/settings/commission')
  const split = settingCard(page, 'performance_split')
  await expect(split).toContainText('多人分业绩')
  await expect(split.getByRole('button')).toBeVisible()
  const table = page.getByTestId('ratio-table')
  const ratios = [
    ['performance_ratio_cash', '现金'], ['performance_ratio_unionpay', '银联'],
    ['performance_ratio_wechat', '微信'], ['performance_ratio_alipay', '支付宝'],
    ['performance_ratio_debt', '挂账'], ['performance_ratio_card_principal', '卡余额本金'],
    ['performance_ratio_card_bonus', '卡余额赠送金'], ['performance_ratio_red_packet', '红包']
  ] as const
  for (const [key, name] of ratios) {
    const row = table.locator(`[data-setting="${key}"]`)
    await expect(row.locator('dt')).toHaveText(name)
    await expect(row.getByRole('button')).toHaveCount(0)
  }
  await expect(settingCard(page, 'performance_ratios').getByRole('button', { name: '修改各支付方式业绩比例', exact: true })).toHaveCount(1)
})

test('业绩比例一次改几项：只交改了的，同一天起执行', async ({ page }) => {
  const token = await ownerToken()
  await loginOwner(page, '/settings/commission')
  await page.getByRole('button', { name: '修改各支付方式业绩比例', exact: true }).click()
  const dialog = page.getByRole('form', { name: '修改各支付方式业绩比例', exact: true })
  const save = dialog.getByRole('button', { name: '保存', exact: true })
  const cashInput = dialog.getByLabel('现金比例', { exact: true })
  await expect(save).toBeDisabled()
  const tomorrow = await tomorrowFromMin(dialog)
  // 清空一格不能当成 0 交上去：不让保存，直到填上。
  await cashInput.fill('')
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
    await expect(table.locator('[data-setting=performance_ratio_cash]')).toContainText(`${tomorrow} 起改为 90%`)
    await expect(table.locator('[data-setting=performance_ratio_unionpay]')).toContainText(`${tomorrow} 起改为 80%`)
    await expect(table.locator('[data-setting=performance_ratio_wechat]')).not.toContainText('起改为 90%')
  } finally {
    // 明天起的比例会影响别的用例按明天算的业绩，改回系统默认。
    await api(token, 'change_settings', {
      effective_from: tomorrow,
      changes: [{ key: 'performance_ratio_cash', value: null }, { key: 'performance_ratio_unionpay', value: null }]
    })
  }
})

// #23：小票抬头是单行文字，用带 maxlength 的输入框编辑并读回。
test('小票抬头用文字编辑，右边的小票样子马上跟着变', async ({ page }) => {
  await loginOwner(page, '/settings/cashier')
  const { card, panel } = await openEditor(page, 'receipt_header')
  const input = panel.getByLabel('小票抬头', { exact: true })
  await expect(input).toHaveAttribute('maxlength', '60')
  await input.fill('本店小票')
  await panel.getByRole('button', { name: '保存', exact: true }).click()
  await expect(panel).toHaveCount(0)
  await expect(card).toContainText('本店小票')
  await expect(page.getByTestId('receipt-sample').getByTestId('receipt-header')).toHaveText('本店小票')
})

test('多人分业绩可以选择每人各记全额', async ({ page }) => {
  await loginOwner(page, '/settings/commission')
  const { card, panel: dialog } = await openEditor(page, 'performance_split')
  await dialog.getByRole('radio', { name: '每人各记全额', exact: true }).click()
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(card).toContainText('每人各记全额')
})

test('老板改门店名，侧栏顶上跟着变；店长看不到修改', async ({ page }) => {
  const token = await ownerToken()
  const original = (await api<{ name: string }>(token, 'get_store', {})).name
  const renamed = `${original}改`
  try {
    await loginOwner(page, '/settings')
    const card = settingCard(page, 'store_name')
    await expect(card).toContainText(original)
    const { panel: dialog } = await openEditor(page, 'store_name')
    await expect(dialog.getByRole('button', { name: '保存' })).toBeDisabled()
    await dialog.getByLabel('门店名').fill(renamed)
    await dialog.getByRole('button', { name: '保存' }).click()
    await expect(dialog).toHaveCount(0)
    await expect(card).toContainText(renamed)
    await expect(page).toHaveTitle(new RegExp(` - ${renamed}$`))
    await expect(page.getByTitle(renamed, { exact: true })).toBeVisible()
  } finally {
    await api(token, 'rename_store', { name: original })
  }

  await loginRole(page, '店长', '/settings')
  await expect(settingCard(page, 'store_name')).toContainText(original)
  await expect(settingCard(page, 'store_name').getByRole('button')).toHaveCount(0)
})

test('保存设置时连点只改一次', async ({ page }) => {
  await loginOwner(page, '/settings/store')
  const { panel } = await openEditor(page, 'business_day_end')
  const tomorrow = await tomorrowFromMin(panel)
  await panel.getByLabel('时间', { exact: true }).fill('02:30')
  await panel.getByLabel('生效日期', { exact: true }).fill(tomorrow)
  const gate = deferred()
  let calls = 0
  await page.route('**/api/ops/change_setting', async (route) => {
    calls++
    await gate.promise
    await route.continue()
  })
  const save = panel.getByRole('button', { name: '保存', exact: true })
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
  await expect(page.locator('[data-ai-subgroup=direct]')).toBeVisible()
  await expect(settingCard(page, 'ai_usage')).toHaveCount(0)
})

// 左边一列目录，右边一次一页，地址带页。旧分组的地址转到它并进的那一页。
test('点目录换页，地址跟着变；旧分组地址转过去，写错的回第一页', async ({ page }) => {
  await loginOwner(page, '/settings')
  await expect(section(page, 'store')).toHaveAttribute('aria-current', 'page')
  await expect(settingCard(page, 'store_name')).toBeVisible()
  await section(page, 'commission').click()
  await expect(page).toHaveURL('/settings/commission')
  await expect(section(page, 'commission')).toHaveAttribute('aria-current', 'page')
  await expect(section(page, 'store')).not.toHaveAttribute('aria-current', 'page')
  await expect(settingCard(page, 'performance_split')).toBeVisible()
  await expect(settingCard(page, 'store_name')).toHaveCount(0)
  for (const [from, to] of [['/settings/performance', '/settings/commission'], ['/settings/receipt', '/settings/cashier'], ['/rules', '/settings'], ['/settings/nope', '/settings']] as const) {
    await page.goto(from)
    await expect(page).toHaveURL(to)
  }
  await expect(settingCard(page, 'store_name')).toBeVisible()
})

test('搜索设置跨页找，写明在哪一页，清空回到原来那页', async ({ page }) => {
  await loginOwner(page, '/settings/cashier')
  const search = page.getByRole('textbox', { name: '搜索设置', exact: true })
  await search.fill('营业日结束')
  const results = page.getByTestId('settings-results')
  await expect(results.getByRole('heading')).toContainText('1 项')
  await expect(results.locator('[data-setting=business_day_end]').getByTestId('setting-place')).toHaveText('门店')
  await expect(page.getByTestId('settings-sections').locator('[aria-current=page]')).toHaveCount(0)
  await search.fill('没有这种设置')
  await expect(results).toContainText('未找到与「没有这种设置」相关的设置')
  await search.fill('')
  await expect(results).toHaveCount(0)
  await expect(settingCard(page, 'receipt_header')).toBeVisible()
  await expect(section(page, 'cashier')).toHaveAttribute('aria-current', 'page')
})

test('Ctrl K 搜到设置项，跳到那一组并亮一下那一行', async ({ page }) => {
  await loginOwner(page)
  await page.keyboard.press('Control+k')
  const dialog = page.getByRole('dialog', { name: '搜索' })
  await dialog.getByPlaceholder('搜索顾客、员工、设置、页面，或向 AI 发送指令').fill('小票抬头')
  await dialog.getByRole('option').filter({ hasText: '小票抬头' }).first().click()
  await expect(page).toHaveURL('/settings/cashier?item=receipt_header')
  const row = settingCard(page, 'receipt_header')
  await expect(row).toHaveClass(/bg-row-hover/)
  await expect(row).not.toHaveClass(/bg-row-hover/, { timeout: 5000 })
})

// AI 成效：数来自 get_ai_health_metrics，这里用假数据看换算、换天数、没数据和出错。
function aiResults(days: number, drafts: number) {
  return {
    days, from: '2026-06-01', to: '2026-06-07',
    execution: {
      chat_turns: drafts, drafts_total: drafts, drafts_confirmed: drafts && drafts - 2, drafts_confirmed_modified: 0, drafts_rejected: drafts && 2, drafts_expired: 0, direct_actions: 0, direct_undone: 0,
      by_operation: drafts ? [{ operation: 'open_order', confirmed: drafts - 2, confirmed_modified: 0, rejected: 2, expired: 0, pending: 0, direct: 0, undone: 0 }] : []
    },
    slotfill: { total: 0, direct: 0, draft: 0, choice: 0, missing: 0, conflict: 0, error: 0, one_shot_rate: 0 },
    tools: [],
    proactive: { events_total: 0, runs_succeeded: 0, runs_failed: 0, reminders_sent: 0, reminders_acted: 0, backlog_pending: 0, dead_letter_failed: 0 },
    latency_and_cost: { first_reply_p50_ms: 0, first_reply_p90_ms: 0, first_reply_p95_ms: 0, total_p50_ms: 0, total_p95_ms: 0, input_tokens: 0, cache_hit_tokens: 0, output_tokens: 0, cache_hit_rate: 0, estimated_cost_yuan: 0, daily_budget_used_pct: 0 },
    online_quality: { sampled_turns: 0, judged_turns: 0, loop_rate: 0, avg_context_utilization_pct: 0, daily_trend: [] },
    active_alerts: []
  }
}

test('AI 成效：换天数只认最后点的那段，晚到的旧数不盖上来', async ({ page }) => {
  const slow = deferred()
  await page.route('**/api/ops/get_ai_health_metrics', async (route) => {
    const { days } = route.request().postDataJSON() as { days: number }
    if (days === 30) await slow.promise
    await route.fulfill({ json: aiResults(days, days === 7 ? 10 : days === 30 ? 20 : 40) }).catch(() => {})
  })
  await loginOwner(page, '/settings/ai-results')
  const view = page.getByTestId('ai-results')
  await expect(view.locator('[data-figure=adopted]')).toHaveText('80%')
  await expect(view.locator('[data-figure=one-shot]')).toHaveText('—')
  await expect(view.locator('[data-operation=open_order]')).toContainText('开单')
  await view.getByTestId('ai-results-range-30').click()
  await expect(view.locator('[data-figure=adopted]')).toHaveCount(0)
  await view.getByTestId('ai-results-range-90').click()
  await expect(view.locator('[data-figure=adopted]')).toHaveText('95%')
  const late = page.waitForResponse(r => r.url().includes('get_ai_health_metrics') && r.request().postDataJSON().days === 30)
  slow.resolve()
  await (await late).finished()
  await expect(view.getByTestId('adopted-note')).toHaveText('40 份里确认了 38 份')
})

test('AI 成效：读取失败能重试，一次都没用过只写一句', async ({ page }) => {
  let calls = 0
  await page.route('**/api/ops/get_ai_health_metrics', route => calls++ ? route.fulfill({ json: aiResults(7, 0) }) : route.fulfill({ status: 500, json: { title: '读不到' } }))
  await loginOwner(page, '/settings/ai-results')
  const view = page.getByTestId('ai-results')
  await view.getByRole('button', { name: '重试' }).click()
  await expect(view.getByTestId('empty-state')).toHaveText('这段时间还没有人用过 AI')
  await expect(view.locator('[data-figure]')).toHaveCount(0)
})

test('AI 成效：真接口读得到；没有经营报表权限的人看不到也进不去', async ({ page }) => {
  await loginOwner(page, '/settings/ai-results')
  await expect(page.getByTestId('ai-results').locator('[data-figure=adopted], [data-testid=empty-state]').first()).toBeVisible()
  await loginRole(page, '发型师', '/settings')
  await expect(section(page, 'ai')).toBeVisible()
  await expect(section(page, 'ai-results')).toHaveCount(0)
  await page.goto('/settings/ai-results')
  await expect(page).toHaveURL('/forbidden')
})
