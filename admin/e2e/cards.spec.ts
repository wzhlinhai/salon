import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'
import { api, apiLogin, cardAction, cash, hire, login, owner } from './helpers'

async function seed() {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = Date.now().toString(36) + Math.random().toString(36).slice(2, 8)
  const customer = (await api(token, 'create_customer', { name: `卡顾客${suffix}` })).customer
  const staff = await api(token, 'create_staff', { name: `业绩甲${suffix}`, number: `a${suffix}`, role_ids: [] })
  const second = await api(token, 'create_staff', { name: `业绩乙${suffix}`, number: `b${suffix}`, role_ids: [] })
  return { token, suffix, customer, staff, second }
}

async function blockRoute(page: Page, pattern: string) {
  let release!: () => void
  let started!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  await page.route(pattern, async (route) => {
    const response = await route.fetch()
    started()
    await blocked
    await route.fulfill({ response })
  })
  return { pending, release }
}

test('充值成功后即使弹窗已关闭也刷新余额', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const type = await api(token, 'create_card_type', { name: `刷新卡${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const card = await api(token, 'open_card', { customer_id: customer.id, card_type_id: type.id, principal: '100.00', bonus: '0.00', sales_staff_ids: [staff.id], payments: cash('100.00') })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const shown = page.locator(`[data-card="${card.id}"]`)
  await expect(shown).toContainText('本金 ¥100.00')
  let release!: () => void
  let started!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  await page.route('**/api/ops/recharge_card', async (route) => {
    const response = await route.fetch()
    started()
    await blocked
    await route.fulfill({ response })
  })
  await shown.getByRole('button', { name: '充值', exact: true }).click()
  const modal = page.getByRole('dialog', { name: /^充值 · / })
  await modal.getByLabel('本金', { exact: true }).fill('10.00')
  await modal.getByRole('combobox', { name: '业绩归属人', exact: true }).click()
  await page.getByRole('option', { name: staff.name, exact: true }).click()
  await page.keyboard.press('Escape')
  await modal.getByRole('button', { name: /^收 ¥/ }).click()
  await pending
  await page.keyboard.press('Escape')
  await expect(modal).not.toBeVisible()
  release()
  await expect(shown).toContainText('本金 ¥110.00')
})

test('调整成功后即使弹窗已关闭也刷新余额', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const type = await api(token, 'create_card_type', { name: `调整刷新卡${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const card = await api(token, 'open_card', { customer_id: customer.id, card_type_id: type.id, principal: '100.00', bonus: '0.00', sales_staff_ids: [staff.id], payments: cash('100.00') })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const shown = page.locator(`[data-card="${card.id}"]`)
  await expect(shown).toContainText('本金 ¥100.00')
  const blocked = await blockRoute(page, '**/api/ops/adjust_card')
  await cardAction(page, shown, '调整')
  const modal = page.getByRole('dialog', { name: '调整', exact: true })
  await modal.getByLabel('本金', { exact: true }).fill('120.00')
  await modal.getByLabel('原因', { exact: true }).fill('刷新测试')
  await modal.getByRole('button', { name: '保存', exact: true }).click()
  await blocked.pending
  await page.keyboard.press('Escape')
  await expect(modal).not.toBeVisible()
  blocked.release()
  await expect(shown).toContainText('本金 ¥120.00')
})

test('升级成功后即使弹窗已关闭也刷新卡类型', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const source = await api(token, 'create_card_type', { name: `升级源${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const target = await api(token, 'create_card_type', { name: `升级目标${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const card = await api(token, 'open_card', { customer_id: customer.id, card_type_id: source.id, principal: '100.00', bonus: '0.00', sales_staff_ids: [staff.id], payments: cash('100.00') })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const shown = page.locator(`[data-card="${card.id}"]`)
  await expect(shown).toContainText(source.name)
  const blocked = await blockRoute(page, '**/api/ops/upgrade_card')
  await cardAction(page, shown, '升级')
  const modal = page.getByRole('dialog', { name: '升级', exact: true })
  await modal.getByRole('combobox', { name: '目标卡类型', exact: true }).click()
  await page.getByRole('option', { name: target.name, exact: true }).click()
  await modal.getByLabel('本金', { exact: true }).fill('10.00')
  await modal.getByRole('combobox', { name: '业绩归属人', exact: true }).click()
  await page.getByRole('option', { name: staff.name, exact: true }).click()
  await page.keyboard.press('Escape')
  await modal.getByRole('button', { name: '升级', exact: true }).click()
  await blocked.pending
  await page.keyboard.press('Escape')
  await expect(modal).not.toBeVisible()
  blocked.release()
  await expect(shown).toContainText(target.name)
  await expect(shown).toContainText('本金 ¥110.00')
})

test('转余额成功后即使弹窗已关闭也刷新两张卡', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const type = await api(token, 'create_card_type', { name: `转余额卡${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const card = await api(token, 'open_card', { customer_id: customer.id, card_type_id: type.id, principal: '100.00', bonus: '0.00', sales_staff_ids: [staff.id], payments: cash('100.00') })
  const second = await api(token, 'open_card', { customer_id: customer.id, card_type_id: type.id, principal: '50.00', bonus: '0.00', sales_staff_ids: [staff.id], payments: cash('50.00') })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const shown = page.locator(`[data-card="${card.id}"]`)
  await expect(shown).toContainText('本金 ¥100.00')
  const blocked = await blockRoute(page, '**/api/ops/transfer_card_balance')
  await cardAction(page, shown, '转余额')
  const modal = page.getByRole('dialog', { name: '转余额', exact: true })
  await modal.getByRole('combobox', { name: '目标卡', exact: true }).click()
  await page.getByRole('option').filter({ hasText: second.id }).click()
  await modal.getByLabel('本金', { exact: true }).fill('10.00')
  await modal.getByLabel('原因', { exact: true }).fill('刷新测试')
  await modal.getByRole('button', { name: '确认转出', exact: true }).click()
  await blocked.pending
  await page.keyboard.press('Escape')
  await expect(modal).not.toBeVisible()
  blocked.release()
  await expect(shown).toContainText('本金 ¥90.00')
})

test('退卡成功后即使弹窗已关闭也刷新卡状态', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const type = await api(token, 'create_card_type', { name: `退卡刷新${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const card = await api(token, 'open_card', { customer_id: customer.id, card_type_id: type.id, principal: '100.00', bonus: '0.00', sales_staff_ids: [staff.id], payments: cash('100.00') })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const shown = page.locator(`[data-card="${card.id}"]`)
  await expect(shown).toContainText('本金 ¥100.00')
  const blocked = await blockRoute(page, '**/api/ops/refund_card')
  await cardAction(page, shown, '退卡')
  const modal = page.getByRole('dialog', { name: '退卡', exact: true })
  await expect(modal.getByTestId('refund-amount')).toBeVisible()
  await modal.getByRole('radiogroup', { name: '退款方式' }).getByRole('radio', { name: '现金', exact: true }).click()
  await modal.getByRole('button', { name: '退卡', exact: true }).click()
  await blocked.pending
  await page.keyboard.press('Escape')
  await expect(modal).not.toBeVisible()
  blocked.release()
  await expect(shown).toContainText('已退')
})

test('卡类型有效期、两名业绩归属人开卡、充值及流水', async ({ page }) => {
  const { suffix, customer, staff, second } = await seed()
  await login(page, owner.account, owner.password)
  await page.goto('/card-types')
  await page.getByRole('button', { name: '新建卡类型', exact: true }).click()
  const typeDialog = page.getByRole('dialog', { name: '新建卡类型', exact: true })
  const name = `储值${suffix}`
  await typeDialog.getByLabel('卡类型名称', { exact: true }).fill(name)
  await typeDialog.getByRole('combobox', { name: '有效期', exact: true }).click()
  await page.getByRole('option', { name: '开卡后 N 天', exact: true }).click()
  await typeDialog.getByLabel('天数', { exact: true }).fill('30')
  await typeDialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(typeDialog).not.toBeVisible()
  await expect(page.locator(`[data-card-type="${name}"]`)).toContainText('开卡后 30 天')
  await page.goto(`/customers/${customer.id}`)
  const detail = page.getByTestId('customer-profile')
  await detail.getByRole('button', { name: '开卡', exact: true }).click()
  const opening = page.getByRole('dialog', { name: '开卡', exact: true })
  await opening.getByRole('combobox', { name: '卡类型', exact: true }).click()
  await page.getByRole('option', { name, exact: true }).click()
  await opening.getByLabel('本金', { exact: true }).fill('1234.56')
  await opening.getByLabel('赠送金', { exact: true }).fill('0.50')
  await opening.getByRole('combobox', { name: '业绩归属人', exact: true }).click()
  await page.getByRole('option', { name: staff.name, exact: true }).click()
  await page.getByRole('option', { name: second.name, exact: true }).click()
  await page.keyboard.press('Escape')
  await opening.getByRole('button', { name: '开卡', exact: true }).click()
  await expect(opening).not.toBeVisible()
  await expect(detail).toContainText('本金 ¥1,234.56')
  await expect(detail).toContainText('赠送金 ¥0.50')
  await detail.getByRole('button', { name: '充值', exact: true }).click()
  const recharge = page.getByRole('dialog', { name: /^充值 · / })
  await recharge.getByLabel('本金', { exact: true }).fill('0.50')
  await recharge.getByLabel('赠送金', { exact: true }).fill('10.00')
  await expect(recharge.getByTestId('recharge-preview')).toContainText('充 ¥0.50 送 ¥10')
  await recharge.getByRole('combobox', { name: '业绩归属人', exact: true }).click()
  await page.getByRole('option', { name: staff.name, exact: true }).click()
  await page.keyboard.press('Escape')
  await recharge.getByRole('button', { name: /^收 ¥/ }).click()
  await expect(recharge).not.toBeVisible()
  await expect(detail).toContainText('本金 ¥1,235.06')
  await expect(detail).toContainText('赠送金 ¥10.50')
  await cardAction(page, detail, '流水')
  await expect(page.getByTestId('card-ledger-entry')).toHaveCount(2)
  await expect(page.getByTestId('card-ledger-entry').last()).toContainText(staff.name)
  await expect(page.getByTestId('card-ledger-entry').last()).toContainText(second.name)
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText('1234.56 + 0.50 = 1235.06')
})

test('切换顾客后丢弃迟到的卡列表', async ({ page }) => {
  const { token, suffix, customer: a } = await seed()
  const b = (await api(token, 'create_customer', { name: `卡乙${suffix}` })).customer
  const ct = await api(token, 'create_card_type', { name: `甲专有卡${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const me = await api(token, 'get_me', {})
  await api(token, 'open_card', { customer_id: a.id, card_type_id: ct.id, principal: '99.00', bonus: '0.00', sales_staff_ids: [me.staff.id], payments: cash('99.00') })
  let release!: () => void
  let started!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  await page.route('**/api/ops/list_customer_cards', async (route) => {
    const response = await route.fetch()
    if (route.request().postDataJSON().customer_id === a.id) {
      started()
      await blocked
    }
    await route.fulfill({ response })
  })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${a.id}`)
  await pending
  await page.evaluate((id) => {
    window.history.pushState({}, '', `/customers/${id}`)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }, b.id)
  const detail = page.getByTestId('customer-profile')
  await expect(detail.getByRole('heading', { name: b.name, exact: true })).toBeVisible()
  await expect(detail).toContainText('还没有卡')
  const late = page.waitForResponse(r => r.url().endsWith('/api/ops/list_customer_cards') && r.request().postDataJSON().customer_id === a.id)
  release()
  await (await late).finished()
  // eslint-disable-next-line no-restricted-syntax -- 被丢弃的响应没有状态变化，等待组件回调执行后断言。
  await page.waitForTimeout(500)
  await expect(detail).toContainText('还没有卡')
  await expect(detail).not.toContainText(ct.name)
})

test('无开卡权限不显示开卡和充值按钮', async ({ page }) => {
  const { token, suffix, customer } = await seed()
  const ct = await api(token, 'create_card_type', { name: `只读卡${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const me = await api(token, 'get_me', {})
  await api(token, 'open_card', { customer_id: customer.id, card_type_id: ct.id, principal: '1.00', bonus: '0.00', sales_staff_ids: [me.staff.id], payments: cash('1.00') })
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await page.goto(`/customers/${customer.id}`)
  const detail = page.getByTestId('customer-profile')
  await expect(detail).toContainText(ct.name)
  await expect(detail.getByRole('button', { name: '开卡', exact: true })).toHaveCount(0)
  await expect(detail.getByRole('button', { name: '充值', exact: true })).toHaveCount(0)
  await detail.getByRole('button', { name: `${ct.name} 的操作`, exact: true }).click()
  await expect(page.getByRole('menuitem', { name: '流水', exact: true })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: '调整', exact: true })).toHaveCount(0)
})

test('切回同一顾客后丢弃第一次卡列表，保留第二次响应', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = Date.now().toString(36) + Math.random().toString(36).slice(2, 8)
  const a = (await api(token, 'create_customer', { name: `回切卡甲${suffix}` })).customer
  const b = (await api(token, 'create_customer', { name: `回切卡乙${suffix}` })).customer
  const ct = await api(token, 'create_card_type', { name: `回切卡${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const me = await api(token, 'get_me', {})
  const card = await api(token, 'open_card', { customer_id: a.id, card_type_id: ct.id, principal: '99.00', bonus: '0.00', sales_staff_ids: [me.staff.id], payments: cash('99.00') })
  let release!: () => void
  let started!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  let firstA = true
  await page.route('**/api/ops/list_customer_cards', async (route) => {
    if (route.request().postDataJSON().customer_id === a.id && firstA) {
      firstA = false
      const response = await route.fetch()
      started()
      await blocked
      await route.fulfill({ response })
    } else {
      await route.continue()
    }
  })
  try {
    await login(page, owner.account, owner.password)
    await page.goto(`/customers/${a.id}`)
    await pending
    await page.evaluate((id) => {
      window.history.pushState({}, '', `/customers/${id}`)
      window.dispatchEvent(new PopStateEvent('popstate'))
    }, b.id)
    const detail = page.getByTestId('customer-profile')
    await expect(detail.getByRole('heading', { name: b.name, exact: true })).toBeVisible()
    await expect(detail).toContainText('还没有卡')
    await api(token, 'recharge_card', { card_id: card.id, principal: '24.56', bonus: '0.50', sales_staff_ids: [me.staff.id], payments: cash('24.56') })
    await page.evaluate((id) => {
      window.history.pushState({}, '', `/customers/${id}`)
      window.dispatchEvent(new PopStateEvent('popstate'))
    }, a.id)
    await expect(detail.getByRole('heading', { name: a.name, exact: true })).toBeVisible()
    const shownCard = detail.locator(`[data-card="${card.id}"]`)
    await expect(shownCard).toContainText('本金 ¥123.56')
    await expect(shownCard).toContainText('赠送金 ¥0.50')
    const late = page.waitForResponse(r => r.url().endsWith('/api/ops/list_customer_cards') && r.request().postDataJSON().customer_id === a.id)
    release()
    await (await late).finished()
    // eslint-disable-next-line no-restricted-syntax -- 同一顾客的旧响应被丢弃没有状态变化，等待组件回调后确认仍显示第二次响应。
    await page.waitForTimeout(500)
    await expect(shownCard).toContainText('本金 ¥123.56')
    await expect(shownCard).toContainText('赠送金 ¥0.50')
    await expect(shownCard).not.toContainText('本金 ¥99.00')
  } finally {
    release()
  }
})

test('同一顾客开卡刷新后丢弃迟到的首次卡列表', async ({ page }) => {
  const { suffix, customer, staff } = await seed()
  const token = await apiLogin(owner.account, owner.password)
  const ct = await api(token, 'create_card_type', { name: `刷新卡${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  let release!: () => void
  let started!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  let first = true
  await page.route('**/api/ops/list_customer_cards', async (route) => {
    if (route.request().postDataJSON().customer_id === customer.id && first) {
      first = false
      const response = await route.fetch()
      started()
      await blocked
      await route.fulfill({ response })
    } else await route.continue()
  })
  try {
    await login(page, owner.account, owner.password)
    await page.goto(`/customers/${customer.id}`)
    await pending
    const detail = page.getByTestId('customer-profile')
    await detail.getByRole('button', { name: '开卡', exact: true }).click()
    const opening = page.getByRole('dialog', { name: '开卡', exact: true })
    await opening.getByRole('combobox', { name: '卡类型', exact: true }).click()
    await page.getByRole('option', { name: ct.name, exact: true }).click()
    await opening.getByLabel('本金', { exact: true }).fill('123.45')
    await opening.getByRole('combobox', { name: '业绩归属人', exact: true }).click()
    await page.getByRole('option', { name: staff.name, exact: true }).click()
    await page.keyboard.press('Escape')
    await opening.getByRole('button', { name: '开卡', exact: true }).click()
    await expect(opening).not.toBeVisible()
    const shown = detail.locator('[data-card]').filter({ hasText: ct.name })
    await expect(shown).toContainText('本金 ¥123.45')
    const late = page.waitForResponse(r => r.url().endsWith('/api/ops/list_customer_cards') && r.request().postDataJSON().customer_id === customer.id)
    release()
    await (await late).finished()
    // eslint-disable-next-line no-restricted-syntax -- 丢弃旧响应没有 DOM 变化，等待回调执行后确认新卡仍在。
    await page.waitForTimeout(500)
    await expect(shown).toContainText('本金 ¥123.45')
    await expect(detail).not.toContainText('还没有卡')
  } finally {
    release()
  }
})

test('调整余额、记录原因并清除有效期', async ({ page }) => {
  const { token, suffix, customer } = await seed()
  const ct = await api(token, 'create_card_type', { name: `调整卡${suffix}`, kind: 'stored_value', validity_kind: 'fixed_date', validity_date: '2030-01-01' })
  const me = await api(token, 'get_me', {})
  const card = await api(token, 'open_card', { customer_id: customer.id, card_type_id: ct.id, principal: '100.00', bonus: '0.50', sales_staff_ids: [me.staff.id], payments: cash('100.00') })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const shown = page.locator(`[data-card="${card.id}"]`)
  await cardAction(page, shown, '调整')
  const modal = page.getByRole('dialog', { name: '调整', exact: true })
  await expect(modal.getByLabel('本金', { exact: true })).toHaveValue('100.00')
  await modal.getByLabel('本金', { exact: true }).fill('80.00')
  await modal.getByLabel('原因', { exact: true }).fill('核对原始收款')
  await modal.getByRole('button', { name: '保存', exact: true }).click()
  await expect(modal).not.toBeVisible()
  await cardAction(page, shown, '流水')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText('100.00 + -20.00 = 80.00')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText('核对原始收款')
  await cardAction(page, shown, '调整记录')
  await expect(page.getByTestId('card-adjustment-entry')).toContainText('核对原始收款')
  await cardAction(page, shown, '调整')
  await modal.getByRole('switch', { name: '有效期不限', exact: true }).click()
  await modal.getByLabel('原因', { exact: true }).fill('原卡不限期')
  let submitted: Record<string, unknown> = {}
  await page.route('**/api/ops/adjust_card', async (route) => {
    submitted = route.request().postDataJSON()
    await route.continue()
  })
  await modal.getByRole('button', { name: '保存', exact: true }).click()
  await expect(modal).not.toBeVisible()
  await expect(shown).toContainText('有效期 不限')
  expect(submitted).toEqual({ card_id: card.id, reason: '原卡不限期', expiry: { expires_on: null } })
  await cardAction(page, shown, '调整记录')
  await expect(page.getByTestId('card-adjustment-entry').first()).toContainText('2030-01-01 → 不限')
})

test('调整记录切走再切回同一卡丢弃旧响应', async ({ page }) => {
  const { token, suffix, customer: a } = await seed()
  const ct = await api(token, 'create_card_type', { name: `回切调整${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const me = await api(token, 'get_me', {})
  const card = await api(token, 'open_card', { customer_id: a.id, card_type_id: ct.id, principal: '100.00', bonus: '0.00', sales_staff_ids: [me.staff.id], payments: cash('100.00') })
  const b = await api(token, 'open_card', { customer_id: a.id, card_type_id: ct.id, principal: '100.00', bonus: '0.00', sales_staff_ids: [me.staff.id], payments: cash('100.00') })
  await api(token, 'adjust_card', { card_id: card.id, principal: '90.00', reason: '第一次更正' })
  let release!: () => void
  let started!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  let first = true
  await page.route('**/api/ops/list_card_adjustments', async (route) => {
    if (route.request().postDataJSON().card_id === card.id && first) {
      first = false
      const response = await route.fetch()
      started()
      await blocked
      await route.fulfill({ response })
    } else await route.continue()
  })
  try {
    await login(page, owner.account, owner.password)
    await page.goto(`/customers/${a.id}`)
    const shown = page.locator(`[data-card="${card.id}"]`)
    await cardAction(page, shown, '调整记录')
    await pending
    // 保持同一个卡面板，切到另一张卡再切回，才能验证游标列表的请求代次保护。
    const other = page.locator(`[data-card="${b.id}"]`)
    const otherResponse = page.waitForResponse(r => r.url().endsWith('/api/ops/list_card_adjustments') && r.request().postDataJSON().card_id === b.id)
    await cardAction(page, other, '调整记录')
    await (await otherResponse).finished()
    await expect(page.getByTestId('card-adjustment-entry')).toHaveCount(0)
    await api(token, 'adjust_card', { card_id: card.id, principal: '80.00', reason: '第二次更正' })
    await cardAction(page, shown, '调整记录')
    await expect(page.getByTestId('card-adjustment-entry')).toHaveCount(2)
    await expect(page.getByTestId('card-adjustment-entry').first()).toContainText('第二次更正')
    const late = page.waitForResponse(r => r.url().endsWith('/api/ops/list_card_adjustments') && r.request().postDataJSON().card_id === card.id)
    release()
    await (await late).finished()
    // eslint-disable-next-line no-restricted-syntax -- 旧响应被丢弃没有状态变化，等待组件回调后断言第二次结果。
    await page.waitForTimeout(500)
    await expect(page.getByTestId('card-adjustment-entry')).toHaveCount(2)
    await expect(page.getByTestId('card-adjustment-entry').first()).toContainText('第二次更正')
  } finally {
    release()
  }
})

test('次卡和套餐：两个项目、开卡、调整赠送次数及记录', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const projects = []
  for (const name of ['剪发', '烫发']) projects.push(await api(token, 'create_item', { name: `${name}${suffix}`, price: '30.00', discountable: true, labor_fee_amount: null, labor_fee_percent: null, positions: [], level_prices: [] }))
  await login(page, owner.account, owner.password)
  for (const kind of ['次卡', '套餐']) {
    await page.goto('/card-types')
    await page.getByRole('button', { name: '新建卡类型', exact: true }).click()
    const modal = page.getByRole('dialog', { name: '新建卡类型', exact: true })
    await modal.getByLabel('卡类型名称', { exact: true }).fill(`${kind}${suffix}`)
    await modal.getByRole('combobox', { name: '种类', exact: true }).click()
    await page.getByRole('option', { name: kind, exact: true }).click()
    for (const project of projects) {
      await modal.getByRole('button', { name: '添加项目', exact: true }).click()
      const row = modal.getByTestId('card-type-item').last()
      await row.getByRole('combobox', { name: '项目', exact: true }).click()
      await page.getByRole('option', { name: project.name, exact: true }).click()
      await row.getByLabel('购买次数', { exact: true }).fill('10')
      await row.getByLabel('赠送次数', { exact: true }).fill('3')
      await row.getByLabel('单次金额', { exact: true }).fill('12.34')
    }
    await expect(modal).toContainText('次数售价 246.80')
    await modal.getByRole('button', { name: '保存', exact: true }).click()
    await expect(modal).not.toBeVisible()
    await page.goto(`/customers/${customer.id}`)
    const detail = page.getByTestId('customer-profile')
    await detail.getByRole('button', { name: '开卡', exact: true }).click()
    const opening = page.getByRole('dialog', { name: '开卡', exact: true })
    await opening.getByRole('combobox', { name: '卡类型', exact: true }).click()
    await page.getByRole('option', { name: `${kind}${suffix}`, exact: true }).click()
    await expect(opening).toContainText('购买 10 · 赠送 3')
    if (kind === '次卡') await expect(opening.getByLabel('本金', { exact: true })).toHaveCount(0)
    else await opening.getByLabel('本金', { exact: true }).fill('100.00')
    await opening.getByRole('combobox', { name: '业绩归属人', exact: true }).click()
    await page.getByRole('option', { name: staff.name, exact: true }).click()
    await page.keyboard.press('Escape')
    await opening.getByRole('button', { name: '开卡', exact: true }).click()
    await expect(opening).not.toBeVisible()
    const shown = detail.locator('[data-card]').filter({ hasText: `${kind}${suffix}` })
    await expect(shown.getByTestId('remaining-counts')).toHaveCount(2)
    if (kind === '次卡') await expect(shown.getByRole('button', { name: '充值', exact: true })).toHaveCount(0)
    else await expect(shown.getByRole('button', { name: '充值', exact: true })).toBeVisible()
    await cardAction(page, shown, '调整')
    const adjustment = page.getByRole('dialog', { name: '调整', exact: true })
    for (const label of ['本金', '赠送金']) {
      const input = adjustment.getByLabel(label, { exact: true })
      if (kind === '次卡') await expect(input).toHaveCount(0)
      else await expect(input).toBeVisible()
    }
    await adjustment.getByLabel(`${projects[0].name}赠送次数`, { exact: true }).fill('1')
    await adjustment.getByLabel('原因', { exact: true }).fill('核对赠送次数')
    const submitted = page.waitForRequest('**/api/ops/adjust_card')
    await adjustment.getByRole('button', { name: '保存', exact: true }).click()
    const body = (await submitted).postDataJSON()
    expect(body).not.toHaveProperty('principal')
    expect(body).not.toHaveProperty('bonus')
    await expect(adjustment).not.toBeVisible()
    await expect(shown.getByTestId('remaining-counts').filter({ hasText: projects[0].name })).toContainText('赠送 1')
    await cardAction(page, shown, '次数流水')
    await expect(page.getByTestId('card-count-entry').first()).toContainText('3 + -2 = 1')
    await expect(page.getByTestId('card-count-entry').first()).toContainText('核对赠送次数')
    await cardAction(page, shown, '调整记录')
    await expect(page.getByTestId('card-adjustment-entry')).toContainText(`${projects[0].name} 赠送3 → 1`)
    await expect(page.getByTestId('card-adjustment-entry')).toContainText('核对赠送次数')
  }
})

test('次卡历史余额异常：先核对并明确勾选，才能提交清零', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const project = await api(token, 'create_item', { name: `剪发${suffix}`, price: '12.34', discountable: true, labor_fee_amount: null, labor_fee_percent: null, positions: [], level_prices: [] })
  const ct = await api(token, 'create_card_type', { name: `旧次卡${suffix}`, kind: 'count', validity_kind: 'none', items: [{ item_id: project.id, paid_count: 10, gift_count: 3, unit_price: '12.34' }] })
  const card = await api(token, 'open_card', { customer_id: customer.id, card_type_id: ct.id, principal: '0.00', bonus: '0.00', sales_staff_ids: [staff.id], payments: cash('123.40') })
  // 新接口已不能生成异常次卡。只在浏览器模拟旧卡的读写，不修改实际账目。
  await page.route('**/api/ops/list_customer_cards', async (route) => {
    const response = await route.fetch()
    const data = await response.json()
    Object.assign(data.items[0], { principal: '71.50', bonus: '16.00' })
    await route.fulfill({ response, json: data })
  }, { times: 1 })
  await page.route('**/api/ops/adjust_card', route => route.fulfill({ json: {} }))
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const shown = page.locator(`[data-card="${card.id}"]`)
  await expect(shown).toContainText('次卡余额异常')
  await expect(shown).toContainText('请在「调整」中核对并更正')
  const modal = page.getByRole('dialog', { name: '调整', exact: true })
  const acknowledge = modal.getByRole('checkbox', { name: /已核对/ })
  const save = modal.getByRole('button', { name: '保存', exact: true })
  await shown.getByRole('button', { name: / 的操作$/ }).click()
  await expect(page.getByRole('menuitem', { name: '调整', exact: true })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: '转余额', exact: true })).toHaveCount(0)
  await page.getByRole('menuitem', { name: '调整', exact: true }).click()
  await expect(modal).toContainText('本金 ¥71.50')
  await expect(modal).toContainText('赠送金 ¥16.00')
  await expect(modal.getByLabel('本金', { exact: true })).toHaveCount(0)
  await acknowledge.check()
  await expect(save).toBeDisabled()
  await modal.getByRole('button', { name: '取消', exact: true }).click()
  await expect(modal).not.toBeVisible()
  await cardAction(page, shown, '调整')
  await modal.getByLabel('原因', { exact: true }).fill('核对原始单据，纠正旧余额')
  await expect(acknowledge).not.toBeChecked()
  await expect(save).toBeDisabled()
  await acknowledge.check()
  const submitted = page.waitForRequest('**/api/ops/adjust_card')
  await save.click()
  expect((await submitted).postDataJSON()).toEqual({ card_id: card.id, reason: '核对原始单据，纠正旧余额', principal: '0.00', bonus: '0.00' })
  await expect(modal).not.toBeVisible()
  await expect(shown).not.toContainText('次卡余额异常')
  await expect(shown.getByTestId('remaining-counts')).toContainText('购买 10 · 赠送 3')
})

test('次数流水 A→B→A 丢弃旧响应', async ({ page }) => {
  const { token, suffix, customer: a } = await seed()
  const project = await api(token, 'create_item', { name: `次数项目${suffix}`, price: '12.34', discountable: true, labor_fee_amount: null, labor_fee_percent: null, positions: [], level_prices: [] })
  const ct = await api(token, 'create_card_type', { name: `回切调整${suffix}`, kind: 'count', validity_kind: 'none', items: [{ item_id: project.id, paid_count: 10, gift_count: 3, unit_price: '12.34' }] })
  const me = await api(token, 'get_me', {})
  const card = await api(token, 'open_card', { customer_id: a.id, card_type_id: ct.id, principal: '0.00', bonus: '0.00', sales_staff_ids: [me.staff.id], payments: cash('123.40') })
  const b = await api(token, 'open_card', { customer_id: a.id, card_type_id: ct.id, principal: '0.00', bonus: '0.00', sales_staff_ids: [me.staff.id], payments: cash('123.40') })
  await api(token, 'adjust_card', { card_id: card.id, counts: [{ item_id: project.id, paid: 10, gift: 2 }], reason: '第一次更正' })
  let release!: () => void
  let started!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  let first = true
  await page.route('**/api/ops/list_card_counts', async (route) => {
    if (route.request().postDataJSON().card_id === card.id && first) {
      first = false
      const response = await route.fetch()
      started()
      await blocked
      await route.fulfill({ response })
    } else await route.continue()
  })
  try {
    await login(page, owner.account, owner.password)
    await page.goto(`/customers/${a.id}`)
    const shown = page.locator(`[data-card="${card.id}"]`)
    await cardAction(page, shown, '次数流水')
    await pending
    // 保持同一个卡面板，切到另一张卡再切回，才能验证游标列表的请求代次保护。
    const other = page.locator(`[data-card="${b.id}"]`)
    const otherResponse = page.waitForResponse(r => r.url().endsWith('/api/ops/list_card_counts') && r.request().postDataJSON().card_id === b.id)
    await cardAction(page, other, '次数流水')
    await (await otherResponse).finished()
    // 侧滑里换成另一张卡自己的流水（开卡那一条）。
    await expect(page.getByTestId('card-count-entry')).toHaveCount(1)
    await api(token, 'adjust_card', { card_id: card.id, counts: [{ item_id: project.id, paid: 10, gift: 1 }], reason: '第二次更正' })
    await cardAction(page, shown, '次数流水')
    await expect(page.getByTestId('card-count-entry')).toHaveCount(3)
    await expect(page.getByTestId('card-count-entry').first()).toContainText('第二次更正')
    const late = page.waitForResponse(r => r.url().endsWith('/api/ops/list_card_counts') && r.request().postDataJSON().card_id === card.id)
    release()
    await (await late).finished()
    // eslint-disable-next-line no-restricted-syntax -- 旧响应被丢弃没有状态变化，等待组件回调后断言第二次结果。
    await page.waitForTimeout(500)
    await expect(page.getByTestId('card-count-entry')).toHaveCount(3)
    await expect(page.getByTestId('card-count-entry').first()).toContainText('第二次更正')
  } finally {
    release()
  }
})

test('升级规则累计充值、自动升级、补差价升级及转余额流水', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const types = []
  for (const name of ['基础', '银卡', '金卡']) types.push(await api(token, 'create_card_type', { name: `${name}${suffix}`, kind: 'stored_value', validity_kind: 'none' }))
  const card = await api(token, 'open_card', { customer_id: customer.id, card_type_id: types[0].id, principal: '100.00', bonus: '10.00', sales_staff_ids: [staff.id], payments: cash('100.00') })
  const second = await api(token, 'open_card', { customer_id: customer.id, card_type_id: types[0].id, principal: '50.00', bonus: '0.00', sales_staff_ids: [staff.id], payments: cash('50.00') })
  await login(page, owner.account, owner.password)
  await page.goto('/card-types')
  await page.getByRole('button', { name: '新建升级规则', exact: true }).click()
  const rule = page.getByRole('dialog', { name: '新建升级规则', exact: true })
  await rule.getByRole('combobox', { name: '原卡类型', exact: true }).click()
  await page.getByRole('option', { name: types[0].name, exact: true }).click()
  await rule.getByRole('combobox', { name: '目标卡类型', exact: true }).click()
  await page.getByRole('option', { name: types[1].name, exact: true }).click()
  await rule.getByRole('combobox', { name: '条件', exact: true }).click()
  await page.getByRole('option', { name: '累计充值本金 ≥', exact: true }).click()
  await rule.getByLabel('门槛', { exact: true }).fill('150.00')
  await rule.getByRole('button', { name: '保存', exact: true }).click()
  await expect(rule).not.toBeVisible()
  await expect(page.getByTestId('upgrade-rule').filter({ hasText: types[0].name })).toContainText('累计充值本金 ≥ 150.00')
  await page.goto(`/customers/${customer.id}`)
  const shown = page.locator(`[data-card="${card.id}"]`)
  await shown.getByRole('button', { name: '充值', exact: true }).click()
  const recharge = page.getByRole('dialog', { name: /^充值 · / })
  await recharge.getByLabel('本金', { exact: true }).fill('50.00')
  await recharge.getByRole('combobox', { name: '业绩归属人', exact: true }).click()
  await page.getByRole('option', { name: staff.name, exact: true }).click()
  await page.keyboard.press('Escape')
  await recharge.getByRole('button', { name: /^收 ¥/ }).click()
  await expect(recharge).not.toBeVisible()
  await expect(page.getByText(`已充值，自动升级为 ${types[1].name}`, { exact: true })).toBeVisible()
  await expect(shown).toContainText(types[1].name)
  await cardAction(page, shown, '升级记录')
  await expect(page.getByTestId('card-upgrade-entry')).toContainText(`${types[0].name} → ${types[1].name}`)
  await expect(page.getByTestId('card-upgrade-entry')).toContainText('自动升级')
  await cardAction(page, shown, '升级')
  const upgrade = page.getByRole('dialog', { name: '升级', exact: true })
  await upgrade.getByRole('combobox', { name: '目标卡类型', exact: true }).click()
  await page.getByRole('option', { name: types[2].name, exact: true }).click()
  await upgrade.getByLabel('本金', { exact: true }).fill('20.00')
  await upgrade.getByLabel('赠送金', { exact: true }).fill('2.00')
  await upgrade.getByRole('combobox', { name: '业绩归属人', exact: true }).click()
  await page.getByRole('option', { name: staff.name, exact: true }).click()
  await page.keyboard.press('Escape')
  await upgrade.getByRole('button', { name: '升级', exact: true }).click()
  await expect(upgrade).not.toBeVisible()
  await expect(shown).toContainText(types[2].name)
  await expect(shown).toContainText('本金 ¥170.00')
  await cardAction(page, shown, '升级记录')
  await expect(page.getByTestId('card-upgrade-entry')).toHaveCount(2)
  await cardAction(page, shown, '流水')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText('升级')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText('150.00 + 20.00 = 170.00')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText(staff.name)
  await cardAction(page, shown, '转余额')
  const transfer = page.getByRole('dialog', { name: '转余额', exact: true })
  await transfer.getByRole('combobox', { name: '目标卡', exact: true }).click()
  await page.getByRole('option', { name: `${types[0].name} · ${second.id}`, exact: true }).click()
  await transfer.getByLabel('本金', { exact: true }).fill('10.00')
  await transfer.getByLabel('赠送金', { exact: true }).fill('1.00')
  await transfer.getByLabel('原因', { exact: true }).fill('同顾客余额归集')
  await transfer.getByRole('button', { name: '确认转出', exact: true }).click()
  await expect(transfer).not.toBeVisible()
  await expect(shown).toContainText('本金 ¥160.00')
  await cardAction(page, shown, '流水')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText('转出')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText('同顾客余额归集')
  const destination = page.locator(`[data-card="${second.id}"]`)
  await expect(destination).toContainText('本金 ¥60.00')
  await expect(destination).toContainText('赠送金 ¥1.00')
  await cardAction(page, destination, '流水')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText('转入')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText('同顾客余额归集')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText(`（${card.id.slice(-6)}）`)
})

test('升级记录 A→B→A 丢弃旧响应', async ({ page }) => {
  const { token, suffix, customer: a } = await seed()
  const types = []
  for (const name of ['基础', '银卡', '金卡']) types.push(await api(token, 'create_card_type', { name: `${name}${suffix}`, kind: 'stored_value', validity_kind: 'none' }))
  const me = await api(token, 'get_me', {})
  const card = await api(token, 'open_card', { customer_id: a.id, card_type_id: types[0].id, principal: '100.00', bonus: '0.00', sales_staff_ids: [me.staff.id], payments: cash('100.00') })
  const b = await api(token, 'open_card', { customer_id: a.id, card_type_id: types[0].id, principal: '100.00', bonus: '0.00', sales_staff_ids: [me.staff.id], payments: cash('100.00') })
  await api(token, 'upgrade_card', { card_id: card.id, to_type_id: types[1].id, principal: '0.00', bonus: '0.00', payments: [] })
  let release!: () => void
  let started!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  let first = true
  await page.route('**/api/ops/list_card_upgrades', async (route) => {
    if (route.request().postDataJSON().card_id === card.id && first) {
      first = false
      const response = await route.fetch()
      started()
      await blocked
      await route.fulfill({ response })
    } else await route.continue()
  })
  try {
    await login(page, owner.account, owner.password)
    await page.goto(`/customers/${a.id}`)
    const shown = page.locator(`[data-card="${card.id}"]`)
    await cardAction(page, shown, '升级记录')
    await pending
    // 保持同一个卡面板，切到另一张卡再切回，才能验证游标列表的请求代次保护。
    const other = page.locator(`[data-card="${b.id}"]`)
    const otherResponse = page.waitForResponse(r => r.url().endsWith('/api/ops/list_card_upgrades') && r.request().postDataJSON().card_id === b.id)
    await cardAction(page, other, '升级记录')
    await (await otherResponse).finished()
    await expect(page.getByTestId('card-upgrade-entry')).toHaveCount(0)
    await api(token, 'upgrade_card', { card_id: card.id, to_type_id: types[2].id, principal: '0.00', bonus: '0.00', payments: [] })
    await cardAction(page, shown, '升级记录')
    await expect(page.getByTestId('card-upgrade-entry')).toHaveCount(2)
    await expect(page.getByTestId('card-upgrade-entry').first()).toContainText(types[2].name)
    const late = page.waitForResponse(r => r.url().endsWith('/api/ops/list_card_upgrades') && r.request().postDataJSON().card_id === card.id)
    release()
    await (await late).finished()
    // eslint-disable-next-line no-restricted-syntax -- 旧响应被丢弃不会更新 DOM，等待组件回调后确认第二次结果仍在。
    await page.waitForTimeout(500)
    await expect(page.getByTestId('card-upgrade-entry')).toHaveCount(2)
    await expect(page.getByTestId('card-upgrade-entry').first()).toContainText(types[2].name)
  } finally {
    release()
  }
})

test('积分流水 A→B→A 丢弃旧响应', async ({ page }) => {
  const { token, suffix, customer: a } = await seed()
  const ct = await api(token, 'create_card_type', { name: `回切调整${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const me = await api(token, 'get_me', {})
  const card = await api(token, 'open_card', { customer_id: a.id, card_type_id: ct.id, principal: '0.00', bonus: '0.00', sales_staff_ids: [me.staff.id], payments: [] })
  const b = await api(token, 'open_card', { customer_id: a.id, card_type_id: ct.id, principal: '0.00', bonus: '0.00', sales_staff_ids: [me.staff.id], payments: [] })
  await api(token, 'adjust_card', { card_id: card.id, points: 90, reason: '第一次更正' })
  let release!: () => void
  let started!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  let first = true
  await page.route('**/api/ops/list_card_points', async (route) => {
    if (route.request().postDataJSON().card_id === card.id && first) {
      first = false
      const response = await route.fetch()
      started()
      await blocked
      await route.fulfill({ response })
    } else await route.continue()
  })
  try {
    await login(page, owner.account, owner.password)
    await page.goto(`/customers/${a.id}`)
    const shown = page.locator(`[data-card="${card.id}"]`)
    await cardAction(page, shown, '积分流水')
    await pending
    // 保持同一个卡面板，切到另一张卡再切回，才能验证游标列表的请求代次保护。
    const other = page.locator(`[data-card="${b.id}"]`)
    const otherResponse = page.waitForResponse(r => r.url().endsWith('/api/ops/list_card_points') && r.request().postDataJSON().card_id === b.id)
    await cardAction(page, other, '积分流水')
    await (await otherResponse).finished()
    await expect(page.getByTestId('card-points-entry')).toHaveCount(0)
    await api(token, 'adjust_card', { card_id: card.id, points: 80, reason: '第二次更正' })
    await cardAction(page, shown, '积分流水')
    await expect(page.getByTestId('card-points-entry')).toHaveCount(2)
    await expect(page.getByTestId('card-points-entry').first()).toContainText('第二次更正')
    const late = page.waitForResponse(r => r.url().endsWith('/api/ops/list_card_points') && r.request().postDataJSON().card_id === card.id)
    release()
    await (await late).finished()
    // eslint-disable-next-line no-restricted-syntax -- 旧响应被丢弃没有状态变化，等待组件回调后断言第二次结果。
    await page.waitForTimeout(500)
    await expect(page.getByTestId('card-points-entry')).toHaveCount(2)
    await expect(page.getByTestId('card-points-entry').first()).toContainText('第二次更正')
  } finally {
    release()
  }
})

test('充值积分、积分流水和调整积分', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const settings = await api(token, 'get_settings', {})
  await api(token, 'change_setting', { key: 'points_per_recharge_yuan', value: 10, effective_from: settings.business_date })
  try {
    const ct = await api(token, 'create_card_type', { name: `积分卡${suffix}`, kind: 'stored_value', validity_kind: 'none' })
    const card = await api(token, 'open_card', { customer_id: customer.id, card_type_id: ct.id, principal: '100.00', bonus: '999.00', sales_staff_ids: [staff.id], payments: cash('100.00') })
    await login(page, owner.account, owner.password)
    await page.goto(`/customers/${customer.id}`)
    const shown = page.locator(`[data-card="${card.id}"]`)
    await expect(shown).toContainText('积分 10')
    await shown.getByRole('button', { name: '充值', exact: true }).click()
    const recharge = page.getByRole('dialog', { name: /^充值 · / })
    await recharge.getByLabel('本金', { exact: true }).fill('25.99')
    await recharge.getByLabel('赠送金', { exact: true }).fill('100.00')
    await recharge.getByRole('combobox', { name: '业绩归属人', exact: true }).click()
    await page.getByRole('option', { name: staff.name, exact: true }).click()
    await page.keyboard.press('Escape')
    await recharge.getByRole('button', { name: /^收 ¥/ }).click()
    await expect(recharge).not.toBeVisible()
    await expect(shown).toContainText('积分 12')
    await cardAction(page, shown, '积分流水')
    await expect(page.getByTestId('card-points-entry')).toHaveCount(2)
    await expect(page.getByTestId('card-points-entry').first()).toContainText('10 + 2 = 12')
    await cardAction(page, shown, '调整')
    const adjust = page.getByRole('dialog', { name: '调整', exact: true })
    await adjust.getByLabel('积分', { exact: true }).fill('5')
    await adjust.getByLabel('原因', { exact: true }).fill('核对积分')
    await adjust.getByRole('button', { name: '保存', exact: true }).click()
    await expect(adjust).not.toBeVisible()
    await cardAction(page, shown, '积分流水')
    await expect(page.getByTestId('card-points-entry')).toHaveCount(3)
    await expect(page.getByTestId('card-points-entry').first()).toContainText('12 + -7 = 5')
    await expect(page.getByTestId('card-points-entry').first()).toContainText('核对积分')
  } finally {
    await api(token, 'change_setting', { key: 'points_per_recharge_yuan', value: null, effective_from: settings.business_date })
  }
})

test('卡类型折扣率创建、清空及次卡隐藏', async ({ page }) => {
  const { suffix } = await seed()
  await login(page, owner.account, owner.password)
  await page.goto('/card-types')
  await page.getByRole('button', { name: '新建卡类型', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '新建卡类型', exact: true, includeHidden: true })
  const name = `折扣卡${suffix}`
  await dialog.getByLabel('卡类型名称', { exact: true }).fill(name)
  await dialog.getByLabel('折扣率', { exact: true }).fill('8.8')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(dialog).not.toBeVisible()
  const row = page.locator(`[data-card-type="${name}"]`)
  await expect(row).toContainText('8.8 折')
  await row.getByRole('button', { name: '编辑', exact: true }).click()
  const editing = page.getByRole('dialog', { name: '编辑卡类型', exact: true })
  await expect(editing.getByLabel('折扣率', { exact: true })).toHaveValue('8.8')
  await editing.getByLabel('折扣率', { exact: true }).fill('')
  await editing.getByRole('button', { name: '保存', exact: true }).click()
  await expect(editing).not.toBeVisible()
  await expect(row).not.toContainText('8.8 折')
  await page.getByRole('button', { name: '新建卡类型', exact: true }).click()
  await dialog.getByRole('combobox', { name: '种类', exact: true }).click()
  await page.getByRole('option', { name: '次卡', exact: true }).click()
  await expect(dialog.getByText('折扣率', { exact: true })).toHaveCount(0)
  await expect(dialog.getByPlaceholder('不打折', { exact: true })).toHaveCount(0)
  await dialog.getByRole('combobox', { name: '种类', exact: true }).click()
  await page.getByRole('option', { name: '套餐', exact: true }).click()
  await expect(dialog.getByLabel('折扣率', { exact: true })).toBeVisible()
})

test('顾客详情退储值卡和次卡，金额由规则计算并隐藏已退卡操作', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const item = await api(token, 'create_item', { name: `退卡剪发${suffix}`, price: '30.00', discountable: true, labor_fee_amount: null, labor_fee_percent: null, positions: [], level_prices: [] })
  const cards = []
  for (const kind of ['stored_value', 'count']) {
    const ct = await api(token, 'create_card_type', { name: `退卡${kind}${suffix}`, kind, validity_kind: 'none', items: kind === 'count' ? [{ item_id: item.id, paid_count: 3, gift_count: 2, unit_price: '12.34' }] : [] })
    cards.push(await api(token, 'open_card', { customer_id: customer.id, card_type_id: ct.id, principal: kind === 'count' ? '0' : '100.05', bonus: kind === 'count' ? '0' : '20', sales_staff_ids: [staff.id], payments: kind === 'count' ? cash('37.02') : cash('100.05') }))
  }
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const detail = page.getByTestId('customer-profile')
  for (const [index, card] of cards.entries()) {
    const shown = detail.locator(`[data-card="${card.id}"]`)
    await cardAction(page, shown, '退卡')
    const modal = page.getByRole('dialog', { name: '退卡', exact: true })
    await expect(modal.getByTestId('refund-amount')).toHaveText(`退款金额 ${index === 0 ? '100.05' : '37.02'}`)
    await expect(modal.getByRole('button', { name: '退卡', exact: true })).toBeDisabled()
    await modal.getByRole('radiogroup', { name: '退款方式' }).getByRole('radio', { name: '微信', exact: true }).click()
    await modal.getByRole('button', { name: '退卡', exact: true }).click()
    await expect(modal).not.toBeVisible()
    await expect(shown).toContainText('已退')
    for (const name of ['充值', '调整', '升级', '转余额', '退卡']) await expect(shown.getByRole('button', { name, exact: true })).toHaveCount(0)
    await cardAction(page, shown, '流水')
    await expect(page.getByTestId('card-ledger-entry').first()).toContainText('退卡')
  }
})
