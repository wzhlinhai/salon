import { expect, test, type Response } from '@playwright/test'
import type { components } from '../app/utils/api'
import { commissionExplanation } from '../app/utils/commission'
import { yuan } from '../app/utils/money'
import { getBusinessDate, openOrder, ownerToken, seedCheckedOutOrder, seedShop } from './fixtures/seed'
import { expectTexts, holdOp, loginRole } from './fixtures/ui'
import { api, apiLogin, hire, login, uniqueSuffix } from './helpers'

type Schema = components['schemas']

async function seedCheckout() {
  const { staff: stylist, item } = await seedCheckedOutOrder('首页', { price: '88.00' })
  return { stylist, itemName: item.name }
}

test('发型师是个人首页，打卡后按钮消失并显示打卡时间', async ({ page }) => {
  await loginRole(page, '发型师')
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
  const today = await getBusinessDate(await ownerToken())
  const earned = await api<Schema['CommissionList']>(token, 'list_commissions', { date_from: today, date_to: today, staff_id: stylist.id })
  expect(earned.entries).toHaveLength(1)
  await login(page, stylist.account, stylist.password)
  const card = page.getByTestId('home-my-commission')
  await expect(card).toContainText(yuan(earned.total))
  await card.click()
  const sheet = page.getByRole('dialog', { name: `今日提成 ${yuan(earned.total)}`, exact: true })
  const list = sheet.getByTestId('home-commission-list')
  await expect(list.getByRole('listitem')).toHaveCount(1)
  await expectTexts(list, `项目业绩${itemName}`, commissionExplanation(earned.entries[0]!))
})

test('从个人菜单打卡后，首页的打卡按钮随即消失', async ({ page }) => {
  await loginRole(page, '发型师')
  await expect(page.getByTestId('home-punch')).toBeVisible()
  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '打卡' }).click()
  await expect(page.getByTestId('home-punch')).toHaveCount(0)
  await expect(page.getByTestId('home-punch-time')).toContainText('已打卡')
})

test('店长首页：今天实收去营业报表，稍后到店去预约', async ({ page }) => {
  await seedCheckout()
  await loginRole(page, '店长')
  const next = page.getByTestId('home-next')
  await expect(next.getByRole('heading', { name: '稍后到店' })).toBeVisible()
  await expect(next.getByRole('link', { name: '打开预约' })).toHaveAttribute('href', '/bookings')
  await expect(page.locator('[data-figure="guests"]').getByText(/^[\d.]+\s*位$/)).toBeVisible()
  await page.locator('[data-figure="today"] a').click()
  await expect(page).toHaveURL(/\/reports(\?|$)/)
})

test('没约直接到店的挂单：选了老顾客写名字，没选的写散客', async ({ page }) => {
  const { token, staff: stylist, item, customer } = await seedShop('挂单')
  const items = [{ item_id: item.id, staff: [{ slot: 1, staff_id: stylist.id }] }]
  await openOrder(token, { customerId: customer.id, items })
  await api(token, 'open_order', { gender: 'male', designated: false, items })

  await login(page, stylist.account, stylist.password)
  // 自己排在最前；两张单一张写在照片上，另一张点开看。
  const mine = page.getByTestId('floor-row').first()
  await expect(mine).toContainText(`${stylist.name}（我）`)
  await expect(mine).toContainText(/剩 \d+ 分/)
  await expect(mine).toContainText('另 1 位')
  await mine.getByRole('button').first().click()
  const pane = mine.getByRole('group', { name: stylist.name })
  await expectTexts(pane, customer.name, '未识别顾客', item.name)
  await expect(pane).toContainText(/\d{2}:\d{2} 到 \d{2}:\d{2}/)
})

