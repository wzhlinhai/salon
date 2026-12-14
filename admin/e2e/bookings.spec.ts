import { expect, test, type Locator, type Page } from '@playwright/test'
import { api, apiLogin, hire, login, navLabels, owner, uniquePhone, uniqueSuffix } from './helpers'
import { env } from './env'
import { addDays } from '../app/utils/datetime'

interface Hours { open: string, close: string }
interface Customer { id: string, name: string, phone: string }
interface Seeded {
  token: string
  staff: { id: string, name: string, account: string, password: string }
  item: { id: string, name: string }
  customer: Customer
  suffix: string
}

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

async function settings(token: string, date?: string) {
  const body = date ? { date } : {}
  const data = await api<{ business_date: string, settings: { key: string, value: unknown }[] }>(token, 'get_settings', body)
  const setting = data.settings.find(item => item.key === 'business_hours')
  return { businessDate: data.business_date, hours: setting?.value as Hours }
}

async function seed(): Promise<Seeded> {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const staff = await hire('发型师')
  const item = await api<{ id: string, name: string }>(token, 'create_item', {
    name: `预约项目${suffix}`,
    kind: 'service',
    price: '100.00',
    discountable: true,
    labor_fee_amount: null,
    labor_fee_percent: null,
    duration_minutes: 60,
    bookable: true,
    positions: [],
    level_prices: [],
    member_prices: []
  })
  const created = await api<{ customer: Customer }>(token, 'create_customer', { name: `预约顾客${suffix}`, phone: uniquePhone() })
  return { token, staff, item, customer: created.customer, suffix }
}

async function fillDay(page: Page, day: string) {
  const appointments = page.waitForResponse((response) => {
    if (!response.url().endsWith('/api/ops/list_appointments')) return false
    return (response.request().postDataJSON() as { from?: string }).from === day
  })
  const daySettings = page.waitForResponse((response) => {
    if (!response.url().endsWith('/api/ops/get_settings')) return false
    return (response.request().postDataJSON() as { date?: string }).date === day
  })
  // 页面第一次读完会把营业日写进框；先等它写好再填，不然填到一半被写进来的今天会和要填的日期接在一起。
  await expect(page.getByLabel('营业日')).not.toHaveValue('')
  await page.getByLabel('营业日').fill(day)
  await Promise.all([appointments, daySettings])
}

async function openSlot(page: Page, staffID: string, time: string, choice: '代约' | '私约占位') {
  await page.locator(`[data-slot-staff="${staffID}"][data-slot-time="${time}"]`).click()
  const chooser = page.getByRole('dialog', { name: '新增预约', exact: true })
  await chooser.getByRole('button', { name: choice, exact: true }).click()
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

async function apiBook(token: string, staffID: string, customerID: string, day: string, start: string, end: string) {
  return api<{ id: string }>(token, 'create_appointment', {
    customer_id: customerID,
    staff_id: staffID,
    starts_at: `${day}T${start}:00+08:00`,
    ends_at: `${day}T${end}:00+08:00`
  })
}

test('代约、改约、完成后显示全部状态变化', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const { hours } = await settings(seeded.token, tomorrow)
  const start = clockAt(hours, 60)
  const end = clockAt(hours, 120)
  const moved = clockAt(hours, 180)

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
  await fillDay(page, tomorrow)

  await openSlot(page, seeded.staff.id, start, '代约')
  const booking = page.getByRole('dialog', { name: '代约', exact: true })
  await expect(booking.getByRole('combobox', { name: '发型师', exact: true })).toContainText(seeded.staff.name)
  await expect(booking.getByLabel('开始时间', { exact: true })).toHaveValue(start)
  // 选填的结束时间打错了不能悄悄当成没填：不用等离开框就标红报错，点保存也不发请求。
  const endInput = booking.getByLabel('结束时间', { exact: true })
  await endInput.fill('25:00')
  await expect(booking.getByText('写成 14:30 这样的钟点')).toBeVisible()
  await expect(endInput).toHaveAttribute('aria-invalid', 'true')
  // 从这里一直数到下面保存成功：挡住时一次都不发，改对之后只发一次。
  let creates = 0
  page.on('request', (request) => {
    if (request.url().endsWith('/api/ops/create_appointment')) creates++
  })
  await booking.getByRole('button', { name: '约上', exact: true }).click()
  await expect(booking).toBeVisible()
  await expect(endInput).toHaveValue('25:00')
  await endInput.fill(end)
  await expect(booking.getByText('写成 14:30 这样的钟点')).toBeHidden()
  // 新建的项目不在常用胶囊里，要先搜出来；项目少到全摆出来时没有搜索框。
  const itemSearch = booking.getByLabel('搜索项目', { exact: true })
  if (await itemSearch.isVisible()) await itemSearch.fill(seeded.item.name)
  await booking.getByRole('checkbox', { name: seeded.item.name }).click()
  await expect(booking.getByRole('checkbox', { name: seeded.item.name })).toBeChecked()
  await booking.getByLabel('搜索顾客').fill(seeded.customer.name)
  await booking.getByRole('button', { name: '搜索', exact: true }).click()
  await booking.locator('[data-customer-results]').getByRole('button', { name: new RegExp(seeded.customer.name) }).click()
  const reload = page.waitForResponse((response) => {
    if (!response.url().endsWith('/api/ops/list_appointments')) return false
    return (response.request().postDataJSON() as { from?: string }).from === tomorrow
  })
  await booking.getByRole('button', { name: '约上', exact: true }).click()
  await expect(booking).not.toBeVisible()
  await reload
  expect(creates).toBe(1)

  const confirmedEntry = entry(page, seeded.staff.id, seeded.customer.name)
  await expect(confirmedEntry).toHaveAttribute('data-entry-status', 'confirmed')
  await expect(confirmedEntry).toContainText(seeded.item.name)
  // 列头：头像 + 姓名 + 当天没取消的预约数。
  await expect(page.locator(`[data-staff-column="${seeded.staff.id}"]`).getByTestId('booking-column-head')).toContainText(`${seeded.staff.name}1 约`)
  const detail = await openEntry(page, seeded.staff.id, seeded.customer.name)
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

  await page.keyboard.press('Escape')
  await expect(detail).not.toBeVisible()
  await expect(entry(page, seeded.staff.id, seeded.customer.name)).toHaveAttribute('data-entry-status', 'completed')
})

