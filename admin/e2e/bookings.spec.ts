import { expect, test, type Locator, type Page } from '@playwright/test'
import { api, cash, hire, navLabels, showDay, shownDay, uniquePhone, uniqueSuffix } from './helpers'
import { checkoutOrder, createCustomer, createItem, createPosition, openOrder, ownerToken } from './fixtures/seed'
import { addDays, choose, expectTexts, holdOp, loginAs, loginOwner, loginRole, pressComposingEnter, recordOp } from './fixtures/ui'
import { env } from './env'

interface Hours { open: string, close: string }

function clockMinutes(value: string) {
  const [hour, minute] = value.split(':').map(Number)
  return (hour ?? 0) * 60 + (minute ?? 0)
}

function clockText(total: number) {
  const hour = Math.floor(total / 60) % 24
  const minute = total % 60
  return `${String(hour).padStart(2, '0')}:${String(minute).padStart(2, '0')}`
}

function clockAt(hours: Hours, offset: number) {
  const open = clockMinutes(hours.open)
  const close = clockMinutes(hours.close)
  return clockText(open + Math.max(0, Math.min(offset, close - open - 15)))
}

function isoAt(day: string, hours: Hours, offset: number) {
  return `${day}T${clockAt(hours, offset)}:00+08:00`
}

async function settings(token: string, date?: string) {
  const data = await api<{ business_date: string, settings: { key: string, value: unknown }[] }>(token, 'get_settings', date ? { date } : {})
  const setting = data.settings.find(item => item.key === 'business_hours')
  return { businessDate: data.business_date, hours: setting?.value as Hours }
}

function createBookableItem(token: string, name: string, positions: { position_id: string, required: boolean }[] = []) {
  return createItem(token, { name, kind: 'service', price: '100.00', duration_minutes: 60, bookable: true, positions, member_prices: [] })
}

async function seed() {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const staff = await hire('发型师')
  const item = await createBookableItem(token, `预约项目${suffix}`)
  const phone = uniquePhone()
  const customer = { ...await createCustomer(token, `预约顾客${suffix}`, { phone }), phone }
  return { token, staff, item, customer, suffix }
}

async function seedTomorrow() {
  const seeded = await seed()
  const { businessDate: today } = await settings(seeded.token)
  const tomorrow = addDays(today, 1)
  const { hours } = await settings(seeded.token, tomorrow)
  return { ...seeded, today, tomorrow, hours }
}

function apiBook(token: string, staffID: string, customerID: string, day: string, start: string, end: string) {
  return api<{ id: string }>(token, 'create_appointment', {
    customer_id: customerID,
    staff_id: staffID,
    starts_at: `${day}T${start}:00+08:00`,
    ends_at: `${day}T${end}:00+08:00`
  })
}

async function seedTomorrowBooked(startOffset = 60, endOffset = 120) {
  const seeded = await seedTomorrow()
  const [start, end] = [clockAt(seeded.hours, startOffset), clockAt(seeded.hours, endOffset)]
  const existing = await apiBook(seeded.token, seeded.staff.id, seeded.customer.id, seeded.tomorrow, start, end)
  return { ...seeded, start, end, existing }
}

function waitListAppointments(page: Page, day: string) {
  return page.waitForResponse(r => r.url().endsWith('/api/ops/list_appointments') && (r.request().postDataJSON() as { from?: string }).from === day)
}

async function fillDay(page: Page, day: string) {
  const appointments = waitListAppointments(page, day)
  const daySettings = page.waitForResponse(r => r.url().endsWith('/api/ops/get_settings') && (r.request().postDataJSON() as { date?: string }).date === day)
  await showDay(page, day)
  await Promise.all([appointments, daySettings])
}

async function openBookingsDay(page: Page, day: string, expectedToday?: string) {
  await loginOwner(page, '/bookings')
  if (expectedToday) await expect(shownDay(page)).toHaveAttribute('data-day', expectedToday)
  await fillDay(page, day)
}

async function openSlot(page: Page, staffID: string, time: string) {
  await page.locator(`[data-slot-staff="${staffID}"][data-slot-time="${time}"]`).click()
}

function entry(page: Page, staffID: string, text: string) {
  return page.locator(`[data-staff-column="${staffID}"] [data-entry]`).filter({ hasText: text }).first()
}

async function openEntry(page: Page, staffID: string, text: string) {
  await entry(page, staffID, text).click()
  const dialog = page.getByRole('dialog', { name: '预约详情', exact: true })
  await expect(dialog.locator('[data-appointment-detail]')).toBeVisible()
  return dialog
}

async function dismissDialog(page: Page, dialog: Locator) {
  await page.keyboard.press('Escape')
  await expect(dialog).not.toBeVisible()
}

async function submitNewCustomerBooking(booking: Locator, name: string) {
  await booking.getByRole('button', { name: '新顾客', exact: true }).click()
  await booking.getByLabel('姓名', { exact: true }).fill(name)
  await booking.getByLabel('手机号', { exact: true }).fill(uniquePhone())
  await booking.getByRole('button', { name: '新建预约', exact: true }).click()
}

async function assertCancelledHiddenUntilToggled(page: Page, detail: Locator, staffID: string, text: string) {
  await dismissDialog(page, detail)
  await expect(entry(page, staffID, text)).toHaveCount(0)
  await page.getByRole('switch', { name: '显示已取消' }).click()
  await expect(entry(page, staffID, text)).toHaveAttribute('data-entry-status', 'cancelled')
}

async function withHeldOp(
  page: Page,
  op: string,
  match: ((body: Record<string, unknown>) => boolean) | undefined,
  run: (ready: Promise<void>, releaseAndWait: () => Promise<void>) => Promise<void>
) {
  const held = await holdOp(page, op, { once: true, match })
  try {
    await run(held.ready, async () => {
      const late = page.waitForResponse((r) => {
        if (!r.url().endsWith(`/api/ops/${op}`)) return false
        return match ? match((r.request().postDataJSON() ?? {}) as Record<string, unknown>) : true
      })
      held.release()
      await (await late).finished()
      // eslint-disable-next-line no-restricted-syntax -- 旧响应被丢弃时没有可观察的 DOM 变化；等响应回调执行后再断言未被旧数据覆盖。
      await page.waitForTimeout(500)
    })
  } finally {
    held.release()
  }
}

function mockAppointment(day: string, hours: Hours, opts: {
  id: string
  staff: { id: string, name: string }
  customer?: { id: string, name: string } | null
  customerName?: string
  start?: number
  duration?: number
  items?: { id: string, name: string }[]
  extra?: Record<string, unknown>
}) {
  const staff = { id: opts.staff.id, name: opts.staff.name }
  const start = opts.start ?? 60
  const customer = opts.customer === null
    ? null
    : { id: opts.customer?.id ?? `c-${opts.id}`, name: opts.customer?.name ?? opts.customerName ?? `顾客${opts.id}`, phone: null, phone_masked: true }
  return {
    id: opts.id,
    kind: 'appointment',
    status: 'confirmed',
    customer,
    staff,
    items: (opts.items ?? []).map((item, index) => ({ item_id: item.id, name: item.name, duration_minutes: 60, position: index + 1 })),
    starts_at: isoAt(day, hours, start),
    ends_at: isoAt(day, hours, start + (opts.duration ?? 60)),
    order_id: null,
    note: null,
    events: [],
    created_at: isoAt(day, hours, 0),
    created_by: { id: staff.id, kind: 'staff', name: staff.name },
    ...opts.extra
  }
}

function mockWalkIn(day: string, hours: Hours, opts: { staff: { id: string, name: string }, start: number, end: number, customerName?: string }) {
  return {
    order_id: 'order-1',
    staff: { id: opts.staff.id, name: opts.staff.name },
    starts_at: isoAt(day, hours, opts.start),
    ends_at: isoAt(day, hours, opts.end),
    customer: opts.customerName ? { id: 'c-walk', name: opts.customerName, phone: null, phone_masked: true } : null,
    conflicts: []
  }
}

function mockListAppointments(page: Page, entries: object[], walkIns: object[] = []) {
  return page.route('**/api/ops/list_appointments', route => route.fulfill({ json: { entries, walk_ins: walkIns } }))
}

async function selfBookable(token: string, staffID: string) {
  const list = await api<{ staff: { id: string, name: string, number: string }[] }>(token, 'list_staff', {})
  const row = list.staff.find(person => person.id === staffID)
  if (!row) throw new Error(`staff ${staffID} missing`)
  await api(token, 'update_staff', { staff_id: staffID, name: row.name, number: row.number, self_bookable: true })
}

