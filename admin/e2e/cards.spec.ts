import { expect, test, type Locator, type Page } from '@playwright/test'
import { api, cardAction, cash, customerAction, uniqueSuffix } from './helpers'
import { createCardType, createCustomer, createItem, getBusinessDate, openCard, ownerToken, seedCountCard, seedCustomerAndStaff, seedValueCard } from './fixtures/seed'
import { choose, expectTexts, holdOp, loginOwner, loginRole, pushRoute, releaseStale } from './fixtures/ui'

const seed = () => seedCustomerAndStaff('卡顾客')

async function meStaffId(token: string) {
  return (await api<{ staff: { id: string } }>(token, 'get_me', {})).staff.id
}

function cardEl(scope: Page | Locator, id: string) {
  return scope.locator(`[data-card="${id}"]`)
}

async function openCardPage(page: Page, namePrefix: string, opts: { bonus?: string, cardTypeExtra?: Record<string, unknown>, useMe?: boolean } = {}) {
  const seeded = await seed()
  const staffId = opts.useMe ? await meStaffId(seeded.token) : seeded.staff.id
  const { cardType, card } = await seedValueCard(seeded.token, {
    name: `${namePrefix}${seeded.suffix}`,
    customerId: seeded.customer.id,
    staffId,
    bonus: opts.bonus,
    cardTypeExtra: opts.cardTypeExtra
  })
  await loginOwner(page, `/customers/${seeded.customer.id}`)
  return { ...seeded, cardType, card, shown: cardEl(page, card.id) }
}

async function pickSalesStaff(page: Page, modal: Locator, ...names: string[]) {
  await modal.getByRole('combobox', { name: '业绩归属人', exact: true }).click()
  for (const name of names) await page.getByRole('option', { name, exact: true }).click()
  await page.keyboard.press('Escape')
}

async function submitOpenCard(page: Page, detail: Locator, opts: {
  typeName: string
  principal?: string
  bonus?: string
  staffNames: string[]
  beforeSubmit?: (modal: Locator) => Promise<void>
}) {
  // 右上角的「更多」里一直有开卡，卡列表没读出来时也能开。
  await expect(detail).toBeVisible()
  await customerAction(page, '开卡')
  const opening = page.getByRole('dialog', { name: '开卡', exact: true })
  await choose(page, opening, '卡类型', opts.typeName)
  if (opts.beforeSubmit) await opts.beforeSubmit(opening)
  if (opts.principal !== undefined) await opening.getByLabel('本金', { exact: true }).fill(opts.principal)
  if (opts.bonus !== undefined) await opening.getByLabel('赠送金', { exact: true }).fill(opts.bonus)
  await pickSalesStaff(page, opening, ...opts.staffNames)
  await opening.getByRole('button', { name: '开卡', exact: true }).click()
  await expect(opening).not.toBeVisible()
}

async function submitRecharge(page: Page, scope: Locator, opts: { principal: string, bonus?: string, staff: string, beforeSubmit?: (modal: Locator) => Promise<void> }) {
  await scope.getByRole('button', { name: '充值', exact: true }).click()
  const modal = page.getByRole('dialog', { name: /^充值，/ })
  await modal.getByLabel('本金', { exact: true }).fill(opts.principal)
  if (opts.bonus !== undefined) await modal.getByLabel('赠送金', { exact: true }).fill(opts.bonus)
  if (opts.beforeSubmit) await opts.beforeSubmit(modal)
  await pickSalesStaff(page, modal, opts.staff)
  await modal.getByRole('button', { name: /^收 ¥/ }).click()
  return modal
}

async function submitAdjust(page: Page, shown: Locator, opts: { principal?: string, points?: string, reason: string, beforeSubmit?: (modal: Locator) => Promise<void> }) {
  await cardAction(page, shown, '调整')
  const modal = page.getByRole('dialog', { name: '调整', exact: true })
  if (opts.beforeSubmit) await opts.beforeSubmit(modal)
  if (opts.principal !== undefined) await modal.getByLabel('本金', { exact: true }).fill(opts.principal)
  if (opts.points !== undefined) await modal.getByLabel('积分', { exact: true }).fill(opts.points)
  await modal.getByLabel('原因', { exact: true }).fill(opts.reason)
  await modal.getByRole('button', { name: '保存', exact: true }).click()
  return modal
}