test('完成预约时列出这位顾客当天已结的单，只有一张时先选上，完成后关联', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const { hours } = await settings(seeded.token, tomorrow)
  await apiBook(seeded.token, seeded.staff.id, seeded.customer.id, tomorrow, clockAt(hours, 60), clockAt(hours, 120))
  const order = await api<{ id: string, net: string }>(seeded.token, 'open_order', {
    customer_id: seeded.customer.id,
    gender: 'female',
    designated: false,
    items: [{ item_id: seeded.item.id, staff: [] }]
  })
  await api(seeded.token, 'checkout_orders', { orders: [{ order_id: order.id, payments: [{ method: 'cash', amount: order.net }] }] })

  // 预约不能约过去的时段，单又只能结在今天：约在明天，读单时先核对问的是预约那天，再换成今天去读真单。
  const asked: unknown[] = []
  await page.route('**/api/ops/list_orders', async (route) => {
    const body = route.request().postDataJSON() as { business_date?: string }
    asked.push(body)
    await route.continue({ postData: JSON.stringify({ ...body, business_date: today.businessDate }) })
  })
  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await fillDay(page, tomorrow)
  const detail = await openEntry(page, seeded.staff.id, seeded.customer.name)
  await detail.getByRole('button', { name: '完成', exact: true }).click()
  const complete = page.getByRole('dialog', { name: '完成预约', exact: true })
  const choice = complete.getByTestId('complete-orders').getByRole('button')
  await expect(choice).toHaveCount(1)
  await expect(choice).toContainText(seeded.item.name)
  await expect(choice).toHaveAttribute('aria-pressed', 'true')
  expect(asked).toContainEqual({ customer_id: seeded.customer.id, business_date: tomorrow, status: 'paid' })
  const saved = page.waitForRequest(r => r.url().endsWith('/api/ops/complete_appointment'))
  await complete.getByRole('button', { name: '完成预约', exact: true }).click()
  expect((await saved).postDataJSON()).toMatchObject({ order_id: order.id })
  await expect(complete).not.toBeVisible()
  // 关联的单已经结了，收银单一行写已结账（设计审查 P1-9 起按单现在的状态写）。
  await expect(detail.locator('dd').filter({ hasText: '已结账' })).toBeVisible()
})

test('时段冲突时显示后端提示', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const { hours } = await settings(seeded.token, tomorrow)
  const firstStart = clockAt(hours, 60)
  const firstEnd = clockAt(hours, 120)
  const secondStart = clockAt(hours, 30)
  const secondEnd = clockAt(hours, 90)
  const existing = await apiBook(seeded.token, seeded.staff.id, seeded.customer.id, tomorrow, firstStart, firstEnd)

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
  await fillDay(page, tomorrow)

  await openSlot(page, seeded.staff.id, secondStart, '代约')
  const booking = page.getByRole('dialog', { name: '代约', exact: true })
  await booking.getByLabel('结束时间', { exact: true }).fill(secondEnd)
  await booking.getByLabel('姓名', { exact: true }).fill(`冲突顾客${seeded.suffix}`)
  await booking.getByLabel('手机号', { exact: true }).fill(uniquePhone())
  await booking.getByRole('button', { name: '约上', exact: true }).click()

  await expect(page.getByText(`该时段已有预约或占位：${existing.id}`, { exact: true })).toBeVisible()
  await expect(booking).toBeVisible()
})

test('取消原因选其他必须填写说明，取消后保留记录并隐藏操作', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const { hours } = await settings(seeded.token, tomorrow)
  const start = clockAt(hours, 60)
  const end = clockAt(hours, 120)
  await apiBook(seeded.token, seeded.staff.id, seeded.customer.id, tomorrow, start, end)
  const note = `顾客临时有事${seeded.suffix}`

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
  await fillDay(page, tomorrow)

  const detail = await openEntry(page, seeded.staff.id, seeded.customer.name)
  await detail.getByRole('button', { name: '取消', exact: true }).click()
  const cancel = page.getByRole('dialog', { name: '取消预约', exact: true })
  await cancel.getByRole('combobox', { name: '取消原因', exact: true }).click()
  await page.getByRole('option', { name: '其他', exact: true }).click()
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

  await page.keyboard.press('Escape')
  await expect(detail).not.toBeVisible()
  await expect(entry(page, seeded.staff.id, seeded.customer.name)).toHaveCount(0)
  await page.getByRole('switch', { name: '显示已取消' }).click()
  await expect(entry(page, seeded.staff.id, seeded.customer.name)).toHaveAttribute('data-entry-status', 'cancelled')
})

test('私约占位可以新增和取消', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const { hours } = await settings(seeded.token, tomorrow)
  const start = clockAt(hours, 180)
  const end = clockAt(hours, 240)

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
  await fillDay(page, tomorrow)

  await openSlot(page, seeded.staff.id, start, '私约占位')
  const block = page.getByRole('dialog', { name: '私约占位', exact: true })
  await expect(block.getByRole('combobox', { name: '员工', exact: true })).toContainText(seeded.staff.name)
  await expect(block.getByLabel('开始时间', { exact: true })).toHaveValue(start)
  await block.getByLabel('结束时间', { exact: true }).fill(end)
  await block.getByLabel('备注', { exact: true }).fill(`私事${seeded.suffix}`)
  const reload = page.waitForResponse((response) => {
    if (!response.url().endsWith('/api/ops/list_appointments')) return false
    return (response.request().postDataJSON() as { from?: string }).from === tomorrow
  })
  await block.getByRole('button', { name: '占住', exact: true }).click()
  await expect(block).not.toBeVisible()
  await reload

  // 私约占位不算预约数。
  await expect(page.locator(`[data-staff-column="${seeded.staff.id}"]`).getByTestId('booking-column-head')).toContainText(`${seeded.staff.name}0 约`)
  const detail = await openEntry(page, seeded.staff.id, '私约占位')
  await expect(detail.locator('[data-appointment-detail]')).toHaveAttribute('data-detail-status', 'confirmed')
  await detail.getByRole('button', { name: '取消占位', exact: true }).click()
  await expect(detail.locator('[data-appointment-detail]')).toHaveAttribute('data-detail-status', 'cancelled')
  await expect(detail.locator('[data-event-kind="create"]')).toHaveCount(1)
  await expect(detail.locator('[data-event-kind="cancel"]')).toHaveCount(1)

  await page.keyboard.press('Escape')
  await expect(detail).not.toBeVisible()
  await expect(entry(page, seeded.staff.id, '私约占位')).toHaveCount(0)
  await page.getByRole('switch', { name: '显示已取消' }).click()
  await expect(entry(page, seeded.staff.id, '私约占位')).toHaveAttribute('data-entry-status', 'cancelled')
})