// 迟到要过去的时间，后端不让约过去的时段：这一条固定浏览器时钟，预约列表和服务记录用假数据，只测首页怎么排、怎么写。
test('前台首页：稍后到店按时间排、过点未到写明，正在做的在照片墙，点开看时段和配方', async ({ page }) => {
  const front = await hire('前台')
  const today = await getBusinessDate(await ownerToken())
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
    items: [{ customer: { id: 'c-late', active_safety_labels: [{ id: 'l', kind: 'allergy', note: '染膏过敏' }] }, visit_count: 2, stored_balance: '0.00' }], total: 1
  } }))
  await page.route('**/api/ops/list_service_history', async (route) => {
    const { customer_id: id } = route.request().postDataJSON() as { customer_id: string }
    const items = id === 'c-serving'
      ? [{ business_date: `${today.slice(0, 4)}-09-12`, item: { id: 'i-x', name: '染发' }, category: null, order_id: 'o', order_item_id: 'oi', staff: [], record: { id: 'r', order_id: 'o', order_item_id: 'oi', formula: '7/1 + 6% 双氧 1:1.5', result: null, feedback: null, recorded_by: '阿杰', created_at: at('09:00'), updated_at: at('09:00') } }]
      : []
    await route.fulfill({ json: { items, total: items.length } })
  })

  await page.route('**/api/ops/get_customer', async (route) => {
    const { id } = route.request().postDataJSON() as { id: string }
    if (!id.startsWith('c-')) return route.fallback()
    await route.fulfill({ json: { id, name: '王女士' } })
  })
  await page.route('**/api/ops/list_customer_cards', route => route.fulfill({ json: { items: [] } }))

  await login(page, front.account, front.password)
  const next = page.getByTestId('home-next')
  await expect(next.getByTestId('next-done')).toHaveText('今日已完成 1 个预约')
  // 还没开单的预约和占位按时间一行一位。
  const rows = next.getByTestId('next-row')
  await expect(rows).toHaveCount(4)
  await expect(rows.nth(0)).toContainText('林小姐')
  await expect(rows.nth(3)).toContainText('张女士')
  await expectTexts(rows.filter({ hasText: '林小姐' }), '14:30', '已结 2 单', '阿杰', '过敏：染膏过敏，过点 30 分钟未到')
  await expectTexts(rows.filter({ hasText: '午休' }), '占位', '小美')
  await expect(rows.filter({ hasText: '新客' })).toContainText('待确认')

  // 正在做的在照片墙：谁做、还剩几分、超时几分；点开看时段和上次配方。
  const floor = page.getByTestId('home-floor')
  const helperTile = floor.locator(`[data-staff="${helper.id}"]`)
  await expectTexts(helperTile, '小美', '超时 10 分', '未识别顾客')
  const tile = floor.locator(`[data-staff="${staff.id}"]`)
  await expectTexts(tile, '阿杰', '剩 50 分', '王女士')
  await tile.getByRole('button').first().click()
  const pane = tile.getByRole('group', { name: '阿杰' })
  await expectTexts(pane, '染发', '14:00 到 15:50', '9月12日 染发配方', '7/1 + 6% 双氧 1:1.5', '服务中 未识别顾客', '未到 林小姐', '下一位 16:00 新客')
  // 键盘能走、Esc 收起后焦点回到照片。
  await page.keyboard.press('Escape')
  await expect(pane).toHaveCount(0)
  await expect(tile.getByRole('button').first()).toBeFocused()
})

test('发型师首页自己排第一并写出排第几，轮到的人写轮到', async ({ page }) => {
  const token = await ownerToken()
  const first = await hire('发型师')
  const me = await hire('发型师')

  async function seedFloor() {
    const queue = await api<{ id: string }>(token, 'create_rotation_queue', { name: `首页牌${uniqueSuffix()}`.slice(0, 20) })
    await api(token, 'set_queue_members', { queue_id: queue.id, staff_ids: [first.id, me.id] })
    await api(token, 'join_rotation', { queue_id: queue.id, staff_id: first.id })
    await api(token, 'join_rotation', { queue_id: queue.id, staff_id: me.id })
    return queue.id
  }

  // 收到的牌面里有没有这一对。
  async function seated(id: string, reading: Promise<Response>) {
    const { queues } = await (await reading).json() as Schema['StaffFloor']
    return !!queues.find(queue => queue.id === id)?.entries.some(turn => turn.staff_id === me.id && turn.status === 'waiting')
  }

  const readFloor = () => page.waitForResponse(r => r.url().endsWith('/api/ops/get_staff_floor'))

  const id = await seedFloor()
  const read = readFloor()
  await login(page, me.account, me.password)
  if (!await seated(id, read)) {
    // 跑到营业日切换时，新日还没有这一对轮牌。用新队列按原顺序重新到岗，不重试当日的真实断言。
    await api(token, 'update_rotation_queue', { id, active: false })
    const again = await seedFloor()
    const reload = readFloor()
    await page.reload()
    expect(await seated(again, reload)).toBe(true)
  }
  const tiles = page.getByTestId('home-floor').locator('[data-staff]')
  await expect(tiles.first()).toHaveAttribute('data-staff', me.id)
  await expect(tiles.first()).toContainText('第 2 位')
  const all = page.getByRole('button', { name: /^展开全部 \d+ 位$/ })
  if (await all.count()) await all.click()
  await expect(page.getByTestId('home-floor').locator(`[data-staff="${first.id}"]`)).toContainText('轮到')
})

test('打卡还没回来就切到别的页，回来后打卡按钮还能按', async ({ page }) => {
  await loginRole(page, '发型师')
  const gate = await holdOp(page, 'clock_in', { times: 1, abort: true })
  await page.getByTestId('home-punch').click()
  await gate.ready
  const nav = page.getByTestId('side-nav')
  await nav.locator('a:not([href="/"])').first().click()
  await expect(page).not.toHaveURL(/\/$/)
  gate.release()
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await nav.locator('a[href="/"]').click()
  await expect(page.getByTestId('home-punch')).toBeEnabled()
})

// 设计审查 P1-6：首页照片墙上，正在做的那位也写「会晚 N 分（15:00 某某）」，和收银同一句。
// 后端不让约已经过去的时段，这里把撞上的预约塞进真的列表，只测首页怎么写。
test('正在做的单撞上后面的预约时，照片下写将延迟，点开写晚几分和约的是谁', async ({ page }) => {
  const { token, suffix, staff: stylist, item, customer } = await seedShop('撞单')
  const order = await openOrder(token, { customerId: customer.id, itemId: item.id, staffId: stylist.id })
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
  const row = page.getByTestId('floor-row').first()
  await expect(row).toContainText(`将延迟，${customer.name}`)
  await row.getByRole('button').first().click()
  await expect(row.getByTestId('clash')).toHaveText(new RegExp(`^将延迟 20 分钟（\\d\\d:\\d\\d 约好的${suffix}）$`))
})