async function submitUpgrade(page: Page, shown: Locator, opts: { target: string, principal: string, bonus?: string, staff: string }) {
  await cardAction(page, shown, '升级')
  const modal = page.getByRole('dialog', { name: '升级', exact: true })
  await choose(page, modal, '目标卡类型', opts.target)
  await modal.getByLabel('本金', { exact: true }).fill(opts.principal)
  if (opts.bonus !== undefined) await modal.getByLabel('赠送金', { exact: true }).fill(opts.bonus)
  await pickSalesStaff(page, modal, opts.staff)
  await modal.getByRole('button', { name: '升级', exact: true }).click()
  return modal
}

async function submitTransfer(page: Page, shown: Locator, opts: { target: string | RegExp, principal: string, bonus?: string, reason: string }) {
  await cardAction(page, shown, '转余额')
  const modal = page.getByRole('dialog', { name: '转余额', exact: true })
  await choose(page, modal, '目标卡', opts.target)
  await modal.getByLabel('本金', { exact: true }).fill(opts.principal)
  if (opts.bonus !== undefined) await modal.getByLabel('赠送金', { exact: true }).fill(opts.bonus)
  await modal.getByLabel('原因', { exact: true }).fill(opts.reason)
  await modal.getByRole('button', { name: '确认转出', exact: true }).click()
  return modal
}

async function submitRefund(page: Page, shown: Locator, method: '现金' | '微信', beforeSubmit?: (modal: Locator) => Promise<void>) {
  await cardAction(page, shown, '退卡')
  const modal = page.getByRole('dialog', { name: '退卡', exact: true })
  if (beforeSubmit) await beforeSubmit(modal)
  await modal.getByRole('radiogroup', { name: '退款方式' }).getByRole('radio', { name: method, exact: true }).click()
  await modal.getByRole('button', { name: '退卡', exact: true }).click()
  return modal
}

async function submitAndCloseWhilePending(page: Page, op: string, submit: () => Promise<Locator>) {
  const held = await holdOp(page, op)
  try {
    const modal = await submit()
    await held.ready
    await page.keyboard.press('Escape')
    await expect(modal).not.toBeVisible()
  } finally {
    held.release()
  }
}

async function withHeldCustomerCards(page: Page, customerId: string, run: (releaseAndWait: () => Promise<void>) => Promise<void>) {
  const held = await holdOp(page, 'list_customer_cards', { once: true, match: body => body.customer_id === customerId })
  try {
    await loginOwner(page, `/customers/${customerId}`)
    await held.ready
    await run(() => releaseStale(page, 'list_customer_cards', held, body => body.customer_id === customerId))
  } finally {
    held.release()
  }
}

async function assertCardHistoryDiscardsStale(page: Page, opts: {
  customerId: string
  cardId: string
  otherCardId: string
  op: string
  action: string
  entryTestId: string
  otherCount: number
  mutateSecond: () => Promise<unknown>
  finalCount: number
  expectedText: string
}) {
  const held = await holdOp(page, opts.op, { once: true, match: body => body.card_id === opts.cardId })
  try {
    await loginOwner(page, `/customers/${opts.customerId}`)
    const shown = cardEl(page, opts.cardId)
    await cardAction(page, shown, opts.action)
    await held.ready
    // 保持同一个卡面板，切到另一张卡再切回，才能验证游标列表的请求代次保护。
    const other = cardEl(page, opts.otherCardId)
    const otherResponse = page.waitForResponse(r => r.url().endsWith(`/api/ops/${opts.op}`) && r.request().postDataJSON().card_id === opts.otherCardId)
    await cardAction(page, other, opts.action)
    await (await otherResponse).finished()
    const entries = page.getByTestId(opts.entryTestId)
    await expect(entries).toHaveCount(opts.otherCount)
    await opts.mutateSecond()
    await cardAction(page, shown, opts.action)
    await expect(entries).toHaveCount(opts.finalCount)
    await expect(entries.first()).toContainText(opts.expectedText)
    await releaseStale(page, opts.op, held, body => body.card_id === opts.cardId)
    await expect(entries).toHaveCount(opts.finalCount)
    await expect(entries.first()).toContainText(opts.expectedText)
  } finally {
    held.release()
  }
}

test('充值成功后即使弹窗已关闭也刷新余额', async ({ page }) => {
  const { staff, shown } = await openCardPage(page, '刷新卡')
  await expect(shown).toContainText('本金 ¥100')
  await submitAndCloseWhilePending(page, 'recharge_card', () => submitRecharge(page, shown, { principal: '10.00', staff: staff.name }))
  await expect(shown).toContainText('本金 ¥110')
})