test('已停用员工的列不能新增预约', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const { hours } = await settings(seeded.token, tomorrow)
  await apiBook(seeded.token, seeded.staff.id, seeded.customer.id, tomorrow, clockAt(hours, 60), clockAt(hours, 120))
  await api(seeded.token, 'deactivate_staff', { staff_id: seeded.staff.id })

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
  await fillDay(page, tomorrow)

  const column = page.locator(`[data-staff-column="${seeded.staff.id}"]`)
  await expect(column).toContainText(`${seeded.staff.name}（已停用）`)
  await expect(column.locator('[data-slot-staff]')).toHaveCount(0)
  await expect(entry(page, seeded.staff.id, seeded.customer.name)).toBeVisible()
})

test('重新打开代约窗口丢弃上一次顾客搜索的迟到结果', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const { hours } = await settings(seeded.token, tomorrow)
  const start = clockAt(hours, 60)

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
  await fillDay(page, tomorrow)

  await openSlot(page, seeded.staff.id, start, '代约')
  const first = page.getByRole('dialog', { name: '代约', exact: true })
  await first.getByLabel('搜索顾客').fill(seeded.customer.name)

  let release!: () => void
  let started!: () => void
  let finished!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  const staleDone = new Promise<void>((resolve) => {
    finished = resolve
  })
  let held = false
  await page.route('**/api/ops/search_customers', async (route) => {
    if (held) {
      await route.continue()
      return
    }
    held = true
    const response = await route.fetch()
    started()
    await blocked
    await route.fulfill({ response })
    finished()
  })

  await first.getByRole('button', { name: '搜索', exact: true }).click()
  await pending
  await page.keyboard.press('Escape')
  await expect(first).not.toBeVisible()

  await openSlot(page, seeded.staff.id, start, '代约')
  const second = page.getByRole('dialog', { name: '代约', exact: true })
  await expect(second).toBeVisible()
  release()
  await staleDone
  // eslint-disable-next-line no-restricted-syntax -- 旧搜索被丢弃时没有可观察的 DOM 变化；等响应回调执行后再断言新窗口没有结果。
  await page.waitForTimeout(500)
  await expect(second.locator('[data-customer-results]')).toHaveCount(0)
})

test('代约窗口改了搜索词，上一次搜到的顾客跟着清掉', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const { hours } = await settings(seeded.token, tomorrow)

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
  await fillDay(page, tomorrow)

  await openSlot(page, seeded.staff.id, clockAt(hours, 60), '代约')
  const booking = page.getByRole('dialog', { name: '代约', exact: true })
  await booking.getByLabel('搜索顾客').fill(seeded.customer.name)
  await booking.getByRole('button', { name: '搜索', exact: true }).click()
  await expect(booking.locator('[data-customer-results]')).toContainText(seeded.customer.name)
  // 改了搜索词还没搜：旧结果不留着，免得点到上一个词搜出来的人（外部审查报的问题）。
  await booking.getByLabel('搜索顾客').fill(`别人${seeded.suffix}`)
  await expect(booking.locator('[data-customer-results]')).toHaveCount(0)
})

test.describe('触屏', () => {
  test.use({ hasTouch: true })

  test('触屏上点短预约下面那格空档是新增预约，不会打开上一张', async ({ page }) => {
    const seeded = await seed()
    const today = await settings(seeded.token)
    const tomorrow = addDays(today.businessDate, 1)
    const { hours } = await settings(seeded.token, tomorrow)
    const start = clockAt(hours, 60)
    const end = clockAt(hours, 75)
    await apiBook(seeded.token, seeded.staff.id, seeded.customer.id, tomorrow, start, end)

    await login(page, owner.account, owner.password)
    await page.goto('/bookings')
    // 这条测的是触屏样式（按钮至少 44px 高）下的预约表。
    expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)
    await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
    await fillDay(page, tomorrow)

    // 15 分钟的预约块只占一格（24px），不被撑高盖住下一格（外部审查报的问题）。
    const block = entry(page, seeded.staff.id, seeded.customer.name)
    await expect(block).toBeVisible()
    expect((await block.boundingBox())!.height).toBeLessThan(24)
    await page.locator(`[data-slot-staff="${seeded.staff.id}"][data-slot-time="${end}"]`).tap()
    await expect(page.getByRole('dialog', { name: '新增预约', exact: true })).toBeVisible()
    await expect(page.getByRole('dialog', { name: '预约详情', exact: true })).toHaveCount(0)
  })
})

// 过时没到要过去的时间，后端不让约过去的时段：固定浏览器时钟，预约列表用假数据，只测页头怎么数、块怎么写。
test('今天的页头写约了几位、几位没到；过时没到的写打个电话，过了 90 分钟不再提醒；现在的时间标在左栏', async ({ page }) => {
  const seeded = await seed()
  const { businessDate: today, hours } = await settings(seeded.token)
  const at = (offset: number) => `${today}T${clockAt(hours, offset)}:00+08:00`
  await page.clock.install({ time: new Date(at(200)) })
  const staff = { id: seeded.staff.id, name: seeded.staff.name }
  const booking = (id: string, name: string, start: number, extra: Record<string, unknown> = {}) => ({
    id,
    kind: 'appointment',
    status: 'confirmed',
    customer: { id: `c-${id}`, name, phone: null, phone_masked: true },
    staff,
    items: [{ item_id: seeded.item.id, name: seeded.item.name, duration_minutes: 60, position: 1 }],
    starts_at: at(start),
    ends_at: at(start + 60),
    order_id: null,
    note: null,
    events: [],
    created_at: at(0),
    created_by: { id: staff.id, kind: 'staff', name: staff.name },
    ...extra
  })
  await page.route('**/api/ops/list_appointments', route => route.fulfill({ json: {
    entries: [
      booking('stale', '早约顾客', 60),
      booking('serving', '在做顾客', 150, { order_id: 'order-1' }),
      booking('late', '迟到顾客', 170),
      booking('soon', '稍后顾客', 260, { status: 'pending' }),
      booking('gone', '取消顾客', 230, { status: 'cancelled' }),
      booking('block', '', 300, { kind: 'block', customer: null, items: [], note: '私事' })
    ],
    walk_ins: []
  } }))

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(page.getByTestId('booking-day-summary')).toHaveText(/4 个预约\s*1 位未到店/)
  await expect(entry(page, staff.id, '迟到顾客')).toContainText('需联系')
  await expect(entry(page, staff.id, '迟到顾客')).toContainText('超时 30 分钟未到店')
  await expect(entry(page, staff.id, '早约顾客')).not.toContainText('需联系')
  await expect(entry(page, staff.id, '在做顾客')).toContainText('服务中')
  await expect(page.getByTestId('booking-now')).toHaveText(clockAt(hours, 200))
})