async function customerLogin(storeID: string, openid: string, phone: string): Promise<string> {
  const response = await fetch(`${env.baseURL}/api/customer/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ store_id: storeID, code: `fake-openid:${openid}`, phone_code: `fake-phone:${phone}` })
  })
  if (!response.ok) throw new Error(`customer login: ${response.status} ${await response.text()}`)
  return (await response.json()).token as string
}

test('代约搜项目：摆在前面的常用项目也搜得到，已选的一直看得见', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  // 多过前排的 6 个，才有搜索框。
  const names = Array.from({ length: 7 }, (_, i) => `搜索项目${i}号${suffix}`)
  await Promise.all(names.map(name => createBookableItem(token, name)))
  const { staff, today, tomorrow, hours } = await seedTomorrow()
  await openBookingsDay(page, tomorrow, today)
  await openSlot(page, staff.id, clockAt(hours, 60))
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  const search = booking.getByLabel('搜索项目', { exact: true })
  const missing = booking.getByText('未找到项目')

  const common = (await booking.getByRole('checkbox').first().getByTestId('item-option-name').innerText()).trim()
  await search.fill(common)
  await expect(booking.getByRole('checkbox', { name: common })).toBeVisible()
  await expect(missing).toBeHidden()
  await booking.getByRole('checkbox', { name: common }).click()

  // 换个词搜、再选一个：两个都还勾着，也不写「没有」。
  const other = names.find(name => name !== common)!
  await search.fill(other)
  await booking.getByRole('checkbox', { name: other }).click()
  await expect(booking.getByRole('checkbox', { name: other })).toBeChecked()
  await expect(booking.getByRole('checkbox', { name: common })).toBeChecked()
  await expect(missing).toBeHidden()

  await search.fill(`查无此项${suffix}`)
  await expect(missing).toBeVisible()
  await expect(booking.getByRole('checkbox', { checked: true })).toHaveCount(2)
})

test('代约、改约、完成后显示全部状态变化', async ({ page }) => {
  const { staff, item, customer, today, tomorrow, hours } = await seedTomorrow()
  const [start, end, moved] = [clockAt(hours, 60), clockAt(hours, 120), clockAt(hours, 180)]
  await openBookingsDay(page, tomorrow, today)

  await openSlot(page, staff.id, start)
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  await expect(booking.getByRole('combobox', { name: '发型师', exact: true })).toContainText(staff.name)
  await expect(booking.getByLabel('开始时间', { exact: true })).toHaveValue(start)
  // 项目和顾客一样都没填时不能提交，按钮旁写明缺什么。
  await expect(booking.getByRole('button', { name: '新建预约', exact: true })).toBeDisabled()
  await expect(booking).toContainText('请选择项目或顾客')
  // 新建的项目不在常用的几个里，要先搜出来；项目少到全摆出来时没有搜索框。
  const itemSearch = booking.getByLabel('搜索项目', { exact: true })
  if (await itemSearch.isVisible()) await itemSearch.fill(item.name)
  await booking.getByRole('checkbox', { name: item.name }).click()
  await expect(booking.getByRole('checkbox', { name: item.name })).toBeChecked()
  // 选填的结束时间打错了不能悄悄当成没填：不用等离开框就标红报错，点保存也不发请求。
  const endInput = booking.getByLabel('结束时间', { exact: true })
  await endInput.fill('25:00')
  await expect(booking.getByText('时间格式须为 14:30')).toBeVisible()
  await expect(endInput).toHaveAttribute('aria-invalid', 'true')
  // 从这里一直数到下面保存成功：挡住时一次都不发，改对之后只发一次。
  let creates = 0
  page.on('request', (request) => {
    if (request.url().endsWith('/api/ops/create_appointment')) creates++
  })
  await booking.getByRole('button', { name: '新建预约', exact: true }).click()
  await expect(booking).toBeVisible()
  await expect(endInput).toHaveValue('25:00')
  await endInput.fill(end)
  await expect(booking.getByText('时间格式须为 14:30')).toBeHidden()
  await booking.getByLabel('搜索顾客').fill(customer.name)
  await booking.locator('[data-customer-results]').getByRole('button', { name: new RegExp(customer.name) }).click()
  const reload = waitListAppointments(page, tomorrow)
  await booking.getByRole('button', { name: '新建预约', exact: true }).click()
  await expect(booking).not.toBeVisible()
  await reload
  expect(creates).toBe(1)

  const confirmedEntry = entry(page, staff.id, customer.name)
  await expect(confirmedEntry).toHaveAttribute('data-entry-status', 'confirmed')
  await expect(confirmedEntry).toContainText(item.name)
  await expect(page.locator(`[data-staff-column="${staff.id}"]`).getByTestId('booking-column-head')).toHaveText(new RegExp(`${staff.name}$`))
  const detail = await openEntry(page, staff.id, customer.name)
  await expect(detail.locator('[data-event-kind="create"]')).toHaveCount(1)

  await detail.getByRole('button', { name: '改约', exact: true }).click()
  const reschedule = page.getByRole('dialog', { name: '改约预约', exact: true })
  await reschedule.getByLabel('开始时间', { exact: true }).fill(moved)
  await reschedule.getByRole('button', { name: '改约', exact: true }).click()
  await expect(reschedule).not.toBeVisible()
  await expect(detail.locator('[data-event-kind="reschedule"]')).toHaveCount(1)
  await expect(detail).toContainText(`${moved}`)

  await detail.getByRole('button', { name: '完成', exact: true }).click()
  const complete = page.getByRole('dialog', { name: '完成预约', exact: true })
  await complete.getByRole('button', { name: '完成预约', exact: true }).click()
  await expect(complete).not.toBeVisible()
  await expect(detail.locator('[data-appointment-detail]')).toHaveAttribute('data-detail-status', 'completed')
  await expect(detail.locator('[data-event-kind="create"]')).toHaveCount(1)
  await expect(detail.locator('[data-event-kind="reschedule"]')).toHaveCount(1)
  await expect(detail.locator('[data-event-kind="complete"]')).toHaveCount(1)

  await dismissDialog(page, detail)
  await expect(entry(page, staff.id, customer.name)).toHaveAttribute('data-entry-status', 'completed')
})

test('完成预约时列出这位顾客当天已结的单，只有一张时先选上，完成后关联', async ({ page }) => {
  const { token, staff, item, customer, today, tomorrow } = await seedTomorrowBooked()
  const order = await openOrder(token, { customerId: customer.id, items: [{ item_id: item.id, staff: [] }] })
  await checkoutOrder(token, order.id, cash(order.net))

  // 预约不能约过去的时段，单又只能结在今天：约在明天，读单时先核对问的是预约那天，再换成今天去读真单。
  const asked: unknown[] = []
  await page.route('**/api/ops/list_orders', async (route) => {
    const body = route.request().postDataJSON() as { business_date?: string }
    asked.push(body)
    await route.continue({ postData: JSON.stringify({ ...body, business_date: today }) })
  })
  await openBookingsDay(page, tomorrow)
  const detail = await openEntry(page, staff.id, customer.name)
  await detail.getByRole('button', { name: '完成', exact: true }).click()
  const complete = page.getByRole('dialog', { name: '完成预约', exact: true })
  const choice = complete.getByTestId('complete-orders').getByRole('button')
  await expect(choice).toHaveCount(1)
  await expect(choice).toContainText(item.name)
  await expect(choice).toHaveAttribute('aria-pressed', 'true')
  expect(asked).toContainEqual({ customer_id: customer.id, business_date: tomorrow, status: 'paid' })
  const saved = page.waitForRequest(r => r.url().endsWith('/api/ops/complete_appointment'))
  await complete.getByRole('button', { name: '完成预约', exact: true }).click()
  expect((await saved).postDataJSON()).toMatchObject({ order_id: order.id })
  await expect(complete).not.toBeVisible()
  // 关联的单已经结了，收银单一行写已结账（设计审查 P1-9 起按单现在的状态写）。
  await expect(detail.locator('dd').filter({ hasText: '已结账' })).toBeVisible()
})

test('新建预约在窗口里改日期：约到那天并翻过去，早于今天的不能提交', async ({ page }) => {
  const { staff, suffix, today, tomorrow, hours } = await seedTomorrow()
  const later = addDays(tomorrow, 1)
  await openBookingsDay(page, tomorrow, today)
  await openSlot(page, staff.id, clockAt(hours, 60))
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  const date = booking.getByLabel('预约日期', { exact: true })
  await expect(date).toHaveValue(tomorrow)
  const name = `改日期顾客${suffix}`
  await booking.getByRole('button', { name: '新顾客', exact: true }).click()
  await booking.getByLabel('姓名', { exact: true }).fill(name)
  const submit = booking.getByRole('button', { name: '新建预约', exact: true })
  await expect(submit).toBeEnabled()
  await date.fill(addDays(today, -1))
  await expect(booking.getByText('日期不能早于今天').first()).toBeVisible()
  await expect(submit).toBeDisabled()
  await date.fill('')
  await expect(booking.getByText('请选择日期')).toBeVisible()
  await expect(submit).toBeDisabled()

  await date.fill(later)
  const sent = page.waitForRequest(r => r.url().endsWith('/api/ops/create_appointment'))
  await submit.click()
  expect(new Date((await sent).postDataJSON().starts_at).getTime()).toBe(Date.parse(isoAt(later, hours, 60)))
  await expect(booking).not.toBeVisible()
  await expect(shownDay(page)).toHaveAttribute('data-day', later)
  await expect(entry(page, staff.id, name)).toBeVisible()
})

test('新建预约认出老顾客：照上次到店填项目和发型师，更换顾客就撤回，自己选过的不动', async ({ page }) => {
  const { token, staff, item, customer, suffix, today, tomorrow } = await seedTomorrow()
  const position = await createPosition(token, `上次岗位${suffix}`)
  const usual = await createBookableItem(token, `上次项目${suffix}`, [{ position_id: position.id, required: true }])
  const order = await openOrder(token, { customerId: customer.id, itemId: usual.id, staffId: staff.id })
  await checkoutOrder(token, order.id, cash('100.00'))
  await openBookingsDay(page, tomorrow, today)
  await page.getByRole('button', { name: '新建预约', exact: true }).click()
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  const items = booking.getByTestId('booking-items')
  const pick = async () => {
    await booking.getByPlaceholder(/姓名|手机/).first().fill(customer.phone)
    await booking.getByText(customer.name).first().click()
  }
  await pick()
  await expect(items).toContainText('按上次到店')
  await expect(items.getByRole('checkbox', { name: new RegExp(usual.name) })).toBeChecked()
  await expect(booking.getByRole('combobox', { name: '发型师' })).toContainText(staff.name)

  await booking.getByRole('button', { name: '更换', exact: true }).click()
  await expect(items).not.toContainText('按上次到店')
  await expect(items.getByRole('checkbox', { checked: true })).toHaveCount(0)

  // 先选了别的项目再认人：不替换。
  await booking.getByLabel('搜索项目', { exact: true }).fill(item.name)
  await items.getByRole('checkbox', { name: new RegExp(item.name) }).click()
  const history = page.waitForResponse(r => r.url().endsWith('/api/ops/list_service_history'))
  await pick()
  await history
  await expect(items.getByRole('checkbox', { checked: true })).toHaveCount(1)
  await expect(items).not.toContainText('按上次到店')
})

test('排班表：过敏的顾客在姓名前写明，没读到时写加载失败', async ({ page }) => {
  const { token, staff, customer, today, tomorrow } = await seedTomorrowBooked()
  await api(token, 'add_safety_label', { customer_id: customer.id, kind: 'allergy', source: 'customer_said', observed_on: today, note: '染膏过敏' })
  await page.route('**/api/ops/get_customers', route => route.abort())
  await openBookingsDay(page, tomorrow, today)
  const failed = page.getByTestId('allergy-error')
  await expect(failed).toContainText('过敏提醒未显示')
  await page.unroute('**/api/ops/get_customers')
  await failed.getByRole('button', { name: '重试', exact: true }).click()
  await expect(entry(page, staff.id, customer.name).getByTestId('block-allergy')).toHaveText('过敏')
  await expect(failed).toHaveCount(0)
})

test('时段冲突时显示后端提示', async ({ page }) => {
  const { staff, suffix, today, tomorrow, hours, existing } = await seedTomorrowBooked()
  await openBookingsDay(page, tomorrow, today)

  await openSlot(page, staff.id, clockAt(hours, 30))
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  await booking.getByLabel('结束时间', { exact: true }).fill(clockAt(hours, 90))
  await submitNewCustomerBooking(booking, `冲突顾客${suffix}`)

  await expect(page.getByText(`该时段已有预约或占位：${existing.id}`, { exact: true })).toBeVisible()
  await expect(booking).toBeVisible()
})

test('取消原因选其他必须填写说明，取消后保留记录并隐藏操作', async ({ page }) => {
  const { staff, customer, suffix, today, tomorrow } = await seedTomorrowBooked()
  const note = `顾客临时有事${suffix}`
  await openBookingsDay(page, tomorrow, today)

  const detail = await openEntry(page, staff.id, customer.name)
  // 「关闭」只关详情，不动预约；取消要点写全的「取消预约」。
  await detail.getByRole('button', { name: '关闭', exact: true }).click()
  await expect(detail).toHaveCount(0)
  await openEntry(page, staff.id, customer.name)
  await detail.getByRole('button', { name: '取消预约', exact: true }).click()
  const cancel = page.getByRole('dialog', { name: '取消预约', exact: true })
  await choose(page, cancel, '取消原因', '其他')
  const confirm = cancel.getByRole('button', { name: '取消预约', exact: true })
  await expect(confirm).toBeDisabled()
  await cancel.getByLabel('说明', { exact: true }).fill(note)
  await expect(confirm).toBeEnabled()
  await confirm.click()
  await expect(cancel).not.toBeVisible()
  await expect(detail.locator('[data-appointment-detail]')).toHaveAttribute('data-detail-status', 'cancelled')
  await expect(detail.locator('[data-event-kind="cancel"]')).toContainText('其他')
  await expect(detail.locator('[data-event-kind="cancel"]')).toContainText(note)
  await expect(detail.getByRole('button', { name: '完成', exact: true })).toHaveCount(0)
  await expect(detail.getByRole('button', { name: '改约', exact: true })).toHaveCount(0)

  await assertCancelledHiddenUntilToggled(page, detail, staff.id, customer.name)
})

test('私约占位可以新增和取消', async ({ page }) => {
  const { staff, suffix, today, tomorrow, hours } = await seedTomorrow()
  const [start, end] = [clockAt(hours, 180), clockAt(hours, 240)]
  await openBookingsDay(page, tomorrow, today)

  await page.getByRole('button', { name: '新建占位', exact: true }).click()
  const block = page.getByRole('dialog', { name: '占位', exact: true })
  await choose(page, block, '员工', staff.name)
  await block.getByLabel('开始时间', { exact: true }).fill(start)
  await block.getByLabel('结束时间', { exact: true }).fill(end)
  await block.getByLabel('备注', { exact: true }).fill(`私事${suffix}`)
  const reload = waitListAppointments(page, tomorrow)
  await block.getByRole('button', { name: '占位', exact: true }).click()
  await expect(block).not.toBeVisible()
  await reload

  const detail = await openEntry(page, staff.id, '占位')
  await expect(detail.locator('[data-appointment-detail]')).toHaveAttribute('data-detail-status', 'confirmed')
  await detail.getByRole('button', { name: '取消占位', exact: true }).click()
  await expect(detail.locator('[data-appointment-detail]')).toHaveAttribute('data-detail-status', 'cancelled')
  await expect(detail.locator('[data-event-kind="create"]')).toHaveCount(1)
  await expect(detail.locator('[data-event-kind="cancel"]')).toHaveCount(1)

  await assertCancelledHiddenUntilToggled(page, detail, staff.id, '占位')
})

test('已停用员工的列不能新增预约', async ({ page }) => {
  const { token, staff, customer, today, tomorrow } = await seedTomorrowBooked()
  await api(token, 'deactivate_staff', { staff_id: staff.id })
  await openBookingsDay(page, tomorrow, today)

  const column = page.locator(`[data-staff-column="${staff.id}"]`)
  await expect(column).toContainText(`${staff.name}离职`)
  await expect(column.locator('[data-slot-staff]')).toHaveCount(0)
  await expect(entry(page, staff.id, customer.name)).toBeVisible()
})

test('重新打开代约窗口丢弃上一次顾客搜索的迟到结果', async ({ page }) => {
  const { staff, customer, today, tomorrow, hours } = await seedTomorrow()
  const start = clockAt(hours, 60)
  await openBookingsDay(page, tomorrow, today)

  await openSlot(page, staff.id, start)
  const first = page.getByRole('dialog', { name: '新建预约', exact: true })
  await withHeldOp(page, 'search_customers', undefined, async (ready, releaseAndWait) => {
    await first.getByLabel('搜索顾客').fill(customer.name)
    await ready
    await dismissDialog(page, first)

    await openSlot(page, staff.id, start)
    const second = page.getByRole('dialog', { name: '新建预约', exact: true })
    await expect(second).toBeVisible()
    await releaseAndWait()
    await expect(second.locator('[data-customer-results]')).toHaveCount(0)
  })
})

test('代约窗口搜顾客时拼音没选字时不搜索，选完字才搜', async ({ page }) => {
  const { staff, customer, today, tomorrow, hours } = await seedTomorrow()
  await openBookingsDay(page, tomorrow, today)
  await openSlot(page, staff.id, clockAt(hours, 60))
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  const input = booking.getByLabel('搜索顾客')
  const searched = recordOp(page, 'search_customers')
  await page.clock.install()
  await input.dispatchEvent('compositionstart')
  await input.fill('gu')
  await pressComposingEnter(input)
  // 停得比自动搜索的间隔久，仍不拿拼音去搜。
  await page.clock.runFor(1000)
  expect(searched).toEqual([])
  await input.fill(customer.name)
  await input.dispatchEvent('compositionend')
  await input.press('Enter')
  await expect(booking.locator('[data-customer-results]')).toContainText(customer.name)
  expect(searched.map(body => body.query)).toEqual([customer.name])
})

test('代约窗口改了搜索词，上一次搜到的顾客跟着清掉', async ({ page }) => {
  const { staff, customer, suffix, today, tomorrow, hours } = await seedTomorrow()
  await openBookingsDay(page, tomorrow, today)

  await openSlot(page, staff.id, clockAt(hours, 60))
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  await booking.getByLabel('搜索顾客').fill(customer.name)
  await expect(booking.locator('[data-customer-results]')).toContainText(customer.name)
  // 改了搜索词还没搜：旧结果不留着，免得点到上一个词搜出来的人（外部审查报的问题）。
  await booking.getByLabel('搜索顾客').fill(`别人${suffix}`)
  await expect(booking.locator('[data-customer-results]')).toHaveCount(0)
})

test('代约窗口搜到同名顾客：写上次到店，上下键挑、回车选中', async ({ page }) => {
  const { token, suffix, staff, customer, today, tomorrow, hours } = await seedTomorrow()
  const name = `同名${suffix}`
  const phones = [uniquePhone(), uniquePhone()]
  for (const phone of phones) await createCustomer(token, name, { phone })
  await openBookingsDay(page, tomorrow, today)
  await openSlot(page, staff.id, clockAt(hours, 60))
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  const input = booking.getByLabel('搜索顾客')
  const rows = booking.locator('[data-customer-results] button')
  await input.fill(customer.name)
  await expect(rows).toHaveCount(1)
  await expect(rows).not.toContainText('未到过店')
  await input.fill(name)
  await expect(rows).toHaveCount(2)
  await expect(rows.first()).toContainText('未到过店')
  await expect(rows.last()).toContainText('未到过店')
  await input.press('ArrowDown')
  await input.press('ArrowDown')
  await expect(input).toHaveAttribute('aria-activedescendant', await rows.last().getAttribute('id') ?? '')
  const picked = (await rows.last().textContent())!.match(/\d{11}/)![0]
  await input.press('Enter')
  await expect(booking.locator('[data-customer-results]')).toHaveCount(0)
  await expect(booking).toContainText(picked)
})

test('新建预约默认约给做服务的人，不替人挑没有岗位的老板', async ({ page }) => {
  const { staff } = await seed()
  // 只留这一位有岗位，其余的都不接客。
  await page.route('**/api/ops/get_staff_floor', async (route) => {
    const response = await route.fetch()
    const floor = await response.json()
    for (const person of floor.staff) {
      person.position_id = person.staff.id === staff.id ? 'p' : null
    }
    await route.fulfill({ response, json: { ...floor, queues: [] } })
  })
  await loginOwner(page, '/bookings')
  await page.getByRole('button', { name: '新建预约', exact: true }).click()
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  await expect(booking.getByRole('combobox', { name: '发型师', exact: true })).toContainText(staff.name)
})

test('新建预约先找老顾客：没找到时不能提交，点「新顾客」把搜的名字带过去', async ({ page }) => {
  const { suffix } = await seed()
  const name = `没来过${suffix}`
  // 快打烊时默认时间会约到关门以后，按钮变成「加班预约」：固定在上午。
  const today = new Intl.DateTimeFormat('en-CA', { timeZone: 'Asia/Shanghai' }).format(new Date())
  await page.clock.setFixedTime(new Date(`${today}T10:00:00+08:00`))
  await loginOwner(page, '/bookings')
  await page.getByRole('button', { name: '新建预约', exact: true }).click()
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  const submit = booking.getByRole('button', { name: '新建预约', exact: true })
  await booking.getByLabel('搜索顾客').fill(name)
  await expect(booking).toContainText(`未找到「${name}」`)
  await expect(submit).toBeDisabled()
  await booking.getByRole('button', { name: '新顾客', exact: true }).click()
  await expect(booking.getByLabel('姓名', { exact: true })).toHaveValue(name)
  await expect(submit).toBeEnabled()
  await booking.getByRole('button', { name: '搜索已有顾客', exact: true }).click()
  await expect(booking.getByLabel('搜索顾客')).toBeVisible()
})

test.describe('电脑时区不是中国', () => {
  test.use({ timezoneId: 'America/Los_Angeles' })
  test('月历标的今天还是门店的今天，星期对得上', async ({ page }) => {
    await page.clock.setFixedTime(new Date('2026-12-25T08:00:00+08:00'))
    await loginOwner(page, '/bookings')
    await page.getByTestId('day-picker').click()
    await page.getByRole('textbox', { name: '营业日' }).fill('2026-12-01')
    const today = page.locator('[data-store-today]')
    await expect(today).toHaveText('25')
    // 2026-12-25 是周五：这一列的表头得是「五」。
    const column = await today.evaluate(el => el.closest('td')!.cellIndex)
    await expect(page.locator('.pane thead th').nth(column)).toHaveText('五')
  })
})

test('1024 宽的屏幕上，6 位员工的预约表一屏放得下', async ({ page }) => {
  // 库里有几位员工看别的用例跑没跑过，名单固定成 6 位；预约清单也清空，免得有约的人又加一列。
  await page.route('**/api/ops/list_staff_options', async (route) => {
    const response = await route.fetch()
    const json = await response.json()
    const six = ['林一', '周南', '许可', '何青', '唐宁', '阿杰'].map((name, i) => ({ ...json.staff[0], id: `six-${i}`, name, active: true }))
    await route.fulfill({ response, json: { ...json, staff: six } })
  })
  await mockListAppointments(page, [])
  await page.setViewportSize({ width: 1024, height: 768 })
  await loginOwner(page, '/bookings')
  await expect(page.locator('[data-staff-column]')).toHaveCount(6)
  const grid = page.locator('[data-booking-grid]')
  expect(await grid.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(0)
  // 快打烊时「现在」的钟点贴着右边，也不能把表撑宽。
  const today = new Intl.DateTimeFormat('en-CA', { timeZone: 'Asia/Shanghai' }).format(new Date())
  await page.clock.setFixedTime(new Date(`${today}T21:58:00+08:00`))
  await page.reload()
  await expect(page.getByTestId('booking-now')).toHaveText('21:58')
  expect(await grid.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(0)
})

test.describe('触屏', () => {
  test.use({ hasTouch: true })

  test('触屏上点短预约后面那格空档是新增预约，不会打开上一张', async ({ page }) => {
    const { staff, customer, today, tomorrow, end } = await seedTomorrowBooked(60, 75)

    await loginOwner(page, '/bookings')
    // 这条测的是触屏样式（按钮至少 44px 高）下的预约表。
    expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)
    await expect(shownDay(page)).toHaveAttribute('data-day', today)
    await fillDay(page, tomorrow)

    // 15 分钟的预约块只占一格，不被撑宽盖住下一格（外部审查报的问题）。
    const block = entry(page, staff.id, customer.name)
    await expect(block).toBeVisible()
    const next = page.locator(`[data-slot-staff="${staff.id}"][data-slot-time="${end}"]`)
    const [blockBox, nextBox] = [(await block.boundingBox())!, (await next.boundingBox())!]
    expect(blockBox.x + blockBox.width).toBeLessThanOrEqual(nextBox.x + 1)
    await next.tap()
    await expect(page.getByRole('dialog', { name: '新建预约', exact: true })).toBeVisible()
    await expect(page.getByRole('dialog', { name: '预约详情', exact: true })).toHaveCount(0)
  })
})

// 过时没到要过去的时间，后端不让约过去的时段：固定浏览器时钟，预约列表用假数据，只测页头怎么数、块怎么写。
test('今天写约了几位；过时没到的排进待处理，过了 90 分钟不再提醒；现在的时间标在时间轴上', async ({ page }) => {
  const { token, staff, item } = await seed()
  const { businessDate: today, hours } = await settings(token)
  await page.clock.install({ time: new Date(isoAt(today, hours, 200)) })
  const booking = (id: string, customerName: string, start: number, extra: Record<string, unknown> = {}) =>
    mockAppointment(today, hours, { id, staff, customerName, start, items: [item], extra })
  await mockListAppointments(page, [
    booking('stale', '早约顾客', 60),
    booking('serving', '在做顾客', 150, { order_id: 'order-1' }),
    booking('late', '迟到顾客', 170),
    booking('soon', '稍后顾客', 260, { status: 'pending' }),
    booking('gone', '取消顾客', 230, { status: 'cancelled' }),
    mockAppointment(today, hours, { id: 'block', staff, customer: null, start: 300, extra: { kind: 'block', note: '私事' } })
  ])

  await loginOwner(page, '/bookings')
  await expect(page.getByTestId('booking-day-summary')).toHaveText('预约 4')
  const alerts = page.getByTestId('booking-alerts')
  await expect(alerts.getByRole('button').filter({ hasText: '迟到顾客' })).toContainText('过点 30 分钟未到')
  await expect(alerts).toContainText('稍后顾客')
  await expect(alerts).not.toContainText('早约顾客')
  await expect(entry(page, staff.id, '迟到顾客')).toContainText('过点 30 分钟未到')
  await expect(entry(page, staff.id, '早约顾客')).not.toContainText('过点')
  await expect(entry(page, staff.id, '在做顾客')).toContainText('服务中')
  await expect(page.getByTestId('booking-now')).toHaveText(clockAt(hours, 200))
})

test('屏幕窄到要横着滚时，员工名钉在左边', async ({ page }) => {
  const { staff } = await seed()
  await page.setViewportSize({ width: 800, height: 768 })
  await loginOwner(page, '/bookings')
  const grid = page.locator('[data-booking-grid]')
  const who = page.locator(`[data-staff-column="${staff.id}"]`).getByTestId('booking-column-head')
  await expect(who).toBeVisible()
  await expect.poll(() => grid.evaluate(el => el.scrollWidth > el.clientWidth)).toBe(true)
  await grid.evaluate((el) => {
    el.scrollLeft = el.scrollWidth
  })
  await expect.poll(() => grid.evaluate(el => el.scrollLeft)).toBeGreaterThan(0)
  const gridBox = (await grid.boundingBox())!
  const whoBox = (await who.boundingBox())!
  expect(Math.abs(whoBox.x - gridBox.x)).toBeLessThan(2)
})

test('未来已确认预约不显示记爽约', async ({ page }) => {
  const { staff, customer, today, tomorrow } = await seedTomorrowBooked()
  await openBookingsDay(page, tomorrow, today)

  const detail = await openEntry(page, staff.id, customer.name)
  await expect(detail.getByRole('button', { name: '完成', exact: true })).toBeVisible()
  await expect(detail.getByRole('button', { name: '改约', exact: true })).toBeVisible()
  await expect(detail.getByRole('button', { name: '记爽约', exact: true })).toHaveCount(0)
})

test('只管本人预约时不显示同事的空档，新建预约直接约给自己', async ({ page }) => {
  const { token, staff, customer, suffix } = await seed()
  const other = await hire('发型师')
  const tomorrow = addDays((await settings(token)).businessDate, 1)
  const { hours } = await settings(token, tomorrow)
  await apiBook(token, other.id, customer.id, tomorrow, clockAt(hours, 60), clockAt(hours, 120))

  await page.setViewportSize({ width: 320, height: 640 })
  await loginAs(page, staff, '/bookings')
  await fillDay(page, tomorrow)
  // 手机上是一张清单：只有本人，不用选人，空着的时段从开店到打烊。
  await expect(page.getByTestId('booking-people')).toHaveCount(0)
  const agenda = page.getByTestId('booking-agenda')
  const mine = (text: string) => agenda.locator(`[data-entry-staff="${staff.id}"]`).filter({ hasText: text })
  await expect(agenda.locator('[data-gap]')).toHaveCount(1)
  await expect(agenda.locator('[data-entry]')).toHaveCount(0)
  await expect(page.getByTestId('booking-day-empty')).toContainText('暂无预约')

  await page.getByRole('button', { name: '新建预约' }).click()
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  await expect(booking).toContainText(staff.name)
  await expect(booking.getByRole('combobox', { name: '发型师' })).toHaveCount(0)
  const name = `本人预约${suffix}`
  await submitNewCustomerBooking(booking, name)
  await expect(mine(name)).toHaveAttribute('data-entry-status', 'confirmed')
  await expect(page.getByTestId('booking-day-summary')).toHaveText('本人预约 1')

  await page.getByRole('button', { name: '新建占位', exact: true }).click()
  const block = page.getByRole('dialog', { name: '占位', exact: true })
  await expect(block).toContainText(staff.name)
  await expect(block.getByRole('combobox', { name: '员工' })).toHaveCount(0)
  await block.getByRole('button', { name: '占位', exact: true }).click()
  await expect(mine('占位')).toHaveAttribute('data-entry-status', 'confirmed')

  await mine(name).click()
  const detail = page.getByRole('dialog', { name: '预约详情', exact: true })
  await detail.getByRole('button', { name: '改约', exact: true }).click()
  const move = page.getByRole('dialog', { name: '改约预约', exact: true })
  await expect(move).toContainText(staff.name)
  await expect(move.getByRole('combobox', { name: '发型师' })).toHaveCount(0)
  await move.getByLabel('开始时间', { exact: true }).fill(clockAt(hours, 300))
  await move.getByRole('button', { name: '改约', exact: true }).click()
  await expect(detail.locator('[data-event-kind="reschedule"]')).toHaveCount(1)
})

test('手机上按时间排成清单，点人名只看这一位和他空着的时段', async ({ page }) => {
  const { token, staff, customer, tomorrow, hours, suffix } = await seedTomorrow()
  const other = await hire('发型师')
  const late = await createCustomer(token, `晚到${suffix}`, { phone: uniquePhone() })
  await apiBook(token, staff.id, late.id, tomorrow, clockAt(hours, 180), clockAt(hours, 240))
  await apiBook(token, other.id, customer.id, tomorrow, clockAt(hours, 60), clockAt(hours, 120))

  await page.setViewportSize({ width: 390, height: 844 })
  await openBookingsDay(page, tomorrow)
  const agenda = page.getByTestId('booking-agenda')
  // 别的用例也约在明天，只比这两条的先后。
  const ours = agenda.locator('[data-entry]').filter({ hasText: suffix })
  await expect(ours).toHaveCount(2)
  await expect(ours.first()).toContainText(customer.name)
  await expect(ours.first()).toContainText(other.name)
  await expect(ours.last()).toContainText(late.name)
  await expect(agenda.locator('[data-gap]')).toHaveCount(0)

  await page.getByTestId('booking-people').getByRole('button', { name: new RegExp(`^${staff.name}`) }).click()
  await expect(agenda.locator('[data-entry]')).toHaveCount(1)
  await expect(agenda.locator('[data-gap]')).toHaveCount(2)
  await expect(agenda.locator('[data-gap]').last()).toHaveAttribute('data-gap', clockAt(hours, 240))
  await agenda.locator('[data-gap]').last().click()
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  await expect(booking.getByRole('combobox', { name: '发型师' })).toContainText(staff.name)
  await expect(booking.getByLabel('开始时间', { exact: true })).toHaveValue(clockAt(hours, 240))
})

test('前台仍能在预约看板上给其他员工代约', async ({ page }) => {
  const front = await hire('前台')
  const { staff, suffix, tomorrow, hours } = await seedTomorrow()

  await loginAs(page, front, '/bookings')
  await fillDay(page, tomorrow)
  await expect(page.locator(`[data-staff-column="${front.id}"]`)).toHaveCount(1)
  await openSlot(page, staff.id, clockAt(hours, 60))
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  await expect(booking.getByRole('combobox', { name: '发型师' })).toContainText(staff.name)
  const name = `前台代约${suffix}`
  await submitNewCustomerBooking(booking, name)
  await expect(entry(page, staff.id, name)).toHaveAttribute('data-entry-status', 'confirmed')
})

test('没有预约管理权限的员工看不到入口并进入无权限页', async ({ page }) => {
  await loginRole(page, '助理')
  expect(await navLabels(page)).not.toContain('预约')
  await page.goto('/bookings')
  await expect(page).toHaveURL('/forbidden')
})

test('切换营业日丢弃过期的预约列表', async ({ page }) => {
  const { token, staff, customer, suffix, today, tomorrow, hours: tomorrowHours } = await seedTomorrow()
  const dayAfter = addDays(today, 2)
  const { hours: dayAfterHours } = await settings(token, dayAfter)
  const firstCustomer = { name: `过期顾客${suffix}`, id: customer.id }
  const second = await createCustomer(token, `当日顾客${suffix}`, { phone: uniquePhone() })
  await apiBook(token, staff.id, firstCustomer.id, tomorrow, clockAt(tomorrowHours, 60), clockAt(tomorrowHours, 120))
  await apiBook(token, staff.id, second.id, dayAfter, clockAt(dayAfterHours, 120), clockAt(dayAfterHours, 150))

  await loginOwner(page)
  await withHeldOp(page, 'list_appointments', body => body.from === tomorrow, async (ready, releaseAndWait) => {
    await page.goto('/bookings')
    await expect(shownDay(page)).toHaveAttribute('data-day', today)
    await showDay(page, tomorrow)
    await ready
    await fillDay(page, dayAfter)
    await expect(entry(page, staff.id, second.name)).toBeVisible()
    await releaseAndWait()
    await expect(entry(page, staff.id, firstCustomer.name)).toHaveCount(0)
    await expect(entry(page, staff.id, second.name)).toBeVisible()
  })
})

test('详情窗口丢弃切换到另一条预约后的旧响应', async ({ page }) => {
  const { token, staff, customer, suffix, today, tomorrow, hours, existing: first } = await seedTomorrowBooked()
  const secondCustomer = await createCustomer(token, `另一顾客${suffix}`, { phone: uniquePhone() })
  const second = await apiBook(token, staff.id, secondCustomer.id, tomorrow, clockAt(hours, 180), clockAt(hours, 240))

  await loginOwner(page)
  await withHeldOp(page, 'get_appointment', body => body.id === first.id, async (ready, releaseAndWait) => {
    await page.goto('/bookings')
    await expect(shownDay(page)).toHaveAttribute('data-day', today)
    await fillDay(page, tomorrow)

    await entry(page, staff.id, customer.name).click()
    const dialog = page.getByRole('dialog', { name: '预约详情', exact: true })
    await ready
    await dismissDialog(page, dialog)

    await entry(page, staff.id, secondCustomer.name).click()
    await expect(dialog.locator('[data-detail-customer]')).toHaveText(secondCustomer.name)
    await releaseAndWait()
    await expect(dialog.locator('[data-detail-customer]')).toHaveText(secondCustomer.name)
    await expect(dialog.locator('[data-appointment-detail]')).toHaveAttribute('data-detail-id', second.id)
    await expect(dialog.getByRole('link', { name: '查看档案', exact: true })).toHaveAttribute('href', `/customers/${secondCustomer.id}`)
  })
})

test('顾客自助预约显示顾客创建人并可确认', async ({ page }) => {
  const { token, staff, item, customer, suffix, today, tomorrow, hours } = await seedTomorrow()
  await selfBookable(token, staff.id)
  const store = await api<{ id: string }>(token, 'get_store', {})
  const customerToken = await customerLogin(store.id, `e2e-${suffix}`, customer.phone)
  await api(customerToken, 'book_appointment', { staff_id: staff.id, starts_at: isoAt(tomorrow, hours, 60), item_ids: [item.id] })

  await openBookingsDay(page, tomorrow, today)
  await expect(entry(page, staff.id, customer.name)).toHaveAttribute('data-entry-status', 'pending')

  const dialog = await openEntry(page, staff.id, customer.name)
  await expect(dialog.locator('[data-detail-created-by]')).toHaveAttribute('data-actor-kind', 'customer')
  await expect(dialog.locator('[data-detail-created-by]')).toContainText(`顾客 ${customer.name}`)
  await expect(dialog.locator('[data-event-actor]')).toHaveAttribute('data-actor-kind', 'customer')
  await expect(dialog.locator('[data-event-actor]')).toContainText(`顾客 ${customer.name}`)
  await dialog.getByRole('button', { name: '确认', exact: true }).click()
  await expect(dialog.locator('[data-appointment-detail]')).toHaveAttribute('data-detail-status', 'confirmed')
})

test('换一天读失败时原地给重试，不留着前一天的预约', async ({ page }) => {
  const token = await ownerToken()
  const tomorrow = addDays((await settings(token)).businessDate, 1)
  await loginOwner(page, '/bookings')
  await expect(page.locator('[data-booking-grid]')).toBeVisible()
  let fail = true
  await page.route('**/api/ops/list_appointments', async (route) => {
    const body = route.request().postDataJSON() as { from?: string }
    if (fail && body.from === tomorrow) {
      fail = false
      await route.abort()
      return
    }
    await route.continue()
  })
  await showDay(page, tomorrow)
  const error = page.getByTestId('load-error')
  await expect(error).toContainText('当日预约加载失败')
  await expect(page.locator('[data-booking-grid]')).toHaveCount(0)
  await expect(page.getByText('暂无预约')).toHaveCount(0)
  await error.getByRole('button', { name: '重试', exact: true }).click()
  await expect(page.locator('[data-booking-grid]')).toBeVisible()
  await expect(error).toHaveCount(0)
})

// #626：没预约直接到店开了单，预约网格上这位员工那一列画出占用，点开去收银这张单。
test('到店开的单在做的人那一列画成占用，点开去收银', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const staff = await hire('发型师')
  const position = await createPosition(token, `占用岗位${suffix}`)
  const item = await createBookableItem(token, `占用项目${suffix}`, [{ position_id: position.id, required: true }])
  const customer = await createCustomer(token, `到店顾客${suffix}`, { phone: uniquePhone() })
  const order = await openOrder(token, { customerId: customer.id, itemId: item.id, staffId: staff.id })

  await loginOwner(page, '/bookings')
  const walk = page.locator(`[data-staff-column="${staff.id}"] [data-walkin="${order.id}"]`)
  await expectTexts(walk, customer.name, '到店，', '服务中')
  await walk.click()
  await expect(page).toHaveURL(/\/cashier$/)
  await expect(page.getByTestId('selected-order')).toContainText(item.name)
})

test('加班：关门后照样能约，先写明再确认；表延到那时候，拖进加班段也存得上', async ({ page }) => {
  const { token, staff, customer, tomorrow, hours, today } = await seedTomorrow()
  await openBookingsDay(page, tomorrow, today)
  const axis = page.getByTestId('booking-time-axis')
  await expect(page.getByTestId('booking-overtime')).toHaveCount(0)
  await expect(page.locator(`[data-slot-staff="${staff.id}"][data-slot-time="${hours.close}"]`)).toHaveCount(0)

  await openSlot(page, staff.id, clockAt(hours, 60))
  const booking = page.getByRole('dialog', { name: '新建预约', exact: true })
  await booking.getByRole('button', { name: '新顾客', exact: true }).click()
  await booking.getByLabel('姓名', { exact: true }).fill(`加班客${customer.name}`)
  await booking.getByLabel('手机号', { exact: true }).fill(uniquePhone())
  await expect(booking.getByTestId('overtime-note')).toHaveCount(0)
  const late = clockMinutes(hours.close)
  await booking.getByLabel('开始时间', { exact: true }).fill(clockText(late))
  await booking.getByLabel('结束时间', { exact: true }).fill(clockText(late + 45))
  await expect(booking.getByTestId('overtime-note')).toHaveText(`超过营业时间（${hours.close} 关门），算加班`)
  await booking.getByRole('button', { name: '加班预约', exact: true }).click()
  await expect(booking).not.toBeVisible()
  await expect(entry(page, staff.id, '加班客')).toBeVisible()
  await expect(page.getByTestId('booking-overtime')).toHaveText('加班')
  await expect(axis).toContainText(String(Math.floor(late / 60) + 1))

  // 拖进加班段：带上加班标记存好，提示里写明。
  await dragTo(page, entry(page, staff.id, '加班客'), staff.id, clockText(late + 15))
  const saved = page.waitForResponse('**/api/ops/reschedule_appointment')
  await page.mouse.up()
  expect((await saved).ok()).toBe(true)
  const day = await api<{ entries: { staff: { id: string }, starts_at: string }[] }>(token, 'list_appointments', { from: tomorrow, to: tomorrow })
  expect(day.entries.filter(row => row.staff.id === staff.id).map(row => Date.parse(row.starts_at))).toEqual([Date.parse(`${tomorrow}T${clockText(late + 15)}:00+08:00`)])
})

test('加班到后半夜：凌晨的预约还在前一天的表上，排在 24 点以后', async ({ page }) => {
  const { token, staff } = await seed()
  const { businessDate: today, hours } = await settings(token)
  await page.route('**/api/ops/get_settings', async (route) => {
    const response = await route.fetch()
    const data = await response.json() as { settings: { key: string, value: unknown }[] }
    await route.fulfill({ response, json: { ...data, settings: data.settings.map(row => row.key === 'business_day_end' ? { ...row, value: '05:00' } : row) } })
  })
  const next = addDays(today, 1)
  await mockListAppointments(page, [{
    ...mockAppointment(today, hours, { id: 'late', staff, customerName: '后半夜的客人' }),
    starts_at: `${next}T00:30:00+08:00`,
    ends_at: `${next}T01:30:00+08:00`
  }])
  await loginOwner(page, '/bookings')
  const block = entry(page, staff.id, '后半夜的客人')
  await expect(block).toHaveAttribute('title', /00:30 到 01:30/)
  const [box, row] = await Promise.all([block.boundingBox(), page.locator(`[data-staff-column="${staff.id}"] .line`).boundingBox()])
  // 表从开门画到次日 2 点：块的左右两边正好落在 24:30 和 25:30。
  const at = (minutes: number) => row!.x + (minutes - clockMinutes(hours.open)) / (26 * 60 - clockMinutes(hours.open)) * row!.width
  expect(Math.abs(box!.x - at(24.5 * 60))).toBeLessThan(3)
  expect(Math.abs(box!.x + box!.width - at(25.5 * 60))).toBeLessThan(3)
  await expect(page.getByTestId('booking-overtime')).toHaveText('加班')
})

test('打烊后开的单表往后延着画，看得见也点得到', async ({ page }) => {
  const { token, staff } = await seed()
  const { businessDate: today, hours } = await settings(token)
  const starts = Date.parse(`${today}T22:50:00+08:00`)
  const late = {
    ...mockWalkIn(today, hours, { staff, start: 0, end: 60, customerName: '夜场客人' }),
    starts_at: new Date(starts).toISOString(),
    ends_at: new Date(starts + 90 * 60_000).toISOString()
  }
  await mockListAppointments(page, [], [late])
  await loginOwner(page, '/bookings')
  const walk = page.locator(`[data-staff-column="${staff.id}"] [data-walkin="order-1"]`)
  await expect(walk).toHaveAttribute('title', /22:50 到 00:20/)
  const [box, grid] = await Promise.all([walk.boundingBox(), page.locator('[data-booking-grid]').boundingBox()])
  expect(box!.width).toBeGreaterThan(20)
  expect(box!.x + box!.width).toBeLessThanOrEqual(grid!.x + grid!.width + 0.5)
  await walk.click({ trial: true })
})

test('1280 宽下一小时的块写得出项目，爽约的写得出状态；整天没约时画成细线表', async ({ page }) => {
  const { token, staff } = await seed()
  const { businessDate: today, hours } = await settings(token)
  await page.setViewportSize({ width: 1280, height: 900 })
  await mockListAppointments(page, [
    mockAppointment(today, hours, { id: 'hour', staff, customerName: '沈知夏', start: 60, duration: 60, items: [{ id: 'cut', name: '总监剪发' }] }),
    mockAppointment(today, hours, { id: 'gone', staff, customerName: '白露', start: 180, duration: 60, items: [{ id: 'cut', name: '总监剪发' }], extra: { status: 'no_show' } })
  ])
  await loginOwner(page, '/bookings')
  const board = page.locator('[data-booking-grid]')
  await expect(entry(page, staff.id, '沈知夏').locator('small')).toBeVisible()
  await expect(entry(page, staff.id, '白露').getByText('爽约', { exact: true }).first()).toBeVisible()
  await expect(board).not.toHaveClass(/quiet/)

  await mockListAppointments(page, [])
  await page.reload()
  await expect(page.getByTestId('booking-day-empty')).toBeVisible()
  await expect(board).toHaveClass(/quiet/)
})

// 设计审查 P1-7：时间重叠的块上下分开画，两个名字都完整露出来；不和别的重叠的块仍占整行。
// 后端不让两个约重叠，最常见的重叠是到店开的单压住了后面的约，这里用假数据摆出来。
test('时间重叠的预约和到店的单上下分开画，名字都看得全', async ({ page }) => {
  const { token, staff } = await seed()
  const { businessDate: today, hours } = await settings(token)
  const longName = '欧阳黄梓涵'
  const walkName = '司马王女士'
  await mockListAppointments(page, [
    mockAppointment(today, hours, { id: 'clash', staff, customerName: longName, start: 60, duration: 120 }),
    mockAppointment(today, hours, { id: 'alone', staff, customerName: '李一', start: 240, duration: 60 })
  ], [mockWalkIn(today, hours, { staff, start: 90, end: 210, customerName: walkName })])

  await loginOwner(page, '/bookings')
  const clash = entry(page, staff.id, longName)
  const walk = page.locator(`[data-staff-column="${staff.id}"] [data-walkin="order-1"]`)
  const alone = entry(page, staff.id, '李一')
  await expect(walk).toContainText(walkName)
  // 重叠的两块上下分开、不互相盖住，都在这一行里；单独的那块仍占整行高。
  const [a, b, c] = await Promise.all([clash, walk, alone].map(async box => (await box.boundingBox())!))
  expect(a!.y + a!.height).toBeLessThanOrEqual(b!.y + 0.5)
  expect(c!.height).toBeGreaterThan(a!.height * 1.5)
  // 名字都露得出来：不截断，也不被块的下沿裁掉。
  for (const box of [clash, walk]) {
    const got = await box.locator('strong').evaluate((el) => {
      const block = el.closest('[data-walkin], [data-entry]')!.getBoundingClientRect()
      const rect = el.getBoundingClientRect()
      return { fits: el.scrollWidth <= el.clientWidth && el.scrollHeight <= el.clientHeight + 1, inside: rect.top >= block.top - 0.5 && rect.bottom <= block.bottom + 0.5 }
    })
    expect(got).toEqual({ fits: true, inside: true })
  }
})

// 设计审查 P1-8：平板横放（1024×768）时这天有约、有单的人排在前面，首屏至少看到其中四位；
// 取消了的约不算有约。
// 把一块拖到某人那一行的某个钟点；松手前停住，好看落点。
async function dragTo(page: Page, block: Locator, staffID: string, time: string) {
  const slot = page.locator(`[data-slot-staff="${staffID}"][data-slot-time="${time}"]`)
  await block.scrollIntoViewIfNeeded()
  const [from, to] = [(await block.boundingBox())!, (await slot.boundingBox())!]
  await page.mouse.move(from.x + 10, from.y + from.height / 2)
  await page.mouse.down()
  await page.mouse.move(from.x + 24, from.y + from.height / 2, { steps: 3 })
  await page.mouse.move(to.x + 11, to.y + to.height / 2, { steps: 8 })
}

test('拖着预约块改时间、换人，松手就改好，可以撤销', async ({ page }) => {
  const { token, staff, customer, tomorrow, hours, start, end, existing, today } = await seedTomorrowBooked()
  const other = await hire('发型师')
  await openBookingsDay(page, tomorrow, today)
  const later = clockAt(hours, 240)
  const order = await page.locator('[data-staff-column]').evaluateAll(rows => rows.map(row => (row as HTMLElement).dataset.staffColumn))

  await dragTo(page, entry(page, staff.id, customer.name), other.id, later)
  await expect(page.getByTestId('booking-ghost')).toContainText(`${later} 到 ${clockAt(hours, 300)}`)
  await expect(page.locator(`[data-staff-column="${other.id}"]`).getByTestId('booking-landing')).toBeVisible()
  const saved = page.waitForResponse('**/api/ops/reschedule_appointment')
  await page.mouse.up()
  expect((await saved).ok()).toBe(true)
  await expect(entry(page, other.id, customer.name)).toBeVisible()
  await expect(entry(page, staff.id, customer.name)).toHaveCount(0)
  await expect(page.getByTestId('booking-ghost')).toHaveCount(0)
  // 拖完不会顺手打开详情，行的次序也不变。
  await expect(page.getByRole('dialog', { name: '预约详情', exact: true })).toHaveCount(0)
  expect(await page.locator('[data-staff-column]').evaluateAll(rows => rows.map(row => (row as HTMLElement).dataset.staffColumn))).toEqual(order)
  const moved = await api<{ starts_at: string, staff: { id: string } }>(token, 'get_appointment', { id: existing.id })
  expect([moved.staff.id, Date.parse(moved.starts_at)]).toEqual([other.id, Date.parse(`${tomorrow}T${later}:00+08:00`)])

  await page.getByRole('button', { name: '撤销', exact: true }).click()
  await expect(entry(page, staff.id, customer.name)).toBeVisible()
  await expect(page.getByText('已改回原来的时间', { exact: true }).first()).toBeVisible()
  const back = await api<{ starts_at: string, ends_at: string, staff: { id: string } }>(token, 'get_appointment', { id: existing.id })
  expect([back.staff.id, Date.parse(back.starts_at), Date.parse(back.ends_at)]).toEqual([staff.id, Date.parse(`${tomorrow}T${start}:00+08:00`), Date.parse(`${tomorrow}T${end}:00+08:00`)])
})

test('拖到有安排的地方写明原因，松手和按 Esc 都回原处，不发请求；点一下照常开详情', async ({ page }) => {
  const { token, staff, customer, tomorrow, hours, today } = await seedTomorrowBooked()
  const other = await hire('发型师')
  const second = await createCustomer(token, `占着的顾客${uniqueSuffix()}`, { phone: uniquePhone() })
  await apiBook(token, other.id, second.id, tomorrow, clockAt(hours, 240), clockAt(hours, 300))
  await openBookingsDay(page, tomorrow, today)
  let sent = 0
  page.on('request', request => request.url().endsWith('/reschedule_appointment') && sent++)
  const block = entry(page, staff.id, customer.name)

  await dragTo(page, block, other.id, clockAt(hours, 210))
  await expect(page.getByTestId('booking-ghost')).toContainText('已有安排')
  await expect(page.getByTestId('booking-landing')).toHaveCount(0)
  await page.mouse.up()
  await expect(page.getByTestId('booking-ghost')).toHaveCount(0)

  await dragTo(page, block, staff.id, clockAt(hours, 360))
  await expect(page.getByTestId('booking-landing')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(page.getByTestId('booking-ghost')).toHaveCount(0)
  await page.mouse.up()
  await expect(block).toBeVisible()
  expect(sent).toBe(0)

  const detail = await openEntry(page, staff.id, customer.name)
  await expect(detail).toContainText(customer.name)
})

test('拖动改约没存上时说明原因，块回到原处', async ({ page }) => {
  const { staff, customer, tomorrow, hours, today } = await seedTomorrowBooked()
  await openBookingsDay(page, tomorrow, today)
  await page.route('**/api/ops/reschedule_appointment', route => route.abort())
  const before = (await entry(page, staff.id, customer.name).boundingBox())!
  await dragTo(page, entry(page, staff.id, customer.name), staff.id, clockAt(hours, 360))
  await page.mouse.up()
  await expect(page.getByText('网络连接失败，请重试', { exact: true }).first()).toBeVisible()
  await expect.poll(async () => Math.round((await entry(page, staff.id, customer.name).boundingBox())!.x)).toBe(Math.round(before.x))
})

test('平板横放：预约页有约的人排前面，一屏看得到四位', async ({ page }) => {
  const { token } = await seed()
  while ((await api<{ staff: { active: boolean }[] }>(token, 'list_staff_options', {})).staff.filter(person => person.active).length < 7) await hire('发型师')
  const { staff } = await api<{ staff: { id: string, name: string, active: boolean }[] }>(token, 'list_staff_options', {})
  const active = staff.filter(person => person.active)
  // 编号排在最后的四位有约：照原来的顺序它们在最下面，平板上一屏看不到。
  const booked = active.slice(-4)
  const { businessDate: today, hours } = await settings(token)
  await mockListAppointments(page, [
    ...booked.slice(0, 3).map((person, index) => mockAppointment(today, hours, { id: `b${index}`, staff: person })),
    mockAppointment(today, hours, { id: 'gone', staff: active[0]!, extra: { status: 'cancelled' } })
  ], [mockWalkIn(today, hours, { staff: booked[3]!, start: 30, end: 90 })])

  await page.setViewportSize({ width: 1024, height: 768 })
  await loginOwner(page, '/bookings')
  const columns = page.locator('[data-staff-column]')
  await expect(columns.first()).toHaveAttribute('data-staff-column', booked[0]!.id)
  const ids = await columns.evaluateAll(els => els.map(el => el.getAttribute('data-staff-column')))
  expect(ids.slice(0, 4)).toEqual(booked.map(person => person.id))
  for (let index = 0; index < 4; index++) await expect(columns.nth(index)).toBeInViewport({ ratio: 1 })
})

// 设计审查 P1-9：顾客到店，预约详情里点「到店开单」，顾客、项目、发型师带进开单弹窗，开好单这条预约就标完成并挂上这张单；
// 回到预约页，这条预约画成正在做，详情里能直接去收银。后端不让约过去的时段，今天的预约用假数据摆，开单是真的。
test('预约到店开单：顾客、项目和发型师带过去，开好单挂回预约，预约页写服务中', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const [staff, helper] = [await hire('发型师'), await hire('助理')]
  const [assist, stylist, other] = await Promise.all(['助理', '主剪', '洗护'].map(name => createPosition(token, `${name}${suffix}`)))
  await api(token, 'update_staff', { staff_id: staff.id, name: staff.name, number: staff.name.slice('发型师'.length), position_id: stylist!.id })
  // 剪发：第一格是助理、第二格是主剪，都不必填，发型师是主剪，应该放进第二格而不是第一格；护理只有一格洗护，对不上岗位就放这个必填格。
  const cut = await createBookableItem(token, `到店剪发${suffix}`, [{ position_id: assist!.id, required: false }, { position_id: stylist!.id, required: false }])
  const care = await createBookableItem(token, `到店护理${suffix}`, [{ position_id: other!.id, required: true }])
  const customer = await createCustomer(token, `到店预约顾客${suffix}`, { phone: uniquePhone() })
  const { businessDate: today, hours } = await settings(token)
  const appointment = (id: string, status: string, orderID: string | null = null) => mockAppointment(today, hours, {
    id, staff, customer, duration: 120, items: [cut, care],
    extra: { status, order_id: orderID, order: orderID ? { id: orderID, status: 'open' } : null }
  })
  let current = appointment('arrive-1', 'confirmed')
  const waiting = { ...appointment('arrive-2', 'pending'), customer: { id: customer.id, name: `待确认顾客${suffix}` }, items: [], starts_at: isoAt(today, hours, 200), ends_at: isoAt(today, hours, 260) }
  // 日历的到店占用照真的读，预约换成假的；单开着还是结了由后端带在预约的 order 上（后端测试管它对不对）。
  await page.route('**/api/ops/list_appointments', async (route) => {
    const real = await (await route.fetch()).json() as { walk_ins: unknown[] }
    await route.fulfill({ json: { entries: [current, waiting], walk_ins: real.walk_ins } })
  })
  await page.route('**/api/ops/get_appointment', async (route) => {
    const { id } = route.request().postDataJSON() as { id: string }
    await route.fulfill({ json: id === waiting.id ? waiting : current })
  })
  const arrivals: unknown[] = []
  await page.route('**/api/ops/open_appointment_order', async (route) => {
    const body = route.request().postDataJSON() as { appointment_id: string, customer_id: string, gender: string, designated: boolean, items: unknown[] }
    arrivals.push(body)
    // 预约是假的，单仍然用真的开单接口建出来；真实后端会在同一事务里完成预约，这里只把假预约改画成已完成。
    const order = await api<{ id: string }>(token, 'open_order', { customer_id: body.customer_id, gender: body.gender, designated: body.designated, items: body.items })
    current = appointment(current.id, 'completed', order.id)
    await route.fulfill({ json: order })
  })

  await loginOwner(page, '/bookings')
  // 待确认的先确认，不给到店开单。
  // 过了钟点色块改写「过点几分钟未到」，所以按顾客名找。
  const pendingDetail = await openEntry(page, staff.id, waiting.customer.name)
  await expect(pendingDetail.getByTestId('booking-arrive')).toHaveCount(0)
  await dismissDialog(page, pendingDetail)

  const detail = await openEntry(page, staff.id, cut.name)
  // 过了钟点按钮有五个，「记爽约」和「不开单，直接完成」收进「更多」，其余排成一行。
  if (Date.now() >= Date.parse(current.starts_at)) {
    await expect(detail.getByRole('button', { name: '记爽约', exact: true })).toHaveCount(0)
    await detail.getByRole('button', { name: '更多', exact: true }).click()
    await expect(detail.getByRole('menuitem')).toHaveText(['收起', '记爽约', '不开单，直接完成'])
    await detail.getByRole('menuitem', { name: '收起' }).click()
  }
  await detail.getByTestId('booking-arrive').click()
  await expect(page).toHaveURL(/\/cashier$/)
  const dialog = page.getByRole('dialog', { name: '开单', exact: true })
  await expect(dialog.getByTestId('open-order-customer')).toContainText(customer.name)
  await expect(dialog).toContainText(`预约${staff.name}，开单后预约自动完成`)
  await expect(dialog.getByTestId('open-order-find-customer')).toHaveCount(0)
  await expect(dialog.getByRole('combobox', { name: '项目1岗位2员工' })).toContainText(staff.name)
  await expect(dialog.getByRole('combobox', { name: '项目2岗位1员工' })).toContainText(staff.name)
  await expect(dialog.getByRole('combobox', { name: '项目1岗位1员工' })).not.toContainText(staff.name)
  await expect(dialog.getByText('补录手工单')).toHaveCount(0)
  // 前台再派一位助理进剪发的助理格：她在同一张单上，预约页她那一列照样画到店占用。
  await choose(page, dialog, '项目1岗位1员工', new RegExp(`^${helper.name}(，|$)`))
  const opened = page.waitForResponse(r => r.url().endsWith('/api/ops/open_appointment_order'))
  await dialog.getByRole('button', { name: '开单', exact: true }).click()
  const response = await opened
  expect(response.request().postDataJSON()).toMatchObject({
    appointment_id: 'arrive-1',
    customer_id: customer.id,
    items: [
      { item_id: cut.id, staff: [{ slot: 1, staff_id: helper.id }, { slot: 2, staff_id: staff.id }] },
      { item_id: care.id, staff: [{ slot: 1, staff_id: staff.id }] }
    ]
  })
  const order = await response.json() as { id: string }
  await expect(page.getByText('已开单并关联预约').first()).toBeVisible()
  expect(arrivals).toHaveLength(1)
  await expect(page.getByTestId('selected-order')).toContainText(cut.name)

  // 回预约页：这条预约在做，旁边不再叠一块到店占用；详情里一点去收银这张单。
  await page.goto('/bookings')
  await expect(entry(page, staff.id, cut.name)).toContainText('服务中')
  await expect(page.locator(`[data-staff-column="${staff.id}"] [data-walkin="${order.id}"]`)).toHaveCount(0)
  await expect(page.locator(`[data-staff-column="${helper.id}"] [data-walkin="${order.id}"]`)).toBeVisible()
  const after = await openEntry(page, staff.id, cut.name)
  await expect(after.getByTestId('detail-serving')).toHaveText(/服务中$/)
  await expect(after.getByTestId('booking-arrive')).toHaveCount(0)
  await after.getByTestId('booking-order-link').click()
  await expect(page).toHaveURL(/\/cashier$/)
  await expect(page.getByTestId('selected-order')).toContainText(cut.name)
})

// 有约的客人到店，前台习惯点「来了一位」：认出是谁就提示今天约了谁，按预约开单会带上项目和发型师，并把预约记为完成。
test('从「来了一位」认出今天有约的顾客，可以按预约开单，也可以不按', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const staff = await hire('发型师')
  const position = await createPosition(token, `主剪${suffix}`)
  const item = await createBookableItem(token, `有约剪发${suffix}`, [{ position_id: position.id, required: true }])
  const [booked, walkIn] = [await createCustomer(token, `有约顾客${suffix}`, { phone: uniquePhone() }), await createCustomer(token, `没约顾客${suffix}`, { phone: uniquePhone() })]
  const { businessDate: today, hours } = await settings(token)
  const appointment = (id: string, status: string, start: number) => mockAppointment(today, hours, { id, staff, customer: booked, start, items: [item], extra: { status, order: null } })
  await mockListAppointments(page, [appointment('cancelled', 'cancelled', 0), appointment('booked', 'confirmed', 120), appointment('unconfirmed', 'pending', 240)])
  await page.route('**/api/ops/open_appointment_order', async (route) => {
    const body = route.request().postDataJSON() as { customer_id: string, gender: string, designated: boolean, items: unknown[] }
    await route.fulfill({ json: await api(token, 'open_order', { customer_id: body.customer_id, gender: body.gender, designated: body.designated, items: body.items }) })
  })

  await loginOwner(page, '/cashier?open=walkin')
  const dialog = page.getByRole('dialog', { name: '开单', exact: true })
  const hint = dialog.getByTestId('open-order-appointment')
  const finder = dialog.getByRole('textbox', { name: '识别顾客' })
  await expect(finder).toBeFocused()
  await finder.fill(booked.name)
  await finder.press('Enter')
  await expect(hint).toContainText(`${clockAt(hours, 120)} 预约${staff.name}`)
  // 换成没约的人，提示跟着没有；换回来又有。
  await dialog.getByTestId('open-order-find-customer').click()
  await finder.fill(walkIn.name)
  await finder.press('Enter')
  await expect(dialog.getByTestId('open-order-customer')).toContainText(walkIn.name)
  await expect(hint).toHaveCount(0)
  await dialog.getByTestId('open-order-find-customer').click()
  await finder.fill(booked.name)
  await finder.press('Enter')

  await hint.getByRole('button', { name: '按预约开单', exact: true }).click()
  await expect(hint).toContainText('开单后预约自动完成')
  await expect(dialog.getByRole('combobox', { name: '项目1岗位1员工' })).toContainText(staff.name)
  // 点错了可以退回普通开单。
  await hint.getByRole('button', { name: '不按预约', exact: true }).click()
  await expect(hint).not.toContainText('记为完成')
  await hint.getByRole('button', { name: '按预约开单', exact: true }).click()

  const opened = page.waitForRequest(r => r.url().endsWith('/api/ops/open_appointment_order'))
  await dialog.getByRole('button', { name: '开单', exact: true }).click()
  expect((await opened).postDataJSON()).toMatchObject({
    appointment_id: 'booked', customer_id: booked.id, items: [{ item_id: item.id, staff: [{ slot: 1, staff_id: staff.id }] }]
  })
  await expect(page.getByText('已开单并关联预约').first()).toBeVisible()
})

// 到店开单时预约就完成了：挂着的单还开着写服务中，结了写已结账，撤了写单已撤（单的状态后端带在 order 上）。
test('完成的预约按挂着的单现在怎样写服务中、已结账或单已撤', async ({ page }) => {
  const { token, staff } = await seed()
  const { businessDate: today, hours } = await settings(token)
  const booking = (id: string, customerName: string, start: number, orderStatus: string) => mockAppointment(today, hours, {
    id, staff, customerName, start,
    extra: { status: 'completed', order_id: `order-${id}`, order: { id: `order-${id}`, status: orderStatus } }
  })
  await mockListAppointments(page, [booking('open', '在做顾客', 60, 'open'), booking('paid', '结了顾客', 150, 'paid'), booking('voided', '撤了顾客', 240, 'voided')])
  await loginOwner(page, '/bookings')
  await expect(entry(page, staff.id, '在做顾客')).toContainText('服务中')
  await expect(entry(page, staff.id, '结了顾客')).toContainText('已结账')
  await expect(entry(page, staff.id, '撤了顾客')).toContainText('单已撤')
  await expect(entry(page, staff.id, '结了顾客')).not.toContainText('服务中')
})

// 预约的发型师停用了、或者读不到在岗状态（没有轮牌查看权限）时不替他派人；只有一格的项目没读到岗位也照放。
test('预约到店开单：停用的发型师不填，读不到岗位时几格的项目不猜', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const [gone, here] = [await hire('发型师'), await hire('发型师')]
  await api(token, 'deactivate_staff', { staff_id: gone.id })
  const [first, second] = await Promise.all(['甲格', '乙格'].map(name => createPosition(token, `${name}${suffix}`)))
  const two = await createBookableItem(token, `两格项目${suffix}`, [{ position_id: first!.id, required: false }, { position_id: second!.id, required: false }])
  const one = await createBookableItem(token, `一格项目${suffix}`, [{ position_id: first!.id, required: false }])
  const customer = await createCustomer(token, `停用预约顾客${suffix}`, { phone: uniquePhone() })
  const { businessDate: today, hours } = await settings(token)
  const appointment = (id: string, person: { id: string, name: string }) => mockAppointment(today, hours, {
    id, staff: person, customer, duration: 120, items: [two, one], extra: { order: null }
  })
  const byID: Record<string, unknown> = { 'gone-1': appointment('gone-1', gone), 'here-1': appointment('here-1', here) }
  await page.route('**/api/ops/get_appointment', route => route.fulfill({ json: byID[(route.request().postDataJSON() as { id: string }).id] }))
  // 读不到在岗状态：和没有轮牌查看权限一样。
  await page.route('**/api/ops/get_staff_floor', route => route.fulfill({ status: 500, json: { title: 'down' } }))
  await loginOwner(page)
  const dialog = page.getByRole('dialog', { name: '开单', exact: true })

  // 等在岗状态读完（填人在它之后），再看停用的人没被填进去。
  const floorRead = page.waitForResponse(r => r.url().endsWith('/api/ops/get_staff_floor'))
  await page.goto('/cashier?open=appointment&appointment=gone-1')
  // 名字在选项和服务人员里各出现一次：选项勾上、服务人员那行也有了，才算带进来了。
  await expect(dialog.getByRole('checkbox', { name: one.name })).toBeChecked()
  await expect(dialog.getByRole('combobox', { name: '项目2岗位1员工' })).toBeVisible()
  await floorRead
  for (const name of ['项目1岗位1员工', '项目1岗位2员工', '项目2岗位1员工']) await expect(dialog.getByRole('combobox', { name })).not.toContainText(gone.name)
  await dismissDialog(page, dialog)

  await page.goto('/cashier?open=appointment&appointment=here-1')
  await expect(dialog.getByRole('combobox', { name: '项目2岗位1员工' })).toContainText(here.name)
  await expect(dialog.getByRole('combobox', { name: '项目1岗位1员工' })).not.toContainText(here.name)
  await expect(dialog.getByRole('combobox', { name: '项目1岗位2员工' })).not.toContainText(here.name)
})

test('预约详情读不出来时写明失败，重试后照常显示', async ({ page }) => {
  const { staff, customer, today, tomorrow } = await seedTomorrowBooked()
  await openBookingsDay(page, tomorrow, today)
  await page.route('**/api/ops/get_appointment', route => route.fulfill({ status: 404, contentType: 'application/problem+json', body: JSON.stringify({ status: 404, detail: 'not found' }) }))
  await entry(page, staff.id, customer.name).click()
  const detail = page.getByRole('dialog', { name: '预约详情', exact: true })
  await expect(detail.getByTestId('load-error')).toContainText('预约加载失败')
  await expect(page.getByText('记录不存在或已删除，请刷新').first()).toBeVisible()
  await page.unroute('**/api/ops/get_appointment')
  await detail.getByRole('button', { name: '重试', exact: true }).click()
  await expect(detail.locator('[data-detail-customer]')).toHaveText(customer.name)
})

test('整天没有预约时列出待回访的顾客，点一位带着他新建预约', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const customer = await createCustomer(token, `该来了${suffix}`, { phone: uniquePhone() })
  const { items } = await api(token, 'list_customer_overview', { customer_id: customer.id })
  const due = (id: string, name: string, extra: object) => ({ ...items[0], customer: { ...items[0].customer, id, name }, cycle_days: 30, days_since_last_visit: 52, overdue_days: 22, ...extra })
  await page.route('**/api/ops/list_customer_overview', route => route.fulfill({ json: { total: 3, items: [
    due(customer.id, customer.name, {}),
    due('00000000-0000-4000-8000-000000000001', '已经约了', { next_appointment: { id: customer.id, starts_at: '2030-01-01T10:00:00+08:00' } }),
    due('00000000-0000-4000-8000-000000000002', '连着补做', { cycle_days: 3 })
  ] } }))
  await mockListAppointments(page, [])
  await loginOwner(page, '/bookings')
  const list = page.getByTestId('booking-due')
  await expect(list.getByRole('listitem')).toHaveText([new RegExp(`${customer.name}.*52 天没来，平时 30 天一次`)])
  await expect(page.getByRole('link', { name: '全部待回访 3 位' })).toHaveAttribute('href', '/customers?segment=due')
  await list.getByRole('button', { name: new RegExp(customer.name) }).click()
  await expect(page.getByRole('dialog', { name: '新建预约', exact: true })).toContainText(customer.name)
})