test('调整成功后即使弹窗已关闭也刷新余额', async ({ page }) => {
  const { shown } = await openCardPage(page, '调整刷新卡')
  await expect(shown).toContainText('本金 ¥100')
  await submitAndCloseWhilePending(page, 'adjust_card', () => submitAdjust(page, shown, { principal: '120.00', reason: '刷新测试' }))
  await expect(shown).toContainText('本金 ¥120')
})

test('升级成功后即使弹窗已关闭也刷新卡类型', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const source = await createCardType(token, { name: `升级源${suffix}` })
  const target = await createCardType(token, { name: `升级目标${suffix}` })
  const card = await openCard(token, { customer_id: customer.id, card_type_id: source.id, sales_staff_ids: [staff.id] })
  await loginOwner(page, `/customers/${customer.id}`)
  const shown = cardEl(page, card.id)
  await expect(shown).toContainText(source.name)
  await submitAndCloseWhilePending(page, 'upgrade_card', () => submitUpgrade(page, shown, { target: target.name, principal: '10.00', staff: staff.name }))
  await expectTexts(shown, target.name, '本金 ¥110')
})

test('转余额成功后即使弹窗已关闭也刷新两张卡', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const { cardType: type, card } = await seedValueCard(token, { name: `转余额卡${suffix}`, customerId: customer.id, staffId: staff.id })
  const second = await openCard(token, { customer_id: customer.id, card_type_id: type.id, principal: '50.00', sales_staff_ids: [staff.id] })
  await loginOwner(page, `/customers/${customer.id}`)
  const shown = cardEl(page, card.id)
  await expect(shown).toContainText('本金 ¥100')
  await submitAndCloseWhilePending(page, 'transfer_card_balance', () => submitTransfer(page, shown, { target: new RegExp(second.id), principal: '10.00', reason: '刷新测试' }))
  await expect(shown).toContainText('本金 ¥90')
})

test('退卡成功后即使弹窗已关闭也刷新卡状态', async ({ page }) => {
  const { shown } = await openCardPage(page, '退卡刷新')
  await expect(shown).toContainText('本金 ¥100')
  await submitAndCloseWhilePending(page, 'refund_card', () => submitRefund(page, shown, '现金', async modal => expect(modal.getByTestId('refund-amount')).toBeVisible()))
  await expect(shown).toContainText('已退')
})

test('卡类型有效期、两名业绩归属人开卡、充值及流水', async ({ page }) => {
  const { suffix, customer, staff, second } = await seed()
  await loginOwner(page, '/settings/card-types')
  await page.getByRole('button', { name: '新建卡类型', exact: true }).click()
  const typeDialog = page.getByRole('dialog', { name: '新建卡类型', exact: true })
  const name = `储值${suffix}`
  await typeDialog.getByLabel('卡类型名称', { exact: true }).fill(name)
  await choose(page, typeDialog, '有效期', '开卡后 N 天')
  await typeDialog.getByLabel('天数', { exact: true }).fill('30')
  await typeDialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(typeDialog).not.toBeVisible()
  await expect(page.locator(`[data-card-type="${name}"]`)).toContainText('开卡后 30 天')
  await page.goto(`/customers/${customer.id}`)
  const detail = page.getByTestId('customer-profile')
  await submitOpenCard(page, detail, { typeName: name, principal: '1234.56', bonus: '0.50', staffNames: [staff.name, second.name] })
  await expectTexts(detail, '本金 ¥1,234.56', '赠送金 ¥0.50')
  const recharge = await submitRecharge(page, detail, {
    principal: '0.50',
    bonus: '10.00',
    staff: staff.name,
    beforeSubmit: async modal => expect(modal.getByTestId('recharge-preview')).toContainText('充 ¥0.50 送 ¥10')
  })
  await expect(recharge).not.toBeVisible()
  await expectTexts(detail, '本金 ¥1,235.06', '赠送金 ¥10.50')
  await cardAction(page, detail, '流水')
  const ledger = page.getByTestId('card-ledger-entry')
  await expect(ledger).toHaveCount(2)
  await expect(ledger.last()).toContainText(staff.name)
  await expect(ledger.last()).toContainText(second.name)
  await expect(ledger.first()).toContainText('1234.56 + 0.50 = 1235.06')
})

test('切换顾客后丢弃迟到的卡列表', async ({ page }) => {
  const { token, suffix, customer: a } = await seed()
  const b = await createCustomer(token, `卡乙${suffix}`)
  const { cardType: ct } = await seedValueCard(token, { name: `甲专有卡${suffix}`, customerId: a.id, staffId: await meStaffId(token), principal: '99.00' })
  await withHeldCustomerCards(page, a.id, async (releaseAndWait) => {
    await pushRoute(page, `/customers/${b.id}`)
    const detail = page.getByTestId('customer-profile')
    await expect(detail.getByRole('heading', { name: b.name, exact: true })).toBeVisible()
    await expect(detail).toContainText('暂无卡')
    await releaseAndWait()
    await expect(detail).toContainText('暂无卡')
    await expect(detail).not.toContainText(ct.name)
  })
})