test('员工列多到要横着滚时，时间栏钉在左边', async ({ page }) => {
  await seed()
  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  const grid = page.locator('[data-booking-grid]')
  const axis = page.getByTestId('booking-time-axis')
  await expect(axis).toBeVisible()
  // 把看板压到比「时间栏 + 一列员工」（56 + 160）还窄，库里只有一个员工也要横着滚。
  await grid.evaluate((el) => {
    el.style.width = '200px'
  })
  await expect.poll(() => grid.evaluate(el => el.scrollWidth > el.clientWidth)).toBe(true)
  await grid.evaluate((el) => {
    el.scrollLeft = el.scrollWidth
  })
  await expect.poll(() => grid.evaluate(el => el.scrollLeft)).toBeGreaterThan(0)
  const gridBox = (await grid.boundingBox())!
  const axisBox = (await axis.boundingBox())!
  expect(Math.abs(axisBox.x - gridBox.x)).toBeLessThan(2)
})

test('未来已确认预约不显示记爽约', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const { hours } = await settings(seeded.token, tomorrow)
  const start = clockAt(hours, 60)
  const end = clockAt(hours, 120)
  await apiBook(seeded.token, seeded.staff.id, seeded.customer.id, tomorrow, start, end)

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
  await fillDay(page, tomorrow)

  const detail = await openEntry(page, seeded.staff.id, seeded.customer.name)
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
  await login(page, staff.account, staff.password)
  await page.goto('/bookings')
  await fillDay(page, tomorrow)
  const column = page.locator('[data-staff-column]')
  await expect(column).toHaveCount(1)
  await expect(column).toHaveAttribute('data-staff-column', staff.id)
  await expect(page.getByTestId('booking-day-summary')).toHaveText('我这天没有预约')
  await expect(page.getByTestId('booking-day-empty')).toContainText('我这天还没有预约')

  await page.getByRole('button', { name: '新建预约' }).click()
  const booking = page.getByRole('dialog', { name: '代约', exact: true })
  await expect(booking).toContainText(staff.name)
  await expect(booking.getByRole('combobox', { name: '发型师' })).toHaveCount(0)
  const name = `本人预约${suffix}`
  await booking.getByLabel('姓名', { exact: true }).fill(name)
  await booking.getByLabel('手机号', { exact: true }).fill(uniquePhone())
  await booking.getByRole('button', { name: '约上' }).click()
  await expect(entry(page, staff.id, name)).toHaveAttribute('data-entry-status', 'confirmed')
  await expect(page.getByTestId('booking-day-summary')).toHaveText('我有 1 个预约')

  await openSlot(page, staff.id, clockAt(hours, 180), '私约占位')
  const block = page.getByRole('dialog', { name: '私约占位', exact: true })
  await expect(block).toContainText(staff.name)
  await expect(block.getByRole('combobox', { name: '员工' })).toHaveCount(0)
  await block.getByRole('button', { name: '占住' }).click()
  await expect(entry(page, staff.id, '私约占位')).toHaveAttribute('data-entry-status', 'confirmed')

  const detail = await openEntry(page, staff.id, name)
  await detail.getByRole('button', { name: '改约', exact: true }).click()
  const move = page.getByRole('dialog', { name: '改约预约', exact: true })
  await expect(move).toContainText(staff.name)
  await expect(move.getByRole('combobox', { name: '发型师' })).toHaveCount(0)
  await move.getByLabel('开始时间', { exact: true }).fill(clockAt(hours, 300))
  await move.getByRole('button', { name: '改约', exact: true }).click()
  await expect(detail.locator('[data-event-kind="reschedule"]')).toHaveCount(1)
})

test('前台仍能在预约看板上给其他员工代约', async ({ page }) => {
  const front = await hire('前台')
  const { token, staff, suffix } = await seed()
  const tomorrow = addDays((await settings(token)).businessDate, 1)
  const { hours } = await settings(token, tomorrow)

  await login(page, front.account, front.password)
  await page.goto('/bookings')
  await fillDay(page, tomorrow)
  await expect(page.locator(`[data-staff-column="${front.id}"]`)).toHaveCount(1)
  await openSlot(page, staff.id, clockAt(hours, 60), '代约')
  const booking = page.getByRole('dialog', { name: '代约', exact: true })
  await expect(booking.getByRole('combobox', { name: '发型师' })).toContainText(staff.name)
  const name = `前台代约${suffix}`
  await booking.getByLabel('姓名', { exact: true }).fill(name)
  await booking.getByLabel('手机号', { exact: true }).fill(uniquePhone())
  await booking.getByRole('button', { name: '约上' }).click()
  await expect(entry(page, staff.id, name)).toHaveAttribute('data-entry-status', 'confirmed')
})

test('没有预约管理权限的员工看不到入口并进入无权限页', async ({ page }) => {
  const assistant = await hire('助理')
  await login(page, assistant.account, assistant.password)
  expect(await navLabels(page)).not.toContain('预约')
  await page.goto('/bookings')
  await expect(page).toHaveURL('/forbidden')
})

test('切换营业日丢弃过期的预约列表', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const dayAfter = addDays(today.businessDate, 2)
  const { hours: tomorrowHours } = await settings(seeded.token, tomorrow)
  const { hours: dayAfterHours } = await settings(seeded.token, dayAfter)
  const firstStart = clockAt(tomorrowHours, 60)
  const secondStart = clockAt(dayAfterHours, 120)
  const firstCustomer = { name: `过期顾客${seeded.suffix}`, id: seeded.customer.id }
  const second = await api<{ customer: Customer }>(seeded.token, 'create_customer', { name: `当日顾客${seeded.suffix}`, phone: uniquePhone() })
  await apiBook(seeded.token, seeded.staff.id, firstCustomer.id, tomorrow, firstStart, clockAt(tomorrowHours, 120))
  await apiBook(seeded.token, seeded.staff.id, second.customer.id, dayAfter, secondStart, clockAt(dayAfterHours, 150))

  await login(page, owner.account, owner.password)
  let release!: () => void
  let started!: () => void
  let finished!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  const staleDone = new Promise<void>((resolve) => {
    finished = resolve
  })
  let held = false
  await page.route('**/api/ops/list_appointments', async (route) => {
    const body = route.request().postDataJSON() as { from?: string }
    if (!held && body.from === tomorrow) {
      held = true
      const response = await route.fetch()
      started()
      await blocked
      await route.fulfill({ response })
      finished()
      return
    }
    await route.continue()
  })

  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
  await page.getByLabel('营业日').fill(tomorrow)
  await pending
  await fillDay(page, dayAfter)
  await expect(entry(page, seeded.staff.id, second.customer.name)).toBeVisible()
  release()
  await staleDone
  // eslint-disable-next-line no-restricted-syntax -- 旧响应被丢弃时没有可观察的 DOM 变化；等响应回调执行后再断言它没有覆盖当天列表。
  await page.waitForTimeout(500)
  await expect(entry(page, seeded.staff.id, firstCustomer.name)).toHaveCount(0)
  await expect(entry(page, seeded.staff.id, second.customer.name)).toBeVisible()
})

