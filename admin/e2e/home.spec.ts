import { expect, test } from '@playwright/test'
import type { components } from '../app/utils/api'
import { commissionExplanation } from '../app/utils/commission'
import { yuan } from '../app/utils/money'
import { api, apiLogin, hire, login, owner, uniquePhone, uniqueSuffix } from './helpers'

type Schema = components['schemas']

async function seedCheckout() {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const position = await api<{ id: string }>(token, 'create_position', { name: `首页岗位${suffix}` })
  const stylist = await hire('发型师')
  const item = await api<{ id: string }>(token, 'create_item', {
    name: `首页项目${suffix}`,
    price: '88.00',
    discountable: true,
    labor_fee_amount: null,
    labor_fee_percent: null,
    positions: [{ position_id: position.id, required: true }],
    level_prices: []
  })
  const created = await api<{ customer: { id: string } }>(token, 'create_customer', {
    name: `首页顾客${suffix}`,
    phone: uniquePhone()
  })
  const order = await api<{ id: string, net: string }>(token, 'open_order', {
    customer_id: created.customer.id,
    gender: 'female',
    designated: false,
    items: [{ item_id: item.id, staff: [{ slot: 1, staff_id: stylist.id }] }]
  })
  await api(token, 'checkout_orders', {
    orders: [{ order_id: order.id, payments: [{ method: 'cash', amount: order.net }] }]
  })
  return { stylist, itemName: `首页项目${suffix}` }
}

test('发型师是个人首页，打卡后按钮消失并显示打卡时间', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await expect(page.getByTestId('home-punch')).toBeVisible()
  await expect(page.getByTestId('home-next')).toBeVisible()
  await page.getByTestId('home-punch').click()
  await expect(page.getByTestId('home-punch')).toHaveCount(0)
  await expect(page.getByTestId('home-punch-time')).toContainText('已打卡')
})

// 提成按读取时的方案算，别的用例会改今天的方案，所以期望值取自本人的 list_commissions，而不是写死比例。
test('发型师在首页看到今天的提成，点开看每笔怎么算', async ({ page }) => {
  const { stylist, itemName } = await seedCheckout()
  const token = await apiLogin(stylist.account, stylist.password)
  const { business_date: today } = await api<{ business_date: string }>(await apiLogin(owner.account, owner.password), 'get_settings', {})
  const earned = await api<Schema['CommissionList']>(token, 'list_commissions', { date_from: today, date_to: today, staff_id: stylist.id })
  expect(earned.entries).toHaveLength(1)
  await login(page, stylist.account, stylist.password)
  const card = page.getByTestId('home-my-commission')
  await expect(card).toContainText(yuan(earned.total))
  await card.click()
  const sheet = page.getByRole('dialog', { name: `今日提成 ${yuan(earned.total)}`, exact: true })
  const list = sheet.getByTestId('home-commission-list')
  await expect(list.getByRole('listitem')).toHaveCount(1)
  await expect(list).toContainText(`项目业绩${itemName}`)
  await expect(list).toContainText(commissionExplanation(earned.entries[0]!))
})

test('从个人菜单打卡后，首页的打卡按钮随即消失', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await expect(page.getByTestId('home-punch')).toBeVisible()
  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '打卡' }).click()
  await expect(page.getByTestId('home-punch')).toHaveCount(0)
  await expect(page.getByTestId('home-punch-time')).toContainText('已打卡')
})

test('店长首页的今日门店进度分清营业报表和预约入口', async ({ page }) => {
  await seedCheckout()
  const manager = await hire('店长')
  await login(page, manager.account, manager.password)
  const next = page.getByTestId('home-next')
  await expect(next.getByRole('heading', { name: '今日门店进度' })).toBeVisible()
  await expect(next.getByRole('link', { name: '打开预约' })).toHaveAttribute('href', '/bookings')
  await next.getByRole('link', { name: /做完 [\d.]+ 位 · ¥[\d,]+/ }).click()
  await expect(page).toHaveURL(/\/reports\/business(\?|$)/)
})

