import { expect, test, type Locator } from '@playwright/test'
import { createCustomer, seedCustomerAndStaff } from './fixtures/seed'
import { abortOnce, expectTexts, holdOp, loginOwner, loginRole, pushRoute, releaseStale } from './fixtures/ui'
import { api, customerAction } from './helpers'

function seed() {
  return seedCustomerAndStaff('红包甲', '红包业绩', 'r')
}

function issueGift(token: string, customerId: string, faceValue: string) {
  return api<{ id: string }>(token, 'issue_red_packet', { customer_id: customerId, kind: 'gift', face_value: faceValue, expires_on: '2999-01-01', payments: [] })
}

// 用过、过期、撤回的收在「历史红包」里。
function showSpent(section: Locator) {
  return section.getByRole('button', { name: /^历史红包/ }).click()
}

test('发放卖和送的红包、两名业绩归属人、撤回原因', async ({ page }) => {
  const { customer, staff, second } = await seed()
  await loginOwner(page, `/customers/${customer.id}`)
  const section = page.getByTestId('red-packets')
  await customerAction(page, '发放红包')
  const dialog = page.getByRole('dialog', { name: '发放红包', exact: true })
  await dialog.getByLabel('面额', { exact: true }).fill('200.00')
  await dialog.getByLabel('售价', { exact: true }).fill('150.00')
  await dialog.getByLabel('有效期', { exact: true }).fill('2999-01-01')
  await dialog.getByRole('combobox', { name: '业绩归属人', exact: true }).click()
  await page.getByRole('option', { name: staff.name, exact: true }).click()
  await page.getByRole('option', { name: second.name, exact: true }).click()
  await page.keyboard.press('Escape')
  await dialog.getByRole('button', { name: '发放', exact: true }).click()
  await expect(dialog).not.toBeVisible()
  await expectTexts(section, '¥200.00', '售价 ¥150.00', staff.name, second.name)
  await customerAction(page, '发放红包')
  await dialog.getByRole('radio', { name: '赠送', exact: true }).click()
  await dialog.getByLabel('面额', { exact: true }).fill('30.00')
  await dialog.getByLabel('有效期', { exact: true }).fill('2999-01-01')
  await expect(dialog.getByLabel('售价', { exact: true })).toHaveCount(0)
  await dialog.getByRole('button', { name: '发放', exact: true }).click()
  await expect(dialog).not.toBeVisible()
  await expect(section.locator('[data-red-packet]')).toHaveCount(2)
  const gift = section.locator('[data-red-packet]').filter({ hasText: '¥30.00' })
  await gift.getByRole('button', { name: '撤回', exact: true }).click()
  const revoking = page.getByRole('dialog', { name: '撤回红包', exact: true })
  await expect(revoking.getByRole('button', { name: '撤回', exact: true })).toBeDisabled()
  await revoking.getByLabel('撤回原因', { exact: true }).fill('发错顾客')
  await revoking.getByRole('button', { name: '撤回', exact: true }).click()
  await expect(revoking).not.toBeVisible()
  await showSpent(section)
  await expectTexts(gift, '已撤回', '发错顾客')
})

test('无红包发放和撤回权限隐藏按钮', async ({ page }) => {
  const { token, customer } = await seed()
  await issueGift(token, customer.id, '25.00')
  await loginRole(page, '发型师', `/customers/${customer.id}`)
  const section = page.getByTestId('red-packets')
  await expect(section).toContainText('¥25.00')
  await expect(section.getByRole('button', { name: '撤回', exact: true })).toHaveCount(0)
  await page.getByTestId('customer-profile').getByRole('button', { name: '更多', exact: true }).click()
  await expect(page.getByRole('menuitem').first()).toBeVisible()
  await expect(page.getByRole('menuitem', { name: '发放红包', exact: true })).toHaveCount(0)
})

test('切换顾客丢弃迟到的红包列表并支持切回同一顾客', async ({ page }) => {
  const { token, suffix, customer: a } = await seed()
  const b = await createCustomer(token, `红包乙${suffix}`)
  const packet = await issueGift(token, a.id, '123.45')
  const gate = await holdOp(page, 'list_customer_red_packets', { once: true, match: body => body.customer_id === a.id })
  try {
    await loginOwner(page, `/customers/${a.id}`)
    await gate.ready
    await pushRoute(page, `/customers/${b.id}`)
    const section = page.getByTestId('red-packets')
    await expect(page.getByTestId('customer-profile').getByRole('heading', { name: b.name, exact: true })).toBeVisible()
    await expect(page.getByTestId('customer-memory')).toBeVisible()
    await expect(section).toHaveCount(0)
    await api(token, 'revoke_red_packet', { red_packet_id: packet.id, reason: '切回前撤回' })
    await pushRoute(page, `/customers/${a.id}`)
    await showSpent(section)
    await expect(section).toContainText('切回前撤回')
    await releaseStale(page, 'list_customer_red_packets', gate, body => body.customer_id === a.id)
    await expectTexts(section, '已撤回', '切回前撤回')
  } finally {
    gate.release()
  }
})