test('详情窗口丢弃切换到另一条预约后的旧响应', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const { hours } = await settings(seeded.token, tomorrow)
  const firstStart = clockAt(hours, 60)
  const secondStart = clockAt(hours, 180)
  const first = await apiBook(seeded.token, seeded.staff.id, seeded.customer.id, tomorrow, firstStart, clockAt(hours, 120))
  const secondCustomer = await api<{ customer: Customer }>(seeded.token, 'create_customer', { name: `另一顾客${seeded.suffix}`, phone: uniquePhone() })
  const second = await apiBook(seeded.token, seeded.staff.id, secondCustomer.customer.id, tomorrow, secondStart, clockAt(hours, 240))

  await login(page, owner.account, owner.password)
  let release!: () => void
  let started!: () => void
  let finished!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  const staleDone = new Promise<void>((resolve) => {
    finished = resolve
  })
  let held = false
  await page.route('**/api/ops/get_appointment', async (route) => {
    const body = route.request().postDataJSON() as { id?: string }
    if (!held && body.id === first.id) {
      held = true
      const response = await route.fetch()
      started()
      await blocked
      await route.fulfill({ response })
      finished()
      return
    }
    await route.continue()
  })

  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
  await fillDay(page, tomorrow)

  await entry(page, seeded.staff.id, seeded.customer.name).click()
  const dialog = page.getByRole('dialog', { name: '预约详情', exact: true })
  await pending
  await page.keyboard.press('Escape')
  await expect(dialog).not.toBeVisible()

  await entry(page, seeded.staff.id, secondCustomer.customer.name).click()
  await expect(dialog.locator('[data-detail-customer]')).toHaveText(secondCustomer.customer.name)
  release()
  await staleDone
  // eslint-disable-next-line no-restricted-syntax -- 旧详情被丢弃时没有可观察的 DOM 变化；等响应回调执行后再断言窗口仍是另一条预约。
  await page.waitForTimeout(500)
  await expect(dialog.locator('[data-detail-customer]')).toHaveText(secondCustomer.customer.name)
  await expect(dialog.locator('[data-appointment-detail]')).toHaveAttribute('data-detail-id', second.id)
  // 详情里点顾客名弹小卡片，看上次做了什么。
  await dialog.locator('[data-detail-customer]').click()
  await expect(page.getByTestId('customer-peek')).toContainText(secondCustomer.customer.name)
})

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