test('没约直接到店的挂单：选了老顾客写名字，没选的写散客', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const position = await api<{ id: string }>(token, 'create_position', { name: `挂单岗位${suffix}` })
  const stylist = await hire('发型师')
  const item = await api<{ id: string }>(token, 'create_item', {
    name: `挂单项目${suffix}`,
    price: '88.00',
    discountable: true,
    labor_fee_amount: null,
    labor_fee_percent: null,
    positions: [{ position_id: position.id, required: true }],
    level_prices: []
  })
  const created = await api<{ customer: { id: string } }>(token, 'create_customer', {
    name: `挂单顾客${suffix}`,
    phone: uniquePhone()
  })
  const items = [{ item_id: item.id, staff: [{ slot: 1, staff_id: stylist.id }] }]
  await api(token, 'open_order', { customer_id: created.customer.id, gender: 'female', designated: false, items })
  await api(token, 'open_order', { gender: 'male', designated: false, items })

  await login(page, stylist.account, stylist.password)
  const next = page.getByTestId('home-next')
  await expect(next.getByRole('heading', { name: '今日服务' })).toBeVisible()
  const rows = next.getByTestId('next-row')
  await expect(rows).toHaveCount(2)
  await expect(rows.filter({ hasText: `挂单顾客${suffix}` })).toHaveCount(1)
  await expect(rows.filter({ hasText: '散客' })).toHaveCount(1)
  for (const row of await rows.all()) await expect(row).toHaveAttribute('data-state', 'serving')
  // 自己的首页写做到几点，不写自己的名字。
  await expect(rows.filter({ hasText: '散客' })).toContainText(/做到 \d{2}:\d{2}/)
  await expect(rows.filter({ hasText: '散客' })).not.toContainText(stylist.name)
})