test('无开卡权限不显示开卡和充值按钮', async ({ page }) => {
  const { token, suffix, customer } = await seed()
  const { cardType: ct } = await seedValueCard(token, { name: `只读卡${suffix}`, customerId: customer.id, staffId: await meStaffId(token), principal: '1.00' })
  await loginRole(page, '发型师', `/customers/${customer.id}`)
  const detail = page.getByTestId('customer-profile')
  await expect(detail).toContainText(ct.name)
  await expect(detail.getByRole('button', { name: '开卡', exact: true })).toHaveCount(0)
  await expect(detail.getByRole('button', { name: '充值', exact: true })).toHaveCount(0)
  await detail.getByRole('button', { name: `${ct.name} 的操作`, exact: true }).click()
  await expect(page.getByRole('menuitem', { name: '流水', exact: true })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: '调整', exact: true })).toHaveCount(0)
})

test('切回同一顾客后丢弃第一次卡列表，保留第二次响应', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const a = await createCustomer(token, `回切卡甲${suffix}`)
  const b = await createCustomer(token, `回切卡乙${suffix}`)
  const staffId = await meStaffId(token)
  const { card } = await seedValueCard(token, { name: `回切卡${suffix}`, customerId: a.id, staffId, principal: '99.00' })
  await withHeldCustomerCards(page, a.id, async (releaseAndWait) => {
    await pushRoute(page, `/customers/${b.id}`)
    const detail = page.getByTestId('customer-profile')
    await expect(detail.getByRole('heading', { name: b.name, exact: true })).toBeVisible()
    await expect(detail).toContainText('暂无卡')
    await api(token, 'recharge_card', { card_id: card.id, principal: '24.56', bonus: '0.50', sales_staff_ids: [staffId], payments: cash('24.56') })
    await pushRoute(page, `/customers/${a.id}`)
    await expect(detail.getByRole('heading', { name: a.name, exact: true })).toBeVisible()
    const shownCard = cardEl(detail, card.id)
    await expectTexts(shownCard, '本金 ¥123.56', '赠送金 ¥0.50')
    await releaseAndWait()
    await expectTexts(shownCard, '本金 ¥123.56', '赠送金 ¥0.50')
    await expect(shownCard).not.toContainText('本金 ¥99')
  })
})

test('同一顾客开卡刷新后丢弃迟到的首次卡列表', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const ct = await createCardType(token, { name: `刷新卡${suffix}` })
  await withHeldCustomerCards(page, customer.id, async (releaseAndWait) => {
    const detail = page.getByTestId('customer-profile')
    await submitOpenCard(page, detail, { typeName: ct.name, principal: '123.45', staffNames: [staff.name] })
    const shown = detail.locator('[data-card]').filter({ hasText: ct.name })
    await expect(shown).toContainText('本金 ¥123.45')
    await releaseAndWait()
    await expect(shown).toContainText('本金 ¥123.45')
    await expect(detail).not.toContainText('暂无卡')
  })
})

test('调整余额、记录原因并清除有效期', async ({ page }) => {
  const { card, shown } = await openCardPage(page, '调整卡', { bonus: '0.50', cardTypeExtra: { validity_kind: 'fixed_date', validity_date: '2030-01-01' }, useMe: true })
  const modal = await submitAdjust(page, shown, {
    principal: '80.00',
    reason: '核对原始收款',
    beforeSubmit: async m => expect(m.getByLabel('本金', { exact: true })).toHaveValue('100.00')
  })
  await expect(modal).not.toBeVisible()
  await cardAction(page, shown, '流水')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText('100.00 + -20.00 = 80.00')
  await expect(page.getByTestId('card-ledger-entry').first()).toContainText('核对原始收款')
  await cardAction(page, shown, '调整记录')
  await expect(page.getByTestId('card-adjustment-entry')).toContainText('核对原始收款')
  let submitted: Record<string, unknown> = {}
  const secondModal = await submitAdjust(page, shown, {
    reason: '原卡不限期',
    beforeSubmit: async (m) => {
      await m.getByRole('switch', { name: '有效期不限', exact: true }).click()
      await page.route('**/api/ops/adjust_card', async (route) => {
        submitted = route.request().postDataJSON()
        await route.continue()
      })
    }
  })
  await expect(secondModal).not.toBeVisible()
  await expect(shown).not.toContainText('有效期至')
  expect(submitted).toEqual({ card_id: card.id, reason: '原卡不限期', expiry: { expires_on: null } })
  await cardAction(page, shown, '调整记录')
  await expect(page.getByTestId('card-adjustment-entry').first()).toContainText('2030-01-01 → 不限')
})