test('同一顾客发放刷新丢弃首次迟到的红包列表', async ({ page }) => {
  const { customer } = await seed()
  const gate = await holdOp(page, 'list_customer_red_packets', { once: true, match: body => body.customer_id === customer.id })
  try {
    await loginOwner(page, `/customers/${customer.id}`)
    await gate.ready
    const section = page.getByTestId('red-packets')
    await customerAction(page, '发放红包')
    const dialog = page.getByRole('dialog', { name: '发放红包', exact: true })
    await dialog.getByRole('radio', { name: '赠送', exact: true }).click()
    await dialog.getByLabel('面额', { exact: true }).fill('77.77')
    await dialog.getByLabel('有效期', { exact: true }).fill('2999-01-01')
    await dialog.getByRole('button', { name: '发放', exact: true }).click()
    await expect(dialog).not.toBeVisible()
    await expect(section).toContainText('77.77')
    await releaseStale(page, 'list_customer_red_packets', gate, body => body.customer_id === customer.id)
    await expect(section).toContainText('77.77')
  } finally {
    gate.release()
  }
})

for (const action of ['issue', 'revoke'] as const) {
  test(`红包${action}旧保存响应不关闭后来打开的窗口`, async ({ page }) => {
    const { token, customer } = await seed()
    const a = await issueGift(token, customer.id, '11')
    const b = await issueGift(token, customer.id, '22')
    const op = action === 'issue' ? 'issue_red_packet' : 'revoke_red_packet'
    const gate = await holdOp(page, op)
    try {
      await loginOwner(page, `/customers/${customer.id}`)
      const section = page.getByTestId('red-packets')
      const dialog = page.getByRole('dialog', { name: action === 'issue' ? '发放红包' : '撤回红包', exact: true })
      if (action === 'issue') {
        await customerAction(page, '发放红包')
        await dialog.getByRole('radio', { name: '赠送', exact: true }).click()
        await dialog.getByLabel('面额', { exact: true }).fill('33')
        await dialog.getByLabel('有效期', { exact: true }).fill('2999-01-01')
        await dialog.getByRole('button', { name: '发放', exact: true }).click()
      } else {
        await section.locator(`[data-red-packet="${a.id}"]`).getByRole('button', { name: '撤回', exact: true }).click()
        await dialog.getByLabel('撤回原因', { exact: true }).fill('第一次')
        await dialog.getByRole('button', { name: '撤回', exact: true }).click()
      }
      await gate.ready
      await dialog.getByRole('button', { name: '关闭', exact: true }).click()
      if (action === 'issue') {
        await customerAction(page, '发放红包')
        await dialog.getByLabel('面额', { exact: true }).fill('44')
      } else {
        await section.locator(`[data-red-packet="${b.id}"]`).getByRole('button', { name: '撤回', exact: true }).click()
        await dialog.getByLabel('撤回原因', { exact: true }).fill('第二次')
      }
      await releaseStale(page, op, gate)
      await expect(dialog).toBeVisible()
      await expect(dialog.getByLabel(action === 'issue' ? '面额' : '撤回原因', { exact: true })).toHaveValue(action === 'issue' ? '44' : '第二次')
    } finally {
      gate.release()
    }
  })

  test(`红包${action}保存断网后可重试`, async ({ page }) => {
    const { token, customer } = await seed()
    const packet = await issueGift(token, customer.id, '11')
    const op = action === 'issue' ? 'issue_red_packet' : 'revoke_red_packet'
    await abortOnce(page, op, 'failed')
    await loginOwner(page, `/customers/${customer.id}`)
    const section = page.getByTestId('red-packets')
    const dialog = page.getByRole('dialog', { name: action === 'issue' ? '发放红包' : '撤回红包', exact: true })
    if (action === 'issue') {
      await customerAction(page, '发放红包')
      await dialog.getByRole('radio', { name: '赠送', exact: true }).click()
      await dialog.getByLabel('面额', { exact: true }).fill('33')
      await dialog.getByLabel('有效期', { exact: true }).fill('2999-01-01')
    } else {
      await section.locator(`[data-red-packet="${packet.id}"]`).getByRole('button', { name: '撤回', exact: true }).click()
      await dialog.getByLabel('撤回原因', { exact: true }).fill('发错了')
    }
    const save = dialog.getByRole('button', { name: action === 'issue' ? '发放' : '撤回', exact: true })
    await save.click()
    await expect(save).toBeEnabled()
    await save.click()
    await expect(dialog).not.toBeVisible()
    if (action === 'revoke') await showSpent(section)
    await expect(section).toContainText(action === 'issue' ? '33.00' : '发错了')
  })
}