// 迟到要过去的时间，后端不让约过去的时段：这一条固定浏览器时钟，预约列表和服务记录用假数据，只测首页怎么排、怎么写。
test('前台首页的接下来按时间排：正在做的写配方、谁做到几点，过时没到的提醒打电话，两小时后的收成一行', async ({ page }) => {
  const front = await hire('前台')
  const { business_date: today } = await api<{ business_date: string }>(await apiLogin(owner.account, owner.password), 'get_settings', {})
  const at = (clock: string) => `${today}T${clock}:00+08:00`
  await page.clock.install({ time: new Date(at('15:00')) })
  const staff = { id: '00000000-0000-0000-0000-0000000000a1', name: '阿杰' }
  const entry = (id: string, name: string, item: string, starts: string, ends: string, extra: Partial<Schema['Appointment']> = {}): Schema['Appointment'] => ({
    id,
    kind: 'appointment',
    status: 'confirmed',
    customer: { id: `c-${id}`, name, phone: null, phone_masked: true },
    staff,
    items: [{ item_id: `i-${id}`, name: item, duration_minutes: 60, position: 1 }],
    starts_at: at(starts),
    ends_at: at(ends),
    order_id: null,
    note: null,
    events: [],
    created_at: at('09:00'),
    created_by: { id: staff.id, kind: 'staff', name: staff.name },
    ...extra
  })
  const helper = { id: '00000000-0000-0000-0000-0000000000a2', name: '小美' }
  const walkIn = (order: string, person: typeof staff, starts: string, ends: string) => ({
    order_id: order, staff: person, customer: null, starts_at: at(starts), ends_at: at(ends), conflicts: []
  })
  await page.route('**/api/ops/list_appointments', route => route.fulfill({ json: {
    entries: [
      entry('done', '周女士', '剪发', '11:00', '12:00', { status: 'completed' }),
      entry('serving', '王女士', '染发', '14:00', '15:50', { order_id: 'order-1' }),
      entry('late', '林小姐', '护理', '14:30', '15:30'),
      entry('soon', '新客', '洗剪吹', '16:00', '17:00', { status: 'pending' }),
      entry('later', '张女士', '烫发', '18:30', '20:00'),
      { ...entry('hold', '', '', '15:20', '15:40'), kind: 'block', customer: null, items: [], note: '午休', staff: helper }
    ],
    walk_ins: [
      // 同一张到店的单两个人做，一人一段；小美那段已经过了预计结束。
      walkIn('w1', staff, '14:20', '15:40'),
      walkIn('w1', helper, '14:20', '14:50')
    ]
  } }))
  await page.route('**/api/ops/list_customer_overview', route => route.fulfill({ json: {
    items: [{ customer: { id: 'c-late' }, visit_count: 2, stored_balance: '0.00' }], total: 1
  } }))
  await page.route('**/api/ops/list_service_history', async (route) => {
    const { customer_id: id } = route.request().postDataJSON() as { customer_id: string }
    const items = id === 'c-serving'
      ? [{ business_date: `${today.slice(0, 4)}-09-12`, item: { id: 'i-x', name: '染发' }, category: null, order_id: 'o', order_item_id: 'oi', staff: [], record: { id: 'r', order_id: 'o', order_item_id: 'oi', formula: '7/1 + 6% 双氧 1:1.5', result: null, feedback: null, recorded_by: '阿杰', created_at: at('09:00'), updated_at: at('09:00') } }]
      : []
    await route.fulfill({ json: { items, total: items.length } })
  })

  await login(page, front.account, front.password)
  const next = page.getByTestId('home-next')
  await expect(next.getByTestId('next-done')).toHaveText('之前已完成 1 个预约')
  const rows = next.getByTestId('next-row')
  // 到店的单两段、私约占位各一行。
  await expect(rows).toHaveCount(6)
  const walkRows = rows.filter({ hasText: '散客' })
  await expect(walkRows.filter({ hasText: '阿杰做到 15:40 · 还要 40 分钟' })).toHaveCount(1)
  await expect(walkRows.filter({ hasText: '小美做到 14:50 · 超出 10 分钟' })).toHaveCount(1)
  await expect(rows.filter({ hasText: '午休' })).toContainText('小美占着')
  const served = rows.filter({ hasText: '王女士' })
  await expect(served).toHaveAttribute('data-state', 'serving')
  await expect(served).toContainText('上次 9/12 染发，配方 7/1 + 6% 双氧 1:1.5')
  // 设计审查 P1-13：谁做、做到几点写出来，等着的写约了谁。
  await expect(served).toContainText('阿杰做到 15:50 · 还要 50 分钟')
  const late = rows.filter({ hasText: '林小姐' })
  await expect(late).toContainText('已结 2 单')
  await expect(late).toContainText('约了阿杰')
  await expect(late).toContainText('超时 30 分钟未到店 · 需联系')
  await expect(rows.filter({ hasText: '新客' })).toContainText('待确认')
  await expect(next.getByTestId('next-later')).toHaveText('之后还有 1 位 · 18:30 张女士')
})

test('发型师首页的在店里按轮牌顺序列人，写出自己排第几', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const first = await hire('发型师')
  const me = await hire('发型师')

  async function seedFloor() {
    const queue = await api<{ id: string }>(token, 'create_rotation_queue', { name: `首页牌${uniqueSuffix()}`.slice(0, 20) })
    await api(token, 'set_queue_members', { queue_id: queue.id, staff_ids: [first.id, me.id] })
    const joined = await api<Schema['Rotation']>(token, 'join_rotation', { queue_id: queue.id, staff_id: first.id })
    await api(token, 'join_rotation', { queue_id: queue.id, staff_id: me.id })
    return { id: queue.id, date: joined.business_date }
  }

  function readFloor(id: string) {
    return page.waitForResponse(r => r.url().endsWith('/api/ops/get_rotation') && r.request().postDataJSON().queue_id === id)
  }

  const floor = await seedFloor()
  const read = readFloor(floor.id)
  await login(page, me.account, me.password)
  const shown: Schema['Rotation'] = await (await read).json()
  if (shown.business_date !== floor.date) {
    // 跑到营业日切换时，新日还没有这一对轮牌。用新队列按原顺序重新到岗，不重试当日的真实断言。
    await api(token, 'update_rotation_queue', { id: floor.id, active: false })
    const newFloor = await seedFloor()
    const reload = readFloor(newFloor.id)
    await page.reload()
    expect((await (await reload).json()).business_date).toBe(newFloor.date)
  }
  const rows = page.getByTestId('home-floor').getByTestId('floor-row')
  await expect(rows).toHaveCount(2)
  await expect(rows.nth(0)).toContainText(first.name)
  await expect(rows.nth(0)).toContainText('轮到')
  await expect(rows.nth(1)).toContainText(`${me.name}（我）`)
  await expect(rows.nth(1)).toContainText('第 2 位')
})