test('调整记录切走再切回同一卡丢弃旧响应', async ({ page }) => {
  const { token, suffix, customer: a } = await seed()
  const staffId = await meStaffId(token)
  const { cardType: ct, card } = await seedValueCard(token, { name: `回切调整${suffix}`, customerId: a.id, staffId })
  const b = await openCard(token, { customer_id: a.id, card_type_id: ct.id, sales_staff_ids: [staffId] })
  await api(token, 'adjust_card', { card_id: card.id, principal: '90.00', reason: '第一次更正' })
  await assertCardHistoryDiscardsStale(page, {
    customerId: a.id, cardId: card.id, otherCardId: b.id, op: 'list_card_adjustments', action: '调整记录',
    entryTestId: 'card-adjustment-entry', otherCount: 0, finalCount: 2, expectedText: '第二次更正',
    mutateSecond: () => api(token, 'adjust_card', { card_id: card.id, principal: '80.00', reason: '第二次更正' })
  })
})

test('次卡和套餐：两个项目、开卡、调整赠送次数及记录', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const projects = []
  for (const name of ['剪发', '烫发']) projects.push(await createItem(token, { name: `${name}${suffix}`, price: '30.00' }))
  await loginOwner(page)
  for (const kind of ['次卡', '套餐']) {
    await page.goto('/settings/card-types')
    await page.getByRole('button', { name: '新建卡类型', exact: true }).click()
    const modal = page.getByRole('dialog', { name: '新建卡类型', exact: true })
    await modal.getByLabel('卡类型名称', { exact: true }).fill(`${kind}${suffix}`)
    await choose(page, modal, '种类', kind)
    for (const project of projects) {
      await modal.getByRole('button', { name: '添加项目', exact: true }).click()
      const row = modal.getByTestId('card-type-item').last()
      await choose(page, row, '项目', project.name)
      await row.getByLabel('购买次数', { exact: true }).fill('10')
      await row.getByLabel('赠送次数', { exact: true }).fill('3')
      await row.getByLabel('单次金额', { exact: true }).fill('12.34')
    }
    await expect(modal).toContainText('次数售价 246.80')
    await modal.getByRole('button', { name: '保存', exact: true }).click()
    await expect(modal).not.toBeVisible()
    await page.goto(`/customers/${customer.id}`)
    const detail = page.getByTestId('customer-profile')
    await submitOpenCard(page, detail, {
      typeName: `${kind}${suffix}`,
      principal: kind === '次卡' ? undefined : '100.00',
      staffNames: [staff.name],
      beforeSubmit: async (opening) => {
        await expect(opening).toContainText('购买 10，赠送 3')
        if (kind === '次卡') await expect(opening.getByLabel('本金', { exact: true })).toHaveCount(0)
      }
    })
    const shown = detail.locator('[data-card]').filter({ hasText: `${kind}${suffix}` })
    await expect(shown.getByTestId('remaining-counts')).toHaveCount(2)
    if (kind === '次卡') await expect(shown.getByRole('button', { name: '充值', exact: true })).toHaveCount(0)
    else await expect(shown.getByRole('button', { name: '充值', exact: true })).toBeVisible()
    let submitted!: ReturnType<Page['waitForRequest']>
    const adjustment = await submitAdjust(page, shown, {
      reason: '核对赠送次数',
      beforeSubmit: async (m) => {
        for (const label of ['本金', '赠送金']) {
          const input = m.getByLabel(label, { exact: true })
          if (kind === '次卡') await expect(input).toHaveCount(0)
          else await expect(input).toBeVisible()
        }
        await m.getByLabel(`${projects[0]!.name}赠送次数`, { exact: true }).fill('1')
        submitted = page.waitForRequest('**/api/ops/adjust_card')
      }
    })
    const body = (await submitted).postDataJSON()
    expect(body).not.toHaveProperty('principal')
    expect(body).not.toHaveProperty('bonus')
    await expect(adjustment).not.toBeVisible()
    await expect(shown.getByTestId('remaining-counts').filter({ hasText: projects[0]!.name })).toContainText('赠送 1')
    await cardAction(page, shown, '次数流水')
    await expect(page.getByTestId('card-count-entry').first()).toContainText('3 + -2 = 1')
    await expect(page.getByTestId('card-count-entry').first()).toContainText('核对赠送次数')
    await cardAction(page, shown, '调整记录')
    await expect(page.getByTestId('card-adjustment-entry')).toContainText(`${projects[0]!.name} 赠送3 → 1`)
    await expect(page.getByTestId('card-adjustment-entry')).toContainText('核对赠送次数')
  }
})