async function customerApi<T = unknown>(token: string, op: string, body: object): Promise<T> {
  const response = await fetch(`${env.baseURL}/api/ops/${op}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Authorization': `Bearer ${token}` },
    body: JSON.stringify(body)
  })
  if (!response.ok) throw new Error(`${op}: ${response.status} ${await response.text()}`)
  return response.json() as Promise<T>
}

test('顾客自助预约显示顾客创建人并可确认', async ({ page }) => {
  const seeded = await seed()
  const today = await settings(seeded.token)
  const tomorrow = addDays(today.businessDate, 1)
  const { hours } = await settings(seeded.token, tomorrow)
  const start = clockAt(hours, 60)
  await selfBookable(seeded.token, seeded.staff.id)
  const store = await api<{ id: string }>(seeded.token, 'get_store', {})
  const customerToken = await customerLogin(store.id, `e2e-${seeded.suffix}`, seeded.customer.phone)
  await customerApi(customerToken, 'book_appointment', {
    staff_id: seeded.staff.id,
    starts_at: `${tomorrow}T${start}:00+08:00`,
    item_ids: [seeded.item.id]
  })

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(page.getByLabel('营业日')).toHaveValue(today.businessDate)
  await fillDay(page, tomorrow)
  const entryRow = entry(page, seeded.staff.id, seeded.customer.name)
  await expect(entryRow).toHaveAttribute('data-entry-status', 'pending')

  const dialog = await openEntry(page, seeded.staff.id, seeded.customer.name)
  await expect(dialog.locator('[data-detail-created-by]')).toHaveAttribute('data-actor-kind', 'customer')
  await expect(dialog.locator('[data-detail-created-by]')).toContainText(`顾客 ${seeded.customer.name}`)
  await expect(dialog.locator('[data-event-actor]')).toHaveAttribute('data-actor-kind', 'customer')
  await expect(dialog.locator('[data-event-actor]')).toContainText(`顾客 ${seeded.customer.name}`)
  await dialog.getByRole('button', { name: '确认', exact: true }).click()
  await expect(dialog.locator('[data-appointment-detail]')).toHaveAttribute('data-detail-status', 'confirmed')
})

test('换一天读失败时原地给重试，不留着前一天的预约', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const today = await settings(token)
  const tomorrow = addDays(today.businessDate, 1)
  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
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
  await page.getByLabel('营业日').fill(tomorrow)
  const error = page.getByTestId('load-error')
  await expect(error).toContainText('当日预约加载失败')
  await expect(page.locator('[data-booking-grid]')).toHaveCount(0)
  await expect(page.getByTestId('booking-day-summary')).not.toContainText('没有预约')
  await error.getByRole('button', { name: '重试', exact: true }).click()
  await expect(page.locator('[data-booking-grid]')).toBeVisible()
  await expect(error).toHaveCount(0)
})

// #626：没预约直接到店开了单，预约网格上这位员工那一列画出占用，点开去收银这张单。
test('到店开的单在做的人那一列画成占用，点开去收银', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const staff = await hire('发型师')
  const position = await api<{ id: string }>(token, 'create_position', { name: `占用岗位${suffix}` })
  const item = await api<{ id: string, name: string }>(token, 'create_item', {
    name: `占用项目${suffix}`,
    kind: 'service',
    price: '100.00',
    discountable: true,
    labor_fee_amount: null,
    labor_fee_percent: null,
    duration_minutes: 60,
    bookable: true,
    positions: [{ position_id: position.id, required: true }],
    level_prices: [],
    member_prices: []
  })
  const customer = await api<{ customer: { id: string, name: string } }>(token, 'create_customer', { name: `到店顾客${suffix}`, phone: uniquePhone() })
  const order = await api<{ id: string }>(token, 'open_order', {
    customer_id: customer.customer.id, gender: 'female', designated: false,
    items: [{ item_id: item.id, staff: [{ slot: 1, staff_id: staff.id }] }]
  })

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  const walk = page.locator(`[data-staff-column="${staff.id}"] [data-walkin="${order.id}"]`)
  await expect(walk).toContainText(customer.customer.name)
  await expect(walk).toContainText('到店 · 服务中')
  await walk.click()
  await expect(page).toHaveURL(/\/cashier$/)
  await expect(page.getByTestId('selected-order')).toContainText(item.name)
})

// 设计审查 P1-7：时间重叠的块并排画，两个名字都完整露出来；不和别的重叠的块仍占整列。
// 后端不让两个约重叠，最常见的重叠是到店开的单压住了后面的约，这里用假数据摆出来。
test('时间重叠的预约和到店的单并排画，名字都看得全', async ({ page }) => {
  const seeded = await seed()
  const { businessDate: today, hours } = await settings(seeded.token)
  const at = (offset: number) => `${today}T${clockAt(hours, offset)}:00+08:00`
  const staff = { id: seeded.staff.id, name: seeded.staff.name }
  const booking = (id: string, name: string, start: number, minutes: number) => ({
    id, kind: 'appointment', status: 'confirmed', customer: { id: `c-${id}`, name, phone: null, phone_masked: true }, staff,
    items: [], starts_at: at(start), ends_at: at(start + minutes), order_id: null, note: null, events: [],
    created_at: at(0), created_by: { id: staff.id, kind: 'staff', name: staff.name }
  })
  // 名字取得长：库里员工少时每列更宽，短名字在并排的道里也一行放得下，就验不到换行。
  const longName = '欧阳黄梓涵慕容雪儿小姐姐好'
  const walkName = '司马王女士长名字也很长的人'
  await page.route('**/api/ops/list_appointments', route => route.fulfill({ json: {
    entries: [booking('clash', longName, 60, 120), booking('alone', '李一', 240, 60)],
    walk_ins: [{ order_id: 'order-1', staff, starts_at: at(90), ends_at: at(210), customer: { id: 'c-walk', name: walkName, phone: null, phone_masked: true }, conflicts: [] }]
  } }))

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  const clash = entry(page, staff.id, longName)
  const walk = page.locator(`[data-staff-column="${staff.id}"] [data-walkin="order-1"]`)
  const alone = entry(page, staff.id, '李一')
  await expect(walk).toContainText(walkName)
  // 量块到它定位用的那一格（不含列的左边框）：左右留白各 4px，并排的块之间也是 4px。
  const gaps = (box: Locator) => box.evaluate((el) => {
    // 定位用的格子自己没有边框，直接量它的外框；clientWidth 会取整到整数像素，列宽带 .5 时右边会量成 4.5。
    const inner = (el.offsetParent as HTMLElement).getBoundingClientRect()
    const rect = el.getBoundingClientRect()
    return { left: rect.left - inner.left, right: inner.right - rect.right, x: rect.left, end: rect.right, width: rect.width }
  })
  const [a, b, c] = await Promise.all([gaps(clash), gaps(walk), gaps(alone)])
  expect(a.left).toBeCloseTo(4, 0)
  expect(b.right).toBeCloseTo(4, 0)
  expect(b.x - a.end).toBeCloseTo(4, 0)
  // 单独的那块仍占整列，比并排的宽得多。
  expect(c.width).toBeGreaterThan(a.width * 1.5)
  // 并排时名字换行写全：不截断、至少两行，也不被块的下沿裁掉。
  for (const box of [clash, walk]) {
    const name = box.locator('span').first()
    const got = await name.evaluate((el) => {
      const block = el.parentElement!.closest('[data-walkin], [data-entry]')!.getBoundingClientRect()
      const rect = el.getBoundingClientRect()
      return { fits: el.scrollWidth <= el.clientWidth, lines: rect.height / parseFloat(getComputedStyle(el).lineHeight), inside: rect.bottom <= block.bottom + 0.5 }
    })
    expect(got).toEqual({ fits: true, lines: expect.any(Number), inside: true })
    expect(got.lines).toBeGreaterThanOrEqual(1.9)
  }
})

// 设计审查 P1-8：平板横放（1024×768）时预约页收起侧栏，这天有约、有单的人排在前面，首屏至少看到其中四位；
// 取消了的约不算有约。离开工作台页侧栏放回展开。
test('平板横放：预约页收起侧栏，有约的人排前面，一屏看得到四位', async ({ page }) => {
  const seeded = await seed()
  while ((await api<{ staff: { active: boolean }[] }>(seeded.token, 'list_staff_options', {})).staff.filter(person => person.active).length < 7) await hire('发型师')
  const { staff } = await api<{ staff: { id: string, name: string, active: boolean }[] }>(seeded.token, 'list_staff_options', {})
  const active = staff.filter(person => person.active)
  // 编号排在最后的四位有约：照原来的顺序它们在最右边，平板上一屏看不到。
  const booked = active.slice(-4)
  const { businessDate: today, hours } = await settings(seeded.token)
  const at = (offset: number) => `${today}T${clockAt(hours, offset)}:00+08:00`
  const booking = (id: string, person: { id: string, name: string }, status = 'confirmed') => ({
    id, kind: 'appointment', status, customer: { id: `c-${id}`, name: `顾客${id}`, phone: null, phone_masked: true }, staff: { id: person.id, name: person.name },
    items: [], starts_at: at(60), ends_at: at(120), order_id: null, note: null, events: [],
    created_at: at(0), created_by: { id: person.id, kind: 'staff', name: person.name }
  })
  await page.route('**/api/ops/list_appointments', route => route.fulfill({ json: {
    entries: [...booked.slice(0, 3).map((person, index) => booking(`b${index}`, person)), booking('gone', active[0]!, 'cancelled')],
    walk_ins: [{ order_id: 'order-1', staff: { id: booked[3]!.id, name: booked[3]!.name }, starts_at: at(30), ends_at: at(90), customer: null, conflicts: [] }]
  } }))

  await page.setViewportSize({ width: 1024, height: 768 })
  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(page.getByRole('button', { name: '展开侧栏' })).toBeVisible()
  const columns = page.locator('[data-staff-column]')
  await expect(columns.first()).toHaveAttribute('data-staff-column', booked[0]!.id)
  const ids = await columns.evaluateAll(els => els.map(el => el.getAttribute('data-staff-column')))
  expect(ids.slice(0, 4)).toEqual(booked.map(person => person.id))
  // 首屏看得到：四列的右边都在预约格子看得见的范围里。
  const gridRight = await page.locator('[data-booking-grid]').evaluate(el => el.getBoundingClientRect().left + el.clientWidth)
  for (let index = 0; index < 4; index++) {
    const box = await columns.nth(index).boundingBox()
    expect(box!.x + box!.width).toBeLessThanOrEqual(gridRight)
  }

  // 离开工作台页放回展开：站内换页、刷新、退出再登录三条路都一样。
  const expanded = page.getByRole('button', { name: '收起侧栏' })
  const collapsed = page.getByRole('button', { name: '展开侧栏' })
  await page.mouse.move(4, 200)
  await page.locator('[data-testid="sidebar-nav"] a[href="/customers"]').click()
  await expect(page).toHaveURL(/\/customers$/)
  await expect(expanded).toBeVisible()
  await page.goto('/bookings')
  await expect(collapsed).toBeVisible()
  await page.goto('/customers')
  await expect(expanded).toBeVisible()
  await page.goto('/bookings')
  await expect(collapsed).toBeVisible()
  await login(page, owner.account, owner.password)
  await expect(expanded).toBeVisible()
  await expect(collapsed).toHaveCount(0)

  // 自己手动收起的，进出工作台页都不去展开。
  await expanded.click()
  await expect(collapsed).toBeVisible()
  await page.goto('/bookings')
  await expect(page.locator('[data-booking-grid]')).toBeVisible()
  expect(await page.evaluate(() => localStorage.getItem('sidebar-auto-collapsed'))).toBeNull()
  await page.goto('/customers')
  await expect(collapsed).toBeVisible()
})

// 设计审查 P1-9：顾客到店，预约详情里点「到店开单」，顾客、项目、发型师带进开单弹窗，开好单这条预约就标完成并挂上这张单；
// 回到预约页，这条预约画成正在做，详情里能直接去收银。后端不让约过去的时段，今天的预约用假数据摆，开单是真的。
test('预约到店开单：顾客、项目和发型师带过去，开好单挂回预约，预约页写服务中', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const [staff, helper] = [await hire('发型师'), await hire('助理')]
  const [assist, stylist, other] = await Promise.all(['助理', '主剪', '洗护'].map(name => api<{ id: string }>(token, 'create_position', { name: `${name}${suffix}` })))
  await api(token, 'update_staff', { staff_id: staff.id, name: staff.name, number: staff.name.slice('发型师'.length), position_id: stylist!.id })
  const item = (name: string, positions: { position_id: string, required: boolean }[]) => api<{ id: string, name: string }>(token, 'create_item', {
    name: `${name}${suffix}`, kind: 'service', price: '100.00', discountable: true, labor_fee_amount: null, labor_fee_percent: null,
    duration_minutes: 60, bookable: true, positions, level_prices: [], member_prices: []
  })
  // 剪发：第一格是助理、第二格是主剪，都不必填，发型师是主剪，应该放进第二格而不是第一格；护理只有一格洗护，对不上岗位就放这个必填格。
  const cut = await item('到店剪发', [{ position_id: assist!.id, required: false }, { position_id: stylist!.id, required: false }])
  const care = await item('到店护理', [{ position_id: other!.id, required: true }])
  const created = await api<{ customer: { id: string, name: string, phone: string } }>(token, 'create_customer', { name: `到店预约顾客${suffix}`, phone: uniquePhone() })
  const customer = created.customer
  const { businessDate: today, hours } = await settings(token)
  const at = (offset: number) => `${today}T${clockAt(hours, offset)}:00+08:00`
  const appointment = (id: string, status: string, orderID: string | null = null) => ({
    id, kind: 'appointment', status, customer: { id: customer.id, name: customer.name, phone: null, phone_masked: true },
    staff: { id: staff.id, name: staff.name },
    items: [{ item_id: cut.id, name: cut.name, duration_minutes: 60, position: 1 }, { item_id: care.id, name: care.name, duration_minutes: 60, position: 2 }],
    starts_at: at(60), ends_at: at(180), order_id: orderID, order: orderID ? { id: orderID, status: 'open' } : null, note: null, events: [],
    created_at: at(0), created_by: { id: staff.id, kind: 'staff', name: staff.name }
  })
  let current = appointment('arrive-1', 'confirmed')
  const waiting = { ...appointment('arrive-2', 'pending'), items: [], starts_at: at(200), ends_at: at(260) }
  // 日历的到店占用照真的读，预约换成假的；单开着还是结了由后端带在预约的 order 上（后端测试管它对不对）。
  await page.route('**/api/ops/list_appointments', async (route) => {
    const real = await (await route.fetch()).json() as { walk_ins: unknown[] }
    await route.fulfill({ json: { entries: [current, waiting], walk_ins: real.walk_ins } })
  })
  await page.route('**/api/ops/get_appointment', async (route) => {
    const { id } = route.request().postDataJSON() as { id: string }
    await route.fulfill({ json: id === waiting.id ? waiting : current })
  })
  const completes: unknown[] = []
  await page.route('**/api/ops/complete_appointment', async (route) => {
    const body = route.request().postDataJSON() as { id: string, order_id: string }
    completes.push(body)
    current = appointment(current.id, 'completed', body.order_id)
    await route.fulfill({ json: current })
  })

  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  // 待确认的先确认，不给到店开单。
  const pendingDetail = await openEntry(page, staff.id, '待确认')
  await expect(pendingDetail.getByTestId('booking-arrive')).toHaveCount(0)
  await page.keyboard.press('Escape')
  await expect(pendingDetail).toBeHidden()

  const detail = await openEntry(page, staff.id, cut.name)
  await detail.getByTestId('booking-arrive').click()
  await expect(page).toHaveURL(/\/cashier$/)
  const dialog = page.getByRole('dialog', { name: '开单', exact: true })
  await expect(dialog.getByTestId('open-order-customer')).toContainText(customer.name)
  await expect(dialog).toContainText(`约了${staff.name}，开好单这条预约记为完成`)
  await expect(dialog.getByTestId('open-order-find-customer')).toHaveCount(0)
  await expect(dialog.getByRole('combobox', { name: '项目1岗位2员工' })).toContainText(staff.name)
  await expect(dialog.getByRole('combobox', { name: '项目2岗位1员工' })).toContainText(staff.name)
  await expect(dialog.getByRole('combobox', { name: '项目1岗位1员工' })).not.toContainText(staff.name)
  await expect(dialog.getByText('补录手工单')).toHaveCount(0)
  // 前台再派一位助理进剪发的助理格：她在同一张单上，预约页她那一列照样画到店占用。
  await dialog.getByRole('combobox', { name: '项目1岗位1员工' }).click()
  await page.getByRole('option', { name: new RegExp(`^${helper.name}(，|$)`) }).click()
  const opened = page.waitForResponse(r => r.url().endsWith('/api/ops/open_order'))
  await dialog.getByRole('button', { name: '开单', exact: true }).click()
  const response = await opened
  expect(response.request().postDataJSON()).toMatchObject({
    customer_id: customer.id,
    items: [
      { item_id: cut.id, staff: [{ slot: 1, staff_id: helper.id }, { slot: 2, staff_id: staff.id }] },
      { item_id: care.id, staff: [{ slot: 1, staff_id: staff.id }] }
    ]
  })
  const order = await response.json() as { id: string }
  await expect(page.getByText('已开单，预约已挂上这张单').first()).toBeVisible()
  expect(completes).toEqual([{ id: 'arrive-1', order_id: order.id }])
  await expect(page.getByTestId('selected-order')).toContainText(cut.name)

  // 回预约页：这条预约在做，旁边不再叠一块到店占用；详情里一点去收银这张单。
  await page.goto('/bookings')
  await expect(entry(page, staff.id, cut.name)).toContainText('服务中')
  await expect(page.locator(`[data-staff-column="${staff.id}"] [data-walkin="${order.id}"]`)).toHaveCount(0)
  await expect(page.locator(`[data-staff-column="${helper.id}"] [data-walkin="${order.id}"]`)).toBeVisible()
  const after = await openEntry(page, staff.id, cut.name)
  await expect(after.getByTestId('detail-serving')).toHaveText('服务中')
  await expect(after.getByTestId('booking-arrive')).toHaveCount(0)
  await after.getByTestId('booking-order-link').click()
  await expect(page).toHaveURL(/\/cashier$/)
  await expect(page.getByTestId('selected-order')).toContainText(cut.name)
})

// 到店开单时预约就完成了：挂着的单还开着写服务中，结了写已结账，撤了写单已撤（单的状态后端带在 order 上）。
test('完成的预约按挂着的单现在怎样写服务中、已结账或单已撤', async ({ page }) => {
  const seeded = await seed()
  const { businessDate: today, hours } = await settings(seeded.token)
  const at = (offset: number) => `${today}T${clockAt(hours, offset)}:00+08:00`
  const staff = { id: seeded.staff.id, name: seeded.staff.name }
  const booking = (id: string, name: string, start: number, orderStatus: string) => ({
    id, kind: 'appointment', status: 'completed', customer: { id: `c-${id}`, name, phone: null, phone_masked: true }, staff,
    items: [], starts_at: at(start), ends_at: at(start + 60), order_id: `order-${id}`, order: { id: `order-${id}`, status: orderStatus },
    note: null, events: [], created_at: at(0), created_by: { id: staff.id, kind: 'staff', name: staff.name }
  })
  await page.route('**/api/ops/list_appointments', route => route.fulfill({ json: {
    entries: [booking('open', '在做顾客', 60, 'open'), booking('paid', '结了顾客', 150, 'paid'), booking('voided', '撤了顾客', 240, 'voided')],
    walk_ins: []
  } }))
  await login(page, owner.account, owner.password)
  await page.goto('/bookings')
  await expect(entry(page, staff.id, '在做顾客')).toContainText('服务中')
  await expect(entry(page, staff.id, '结了顾客')).toContainText('已结账')
  await expect(entry(page, staff.id, '撤了顾客')).toContainText('单已撤')
  await expect(entry(page, staff.id, '结了顾客')).not.toContainText('服务中')
})

// 预约的发型师停用了、或者读不到在岗状态（没有轮牌查看权限）时不替他派人；只有一格的项目没读到岗位也照放。
test('预约到店开单：停用的发型师不填，读不到岗位时几格的项目不猜', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const [gone, here] = [await hire('发型师'), await hire('发型师')]
  await api(token, 'deactivate_staff', { staff_id: gone.id })
  const [first, second] = await Promise.all(['甲格', '乙格'].map(name => api<{ id: string }>(token, 'create_position', { name: `${name}${suffix}` })))
  const item = (name: string, positions: { position_id: string, required: boolean }[]) => api<{ id: string, name: string }>(token, 'create_item', {
    name: `${name}${suffix}`, kind: 'service', price: '100.00', discountable: true, labor_fee_amount: null, labor_fee_percent: null,
    duration_minutes: 60, bookable: true, positions, level_prices: [], member_prices: []
  })
  const two = await item('两格项目', [{ position_id: first!.id, required: false }, { position_id: second!.id, required: false }])
  const one = await item('一格项目', [{ position_id: first!.id, required: false }])
  const created = await api<{ customer: { id: string, name: string } }>(token, 'create_customer', { name: `停用预约顾客${suffix}`, phone: uniquePhone() })
  const { businessDate: today, hours } = await settings(token)
  const at = (offset: number) => `${today}T${clockAt(hours, offset)}:00+08:00`
  const appointment = (id: string, person: { id: string, name: string }) => ({
    id, kind: 'appointment', status: 'confirmed', customer: { id: created.customer.id, name: created.customer.name, phone: null, phone_masked: true },
    staff: { id: person.id, name: person.name },
    items: [{ item_id: two.id, name: two.name, duration_minutes: 60, position: 1 }, { item_id: one.id, name: one.name, duration_minutes: 60, position: 2 }],
    starts_at: at(60), ends_at: at(180), order_id: null, order: null, note: null, events: [],
    created_at: at(0), created_by: { id: person.id, kind: 'staff', name: person.name }
  })
  const byID: Record<string, unknown> = { 'gone-1': appointment('gone-1', gone), 'here-1': appointment('here-1', here) }
  await page.route('**/api/ops/get_appointment', route => route.fulfill({ json: byID[(route.request().postDataJSON() as { id: string }).id] }))
  // 读不到在岗状态：和没有轮牌查看权限一样。
  await page.route('**/api/ops/get_staff_floor', route => route.fulfill({ status: 500, json: { title: 'down' } }))
  await login(page, owner.account, owner.password)
  const dialog = page.getByRole('dialog', { name: '开单', exact: true })

  // 等在岗状态读完（填人在它之后），再看停用的人没被填进去。
  const floorRead = page.waitForResponse(r => r.url().endsWith('/api/ops/get_staff_floor'))
  await page.goto('/cashier?open=appointment&appointment=gone-1')
  await expect(dialog.getByText(one.name)).toBeVisible()
  await floorRead
  for (const name of ['项目1岗位1员工', '项目1岗位2员工', '项目2岗位1员工']) await expect(dialog.getByRole('combobox', { name })).not.toContainText(gone.name)
  await page.keyboard.press('Escape')
  await expect(dialog).toBeHidden()

  await page.goto('/cashier?open=appointment&appointment=here-1')
  await expect(dialog.getByRole('combobox', { name: '项目2岗位1员工' })).toContainText(here.name)
  await expect(dialog.getByRole('combobox', { name: '项目1岗位1员工' })).not.toContainText(here.name)
  await expect(dialog.getByRole('combobox', { name: '项目1岗位2员工' })).not.toContainText(here.name)
})