test('打卡还没回来就切到别的页，回来后打卡按钮还能按', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  let release!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  let started!: () => void
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  await page.route('**/api/ops/clock_in', async (route) => {
    started()
    await blocked
    await route.abort()
  }, { times: 1 })
  await page.getByTestId('home-punch').click()
  await pending
  const nav = page.getByTestId('sidebar-nav')
  await nav.locator('a:not([href="/"])').first().click()
  await expect(page).not.toHaveURL(/\/$/)
  release()
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await nav.locator('a[href="/"]').click()
  await expect(page.getByTestId('home-punch')).toBeEnabled()
})

// 设计审查 P1-6：首页时间线上，正在做的那一行也写「会晚 N 分（15:00 某某）」，和收银同一句。
// 后端不让约已经过去的时段，这里把撞上的预约塞进真的列表，只测首页怎么写。
test('正在做的单撞上后面的预约时，时间线那一行写会晚几分和约的是谁', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const position = await api<{ id: string }>(token, 'create_position', { name: `撞单岗位${suffix}` })
  const stylist = await hire('发型师')
  const item = await api<{ id: string }>(token, 'create_item', {
    name: `撞单项目${suffix}`,
    price: '88.00',
    discountable: true,
    labor_fee_amount: null,
    labor_fee_percent: null,
    positions: [{ position_id: position.id, required: true }],
    level_prices: []
  })
  const created = await api<{ customer: { id: string } }>(token, 'create_customer', { name: `撞单顾客${suffix}`, phone: uniquePhone() })
  const order = await api<{ id: string }>(token, 'open_order', {
    customer_id: created.customer.id, gender: 'female', designated: false,
    items: [{ item_id: item.id, staff: [{ slot: 1, staff_id: stylist.id }] }]
  })
  const appointmentID = crypto.randomUUID()
  await page.route('**/api/ops/list_appointments', async (route) => {
    const response = await route.fetch()
    const body = await response.json() as { entries: unknown[], walk_ins: { order_id: string, ends_at: string, conflicts: unknown[] }[] }
    const walk = body.walk_ins.find(row => row.order_id === order.id)
    if (walk) {
      // 约在这张单做完前 20 分钟，会晚 20 分。
      const startsAt = new Date(Date.parse(walk.ends_at) - 20 * 60_000).toISOString()
      walk.conflicts = [{ appointment_id: appointmentID, kind: 'appointment', starts_at: startsAt }]
      const entry: Schema['Appointment'] = {
        id: appointmentID, kind: 'appointment', status: 'confirmed', starts_at: startsAt, ends_at: walk.ends_at,
        note: null, order_id: null, customer: { id: crypto.randomUUID(), name: `约好的${suffix}`, phone: null, phone_masked: false },
        staff: { id: stylist.id, name: stylist.name }, created_by: { id: stylist.id, kind: 'staff', name: stylist.name }, created_at: new Date().toISOString(), items: [], events: []
      }
      body.entries.push(entry)
    }
    await route.fulfill({ response, json: body })
  })

  await login(page, stylist.account, stylist.password)
  const row = page.getByTestId('home-next').getByTestId('next-row').filter({ hasText: `撞单顾客${suffix}` })
  await expect(row.getByTestId('clash')).toHaveText(new RegExp(`^会晚 20 分（\\d\\d:\\d\\d 约好的${suffix}）$`))
})