test('次卡历史余额异常：先核对并明确勾选，才能提交清零', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const project = await createItem(token, { name: `剪发${suffix}`, price: '12.34' })
  const { card } = await seedCountCard(token, { name: `旧次卡${suffix}`, customerId: customer.id, staffId: staff.id, itemId: project.id, paidCount: 10, giftCount: 3, unitPrice: '12.34' })
  // 新接口已不能生成异常次卡。只在浏览器模拟旧卡的读写，不修改实际账目。
  await page.route('**/api/ops/list_customer_cards', async (route) => {
    const response = await route.fetch()
    const data = await response.json()
    Object.assign(data.items[0], { principal: '71.50', bonus: '16.00' })
    await route.fulfill({ response, json: data })
  }, { times: 1 })
  await page.route('**/api/ops/adjust_card', route => route.fulfill({ json: {} }))
  await loginOwner(page, `/customers/${customer.id}`)
  const shown = cardEl(page, card.id)
  await expectTexts(shown, '次卡余额异常', '请在「调整」中核对并更正')
  const modal = page.getByRole('dialog', { name: '调整', exact: true })
  const acknowledge = modal.getByRole('checkbox', { name: /已核对/ })
  const save = modal.getByRole('button', { name: '保存', exact: true })
  await shown.getByRole('button', { name: / 的操作$/ }).click()
  await expect(page.getByRole('menuitem', { name: '调整', exact: true })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: '转余额', exact: true })).toHaveCount(0)
  await page.getByRole('menuitem', { name: '调整', exact: true }).click()
  await expectTexts(modal, '本金 ¥71.50', '赠送金 ¥16')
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
  await expect(shown.getByTestId('remaining-counts')).toContainText('购买 10，赠送 3')
})

test('次数流水 A→B→A 丢弃旧响应', async ({ page }) => {
  const { token, suffix, customer: a } = await seed()
  const project = await createItem(token, { name: `次数项目${suffix}`, price: '12.34' })
  const staffId = await meStaffId(token)
  const { cardType: ct, card } = await seedCountCard(token, { name: `回切调整${suffix}`, customerId: a.id, staffId, itemId: project.id, paidCount: 10, giftCount: 3, unitPrice: '12.34' })
  const b = await openCard(token, { customer_id: a.id, card_type_id: ct.id, principal: '0.00', sales_staff_ids: [staffId], payments: cash('123.40') })
  await api(token, 'adjust_card', { card_id: card.id, counts: [{ item_id: project.id, paid: 10, gift: 2 }], reason: '第一次更正' })
  await assertCardHistoryDiscardsStale(page, {
    customerId: a.id, cardId: card.id, otherCardId: b.id, op: 'list_card_counts', action: '次数流水',
    entryTestId: 'card-count-entry', otherCount: 1, finalCount: 3, expectedText: '第二次更正',
    mutateSecond: () => api(token, 'adjust_card', { card_id: card.id, counts: [{ item_id: project.id, paid: 10, gift: 1 }], reason: '第二次更正' })
  })
})

test('升级规则累计充值、自动升级、补差价升级及转余额流水', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const types = []
  for (const name of ['基础', '银卡', '金卡']) types.push(await createCardType(token, { name: `${name}${suffix}` }))
  const card = await openCard(token, { customer_id: customer.id, card_type_id: types[0]!.id, principal: '100.00', bonus: '10.00', sales_staff_ids: [staff.id] })
  const second = await openCard(token, { customer_id: customer.id, card_type_id: types[0]!.id, principal: '50.00', sales_staff_ids: [staff.id] })
  await loginOwner(page, '/settings/card-types')
  await page.getByRole('button', { name: '新建升级规则', exact: true }).click()
  const rule = page.getByRole('dialog', { name: '新建升级规则', exact: true })
  await choose(page, rule, '原卡类型', types[0]!.name)
  await choose(page, rule, '目标卡类型', types[1]!.name)
  await choose(page, rule, '条件', '累计充值本金 ≥')
  await rule.getByLabel('门槛', { exact: true }).fill('150.00')
  await rule.getByRole('button', { name: '保存', exact: true }).click()
  await expect(rule).not.toBeVisible()
  await expect(page.getByTestId('upgrade-rule').filter({ hasText: types[0]!.name })).toContainText('累计充值满 ¥150')
  await page.goto(`/customers/${customer.id}`)
  const shown = cardEl(page, card.id)
  await expect(await submitRecharge(page, shown, { principal: '50.00', staff: staff.name })).not.toBeVisible()
  await expect(page.getByText(`已充值，自动升级为 ${types[1]!.name}`, { exact: true })).toBeVisible()
  await expect(shown).toContainText(types[1]!.name)
  await cardAction(page, shown, '升级记录')
  await expect(page.getByTestId('card-upgrade-entry')).toContainText(`${types[0]!.name} → ${types[1]!.name}`)
  await expect(page.getByTestId('card-upgrade-entry')).toContainText('自动升级')
  await expect(await submitUpgrade(page, shown, { target: types[2]!.name, principal: '20.00', bonus: '2.00', staff: staff.name })).not.toBeVisible()
  await expectTexts(shown, types[2]!.name, '本金 ¥170')
  await cardAction(page, shown, '升级记录')
  await expect(page.getByTestId('card-upgrade-entry')).toHaveCount(2)
  await cardAction(page, shown, '流水')
  const ledgerFirst = page.getByTestId('card-ledger-entry').first()
  await expectTexts(ledgerFirst, '升级', '150.00 + 20.00 = 170.00', staff.name)
  await expect(await submitTransfer(page, shown, { target: `${types[0]!.name}，${second.id}`, principal: '10.00', bonus: '1.00', reason: '同顾客余额归集' })).not.toBeVisible()
  await expect(shown).toContainText('本金 ¥160')
  await cardAction(page, shown, '流水')
  await expectTexts(ledgerFirst, '转出', '同顾客余额归集')
  const destination = cardEl(page, second.id)
  await expectTexts(destination, '本金 ¥60', '赠送金 ¥1')
  await cardAction(page, destination, '流水')
  await expectTexts(ledgerFirst, '转入', '同顾客余额归集', `（${card.id.slice(-6)}）`)
})

test('升级记录 A→B→A 丢弃旧响应', async ({ page }) => {
  const { token, suffix, customer: a } = await seed()
  const types = []
  for (const name of ['基础', '银卡', '金卡']) types.push(await createCardType(token, { name: `${name}${suffix}` }))
  const staffId = await meStaffId(token)
  const card = await openCard(token, { customer_id: a.id, card_type_id: types[0]!.id, sales_staff_ids: [staffId] })
  const b = await openCard(token, { customer_id: a.id, card_type_id: types[0]!.id, sales_staff_ids: [staffId] })
  await api(token, 'upgrade_card', { card_id: card.id, to_type_id: types[1]!.id, principal: '0.00', bonus: '0.00', payments: [] })
  await assertCardHistoryDiscardsStale(page, {
    customerId: a.id, cardId: card.id, otherCardId: b.id, op: 'list_card_upgrades', action: '升级记录',
    entryTestId: 'card-upgrade-entry', otherCount: 0, finalCount: 2, expectedText: types[2]!.name,
    mutateSecond: () => api(token, 'upgrade_card', { card_id: card.id, to_type_id: types[2]!.id, principal: '0.00', bonus: '0.00', payments: [] })
  })
})

test('积分流水 A→B→A 丢弃旧响应', async ({ page }) => {
  const { token, suffix, customer: a } = await seed()
  const staffId = await meStaffId(token)
  const { cardType: ct, card } = await seedValueCard(token, { name: `回切调整${suffix}`, customerId: a.id, staffId, principal: '0.00', payments: [] })
  const b = await openCard(token, { customer_id: a.id, card_type_id: ct.id, principal: '0.00', sales_staff_ids: [staffId], payments: [] })
  await api(token, 'adjust_card', { card_id: card.id, points: 90, reason: '第一次更正' })
  await assertCardHistoryDiscardsStale(page, {
    customerId: a.id, cardId: card.id, otherCardId: b.id, op: 'list_card_points', action: '积分流水',
    entryTestId: 'card-points-entry', otherCount: 0, finalCount: 2, expectedText: '第二次更正',
    mutateSecond: () => api(token, 'adjust_card', { card_id: card.id, points: 80, reason: '第二次更正' })
  })
})

test('充值积分、积分流水和调整积分', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const businessDate = await getBusinessDate(token)
  await api(token, 'change_setting', { key: 'points_per_recharge_yuan', value: 10, effective_from: businessDate })
  try {
    const { card } = await seedValueCard(token, { name: `积分卡${suffix}`, customerId: customer.id, staffId: staff.id, bonus: '999.00' })
    await loginOwner(page, `/customers/${customer.id}`)
    const shown = cardEl(page, card.id)
    await expect(shown).toContainText('积分 10')
    await expect(await submitRecharge(page, shown, { principal: '25.99', bonus: '100.00', staff: staff.name })).not.toBeVisible()
    await expect(shown).toContainText('积分 12')
    await cardAction(page, shown, '积分流水')
    const points = page.getByTestId('card-points-entry')
    await expect(points).toHaveCount(2)
    await expect(points.first()).toContainText('10 + 2 = 12')
    await expect(await submitAdjust(page, shown, { points: '5', reason: '核对积分' })).not.toBeVisible()
    await cardAction(page, shown, '积分流水')
    await expect(points).toHaveCount(3)
    await expect(points.first()).toContainText('12 + -7 = 5')
    await expect(points.first()).toContainText('核对积分')
  } finally {
    await api(token, 'change_setting', { key: 'points_per_recharge_yuan', value: null, effective_from: businessDate })
  }
})

test('卡类型折扣率创建、清空及次卡隐藏', async ({ page }) => {
  const { suffix } = await seed()
  await loginOwner(page, '/settings/card-types')
  await page.getByRole('button', { name: '新建卡类型', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '新建卡类型', exact: true, includeHidden: true })
  // 名字里带了几折的，折扣也照写；没有折扣的写明「无折扣」。
  const name = `8.8折卡${suffix}`
  await dialog.getByLabel('卡类型名称', { exact: true }).fill(name)
  await dialog.getByLabel('折扣率', { exact: true }).fill('8.8')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(dialog).not.toBeVisible()
  const row = page.locator(`[data-card-type="${name}"]`)
  const discount = row.locator('td').filter({ hasText: /^(8\.8 折|无折扣)$/ })
  await expect(discount).toHaveText('8.8 折')
  await row.getByRole('button', { name, exact: true }).click()
  const editing = page.getByRole('dialog', { name: '编辑卡类型', exact: true })
  await expect(editing.getByLabel('折扣率', { exact: true })).toHaveValue('8.8')
  await editing.getByLabel('折扣率', { exact: true }).fill('')
  await editing.getByRole('button', { name: '保存', exact: true }).click()
  await expect(editing).not.toBeVisible()
  await expect(discount).toHaveText('无折扣')
  await page.getByRole('button', { name: '新建卡类型', exact: true }).click()
  await choose(page, dialog, '种类', '次卡')
  await expect(dialog.getByText('折扣率', { exact: true })).toHaveCount(0)
  await expect(dialog.getByPlaceholder('无折扣', { exact: true })).toHaveCount(0)
  await choose(page, dialog, '种类', '套餐')
  await expect(dialog.getByLabel('折扣率', { exact: true })).toBeVisible()
})

test('顾客详情退储值卡和次卡，金额由规则计算并隐藏已退卡操作', async ({ page }) => {
  const { token, suffix, customer, staff } = await seed()
  const item = await createItem(token, { name: `退卡剪发${suffix}`, price: '30.00' })
  const cards = [
    (await seedValueCard(token, { name: `退卡stored_value${suffix}`, customerId: customer.id, staffId: staff.id, principal: '100.05', bonus: '20' })).card,
    (await seedCountCard(token, { name: `退卡count${suffix}`, customerId: customer.id, staffId: staff.id, itemId: item.id, paidCount: 3, giftCount: 2, unitPrice: '12.34' })).card
  ]
  await loginOwner(page, `/customers/${customer.id}`)
  const detail = page.getByTestId('customer-profile')
  for (const [index, card] of cards.entries()) {
    const shown = cardEl(detail, card.id)
    const modal = await submitRefund(page, shown, '微信', async (m) => {
      await expect(m.getByTestId('refund-amount')).toHaveText(`退款金额 ${index === 0 ? '100.05' : '37.02'}`)
      await expect(m.getByRole('button', { name: '退卡', exact: true })).toBeDisabled()
    })
    await expect(modal).not.toBeVisible()
    await expect(shown).toContainText('已退')
    for (const name of ['充值', '调整', '升级', '转余额', '退卡']) await expect(shown.getByRole('button', { name, exact: true })).toHaveCount(0)
    await cardAction(page, shown, '流水')
    await expect(page.getByTestId('card-ledger-entry').first()).toContainText('退卡')
  }
})
