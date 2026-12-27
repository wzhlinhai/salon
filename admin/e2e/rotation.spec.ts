import { expect, test, type Locator, type Page } from '@playwright/test'
import { checkoutOrder, createCustomer, createItem, createPosition, openOrder, ownerToken } from './fixtures/seed'
import { expectTexts, findTile, loginOwner, loginRole, pressComposingEnter, recordOp } from './fixtures/ui'
import { api, cash, hire, uniquePhone, uniqueSuffix } from './helpers'

// 轮牌在「今天」：点员工照片，在展开的面板里派客、跳过、休息、调顺序；墙下收着接客记录。队列在设置的「轮牌」组里管。
// 用例各建自己的队列和员工，只动自己队列里的人，放在默认项目运行。

async function makeQueue(size: number) {
  const token = await ownerToken()
  const staff = []
  for (let i = 0; i < size; i++) staff.push(await hire('发型师'))
  const queue = await api<{ id: string, name: string }>(token, 'create_rotation_queue', { name: `牌${uniqueSuffix()}`.slice(0, 20) })
  await api(token, 'set_queue_members', { queue_id: queue.id, staff_ids: staff.map(s => s.id) })
  return { token, queue, staff }
}

async function ensurePosition(token: string) {
  const positions = await api<{ items: { id: string }[] }>(token, 'list_positions', {})
  return positions.items[0] ?? createPosition(token, '发型师')
}

// 点开照片，返回轮牌那一块；它带着这人此刻的状态和是不是轮到。
async function openTurn(page: Page, staff: { id: string }) {
  const tile = await findTile(page, staff.id)
  const head = tile.locator('button').first()
  if (await head.getAttribute('aria-expanded') !== 'true') await head.click()
  const pane = tile.getByTestId('staff-turn')
  await expect(pane.getByTestId('staff-tally')).toBeVisible()
  return pane
}

async function pick(pane: Locator, ...acts: string[]) {
  for (const act of acts) await pane.locator(`[data-act="${act}"]`).click()
}

// 点开看一眼状态再收起。
async function expectTurn(page: Page, staff: { id: string }, status: string, next: boolean) {
  const pane = await openTurn(page, staff)
  await expect(pane).toHaveAttribute('data-status', status)
  if (next) await expect(pane).toHaveAttribute('data-next', 'true')
  else await expect(pane).not.toHaveAttribute('data-next')
  await page.keyboard.press('Escape')
  await expect(pane).toHaveCount(0)
}

async function openLog(page: Page, queue: string, view: '接客' | '变动') {
  await page.getByTestId('rotation-log-toggle').click()
  const log = page.getByTestId('rotation-log')
  const tabs = log.getByRole('group', { name: '轮牌队列' }).getByRole('button', { name: queue })
  await expect(log.getByRole('group', { name: '记录' })).toBeVisible()
  if (await tabs.count()) await tabs.click()
  await log.getByRole('button', { name: new RegExp(`^${view}`) }).click()
  return log.getByTestId(view === '接客' ? 'rotation-rounds' : 'rotation-events')
}

test('前台按到岗、轮牌接客、点客、撤销、跳过和休息走完一轮，每步都留记录', async ({ page }) => {
  const { queue, staff: [a, b, c] } = await makeQueue(3)
  const front = await loginRole(page, '前台', '/')

  // 先到先排：按到岗顺序上牌。
  for (const s of [a!, b!, c!]) {
    await pick(await openTurn(page, s), 'join')
    await expect(page.getByText(`${s.name} 已到岗`, { exact: true })).toBeVisible()
  }
  await expectTurn(page, b!, 'waiting', false)

  await pick(await openTurn(page, a!), 'assign')
  await expect(page.getByText(`轮到${a!.name}接客`, { exact: true })).toBeVisible()
  await expectTurn(page, a!, 'serving', false)
  await expectTurn(page, b!, 'waiting', true)

  await pick(await openTurn(page, c!), 'designate')
  await expect(page.getByText(`${c!.name} 接点客`, { exact: true })).toBeVisible()
  await pick(await openTurn(page, c!), 'more', 'release')
  await expect(page.getByText(`已撤销 ${c!.name} 本次接客，不计轮次`, { exact: true })).toBeVisible()
  await expectTurn(page, c!, 'waiting', false)

  // 选「其他」要写原因，没写不能确定；返回后换一个原因，点一下就办。
  const skip = await openTurn(page, b!)
  await pick(skip, 'more', 'skip')
  await skip.getByRole('button', { name: '其他', exact: true }).click()
  await expect(skip.getByRole('button', { name: '确定' })).toBeDisabled()
  await pick(skip, 'back', 'skip')
  await skip.getByRole('button', { name: '迟到', exact: true }).click()
  await expect(page.getByText(`已跳过 ${b!.name}`, { exact: true })).toBeVisible()
  // 默认「排到队尾」：被跳过的人去最后，下一位轮到后面的人。
  await expectTurn(page, c!, 'waiting', true)
  await expect(await findTile(page, b!.id)).toContainText('第 2 位')

  const rest = await openTurn(page, c!)
  await pick(rest, 'more', 'rest')
  await rest.getByRole('button', { name: '15 分钟' }).click()
  await expect(await findTile(page, c!.id)).toContainText(/休息.*\d{2}:\d{2} 回来/)
  await expectTurn(page, b!, 'waiting', true)
  // 提前回来：结束休息后原位等待，又排在被跳过的人前面。
  await pick(await openTurn(page, c!), 'end-rest')
  await expect(page.getByText(`${c!.name} 已结束休息`, { exact: true })).toBeVisible()
  await expectTurn(page, c!, 'waiting', true)

  // 只记真接了的：撤销掉的点客不算，个人的计数跟着。
  await expect((await openTurn(page, a!)).getByTestId('staff-tally')).toHaveText('今日接客 1 位，轮牌 1')
  await page.keyboard.press('Escape')
  await expect((await openTurn(page, c!)).getByTestId('staff-tally')).toHaveText('今日未接客')
  await page.keyboard.press('Escape')
  const rounds = await openLog(page, queue.name, '接客')
  await expect(rounds.locator('li')).toHaveCount(1)
  await expectTexts(rounds, a!.name, '轮牌')
  await page.getByTestId('rotation-log').getByRole('button', { name: /^变动/ }).click()
  await page.getByTestId('rotation-log').getByRole('button', { name: /^展开全部/ }).click()
  const events = page.getByTestId('rotation-events').locator('li')
  await expect(events.filter({ hasText: '被跳过（迟到）' })).toContainText(`${front.name}操作`)
  for (const [who, what] of [[c!, '休息结束，回到等待'], [c!, '临时休息 15 分钟'], [c!, '撤销接客，不计轮次'], [a!, '轮牌接客']] as const) {
    await expect(events.filter({ hasText: who.name }).filter({ hasText: what })).toHaveCount(1)
  }
})

test('调整顺序要选原因，盖牌后不能点客、取消盖牌恢复，离岗回到未到岗', async ({ page }) => {
  const { token, queue, staff: [a, b] } = await makeQueue(2)
  for (const s of [a!, b!]) await api(token, 'join_rotation', { queue_id: queue.id, staff_id: s.id })
  await loginOwner(page, '/')

  const move = await openTurn(page, b!)
  await pick(move, 'more', 'move')
  await move.getByRole('button', { name: `第 1 位 现为 ${a!.name}` }).click()
  await move.getByRole('button', { name: '其他', exact: true }).click()
  await move.getByLabel('原因').fill('顾客等得久')
  await move.getByRole('button', { name: '确定' }).click()
  await expect(page.getByText(`${b!.name} 已移到第 1 位`, { exact: true })).toBeVisible()
  await expectTurn(page, b!, 'waiting', true)

  await pick(await openTurn(page, b!), 'more', 'cover')
  // 盖牌后排到后面去，人多时可能正好收进「展开全部」，所以每次都重新找。
  await expect(async () => {
    await expect(await findTile(page, b!.id)).toContainText('盖牌', { timeout: 1000 })
  }).toPass()
  await expect((await openTurn(page, b!)).locator('[data-act="designate"]')).toHaveCount(0)
  await page.keyboard.press('Escape')
  await expectTurn(page, a!, 'waiting', true)
  await pick(await openTurn(page, b!), 'uncover')
  await expect(page.getByText(`${b!.name} 已取消盖牌`, { exact: true })).toBeVisible()
  await expectTurn(page, b!, 'waiting', true)

  await pick(await openTurn(page, a!), 'more', 'leave')
  await expect(await findTile(page, a!.id)).toContainText('未到岗')
  await expect(await openLog(page, queue.name, '变动')).toContainText('顺序提前（顾客等得久）')
})

test('在设置里新建队列后接着选成员和默认顺序，名单按顺序列出；能改名、停用、再启用', async ({ page }) => {
  const x = await hire('发型师')
  const y = await hire('发型师')
  await loginOwner(page, '/settings/rotation')
  await page.getByRole('button', { name: '新建队列' }).click()
  const name = `牌${uniqueSuffix()}`.slice(0, 20)
  const create = page.getByRole('dialog', { name: '新建轮牌队列', exact: true })
  await create.getByRole('textbox').fill(name)
  await create.getByRole('button', { name: '新建' }).click()

  const members = page.getByRole('dialog', { name: `${name}的成员和顺序`, exact: true })
  await members.getByRole('checkbox', { name: x.name }).check()
  await members.getByRole('checkbox', { name: y.name }).check()
  await members.getByRole('button', { name: `${y.name} 上移` }).click()
  await expect(members.getByTestId('member-order').locator('li').first()).toContainText(y.name)
  await members.getByRole('button', { name: '保存' }).click()
  await expect(members).toBeHidden()

  const row = page.locator(`[data-queue="${name}"]`)
  await expect(row).toContainText(`${y.name}、${x.name}`)
  await row.getByRole('button', { name: `${name}的操作` }).click()
  await page.getByRole('menuitem', { name: '停用队列' }).click()
  await page.getByRole('dialog', { name: `停用「${name}」？`, exact: true }).getByRole('button', { name: '停用', exact: true }).click()
  await expect(row).toContainText('已停用')
  await row.getByRole('button', { name: '启用' }).click()
  await expect(row).not.toContainText('已停用')
})

test('发型师只能看轮牌，不能操作', async ({ page }) => {
  const { token, queue, staff: [a, b] } = await makeQueue(2)
  await api(token, 'join_rotation', { queue_id: queue.id, staff_id: a!.id })
  await loginRole(page, '发型师', '/')
  for (const [s, status] of [[a!, 'waiting'], [b!, 'off']] as const) {
    const pane = await openTurn(page, s)
    await expect(pane).toHaveAttribute('data-status', status)
    await expect(pane.locator('[data-act]')).toHaveCount(0)
    await page.keyboard.press('Escape')
  }
  await page.goto('/settings/rotation')
  await expect(page.locator(`[data-queue="${queue.name}"]`)).toBeVisible()
  await expect(page.getByRole('button', { name: '新建队列' })).toHaveCount(0)
})

test('接客记录写出接的是哪位顾客：结账后照样写，点客记在「点客」里', async ({ page }) => {
  const { token, queue, staff: [a, b] } = await makeQueue(2)
  for (const s of [a!, b!]) await api(token, 'join_rotation', { queue_id: queue.id, staff_id: s.id })
  const position = await ensurePosition(token)
  const item = await createItem(token, { name: `轮次剪${uniqueSuffix()}`.slice(0, 12), price: '60.00', positionId: position.id })
  const customerName = `轮次客${uniqueSuffix()}`.slice(0, 12)
  const customer = await createCustomer(token, customerName, { phone: uniquePhone() })
  const order = await openOrder(token, { customerId: customer.id, designated: true, itemId: item.id, staffId: b!.id })
  await api(token, 'assign_turn', { queue_id: queue.id, staff_id: b!.id, designated: true, order_id: order.id })
  await checkoutOrder(token, order.id, cash(order.net))

  await loginOwner(page, '/')
  await expect((await openTurn(page, b!)).getByTestId('staff-tally')).toHaveText('今日接客 1 位，点客 1')
  await page.keyboard.press('Escape')
  const rounds = await openLog(page, queue.name, '接客')
  await expect(rounds.locator('li')).toHaveCount(1)
  await expectTexts(rounds, b!.name, customerName, item.name, '点客')
  // 点顾客名弹小卡片。
  await rounds.getByRole('button', { name: customerName }).click()
  await expect(page.getByTestId('customer-peek')).toContainText(customerName)
})

test('首单换人后只数仍在做的点客，撤销这段服务不抹掉上一轮', async ({ page }) => {
  const { token, queue, staff: [a, b] } = await makeQueue(2)
  const turn = { queue_id: queue.id, staff_id: a!.id }
  await api(token, 'join_rotation', turn)
  const position = await createPosition(token, `换人岗位${uniqueSuffix()}`)
  const item = await api<{ id: string }>(token, 'create_item', {
    name: `换人剪${uniqueSuffix()}`, kind: 'service', price: '60.00', discountable: true,
    labor_fee_amount: null, labor_fee_percent: null, positions: [{ position_id: position.id, required: true, share_percent: 100 }], level_prices: [], member_prices: []
  })
  const assign = async (designated: boolean) => {
    const order = await api<{ id: string, net: string, items: { id: string }[] }>(token, 'open_order', {
      gender: 'female', designated, items: [{ item_id: item.id, staff: [{ slot: 1, staff_id: a!.id }] }]
    })
    await api(token, 'assign_turn', { ...turn, designated, order_id: order.id })
    return order
  }
  const pay = (order: { id: string, net: string }) => checkoutOrder(token, order.id, cash(order.net))
  await pay(await assign(false))
  const main = await assign(false)
  const extra = await assign(true)
  await api(token, 'set_order_item_staff', { order_id: main.id, order_item_id: main.items[0]!.id, staff: [{ slot: 1, staff_id: b!.id }] })
  await pay(main)

  await loginOwner(page, '/')
  let pane = await openTurn(page, a!)
  await expect(pane).toHaveAttribute('data-status', 'serving')
  await expect(pane.getByTestId('staff-tally')).toHaveText('今日接客 2 位，轮牌 1，点客 1')
  await pick(pane, 'more', 'release')
  await expect(page.getByText(`已撤销 ${a!.name} 本次接客，不计轮次`, { exact: true })).toBeVisible()
  pane = await openTurn(page, a!)
  await expect(pane).toHaveAttribute('data-status', 'waiting')
  await expect(pane.getByTestId('staff-tally')).toHaveText('今日接客 1 位，轮牌 1')
  await pay(extra)
})

test('在做的人也能接点他的客：位置不动、记另有几位点客，撤销时整段服务一起撤', async ({ page }) => {
  const { token, queue, staff: [a, b] } = await makeQueue(2)
  for (const s of [a!, b!]) await api(token, 'join_rotation', { queue_id: queue.id, staff_id: s.id })
  await loginRole(page, '前台', '/')

  await pick(await openTurn(page, a!), 'assign')
  await expect(page.getByText(`轮到${a!.name}接客`, { exact: true })).toBeVisible()
  await pick(await openTurn(page, a!), 'designate')
  await expect(page.getByText(`${a!.name} 接点客`, { exact: true })).toBeVisible()
  await expect((await openTurn(page, a!)).getByTestId('staff-tally')).toHaveText('今日接客 2 位，轮牌 1，点客 1，另有 1 位点客')
  await pick(await openTurn(page, a!), 'more', 'release')
  await expect(page.getByText(`已撤销 ${a!.name} 本次服务（含另 1 位点客），不计轮次`, { exact: true })).toBeVisible()
  const pane = await openTurn(page, a!)
  await expect(pane).toHaveAttribute('data-status', 'waiting')
  await expect(pane.getByTestId('staff-tally')).toHaveText('今日未接客')
})

test('轮到谁听后端的：有约占着的人跳过，在忙也轮到的照样轮到；没人可派时不给接散客', async ({ page }) => {
  const { token, queue, staff: [a, b] } = await makeQueue(2)
  for (const s of [a!, b!]) await api(token, 'join_rotation', { queue_id: queue.id, staff_id: s.id })
  // 甲此刻有私约占位：接散客会跳过他，轮到乙。
  const now = Date.now()
  await api(token, 'create_block', { staff_id: a!.id, starts_at: new Date(now).toISOString(), ends_at: new Date(now + 60 * 60_000).toISOString() })
  // 乙手上有一张没结账的单（没上牌接客）：照样轮到他，由前台决定。
  const position = await ensurePosition(token)
  const item = await createItem(token, { name: `在忙剪${uniqueSuffix()}`.slice(0, 12), price: '60.00', positionId: position.id })
  await api(token, 'open_order', { gender: 'female', designated: false, items: [{ item_id: item.id, staff: [{ slot: 1, staff_id: b!.id }] }] })

  await loginRole(page, '前台', '/')
  await expectTurn(page, a!, 'waiting', false)
  const busy = await findTile(page, b!.id)
  await expect(busy).toContainText('未识别顾客')
  await expect(busy.getByTestId('tile-turn')).toHaveText('轮到')
  await pick(await openTurn(page, b!), 'assign')
  await expect(page.getByText(`轮到${b!.name}接客`, { exact: true })).toBeVisible()
  // 只剩甲在等、又有约：不标轮到，也不给接散客。
  const pane = await openTurn(page, a!)
  await expect(pane).not.toHaveAttribute('data-next')
  await expect(pane.locator('[data-act="assign"]')).toHaveCount(0)
})

test('队列名称拼音选字时按回车不提交，选完再按才新建', async ({ page }) => {
  await loginOwner(page, '/settings/rotation')
  await page.getByRole('button', { name: '新建队列' }).click()
  const input = page.getByRole('dialog', { name: '新建轮牌队列', exact: true }).getByRole('textbox')
  const created = recordOp(page, 'create_rotation_queue')
  await input.fill('jian')
  await pressComposingEnter(input)
  const name = `剪${uniqueSuffix()}`.slice(0, 20)
  await input.fill(name)
  await input.press('Enter')
  await expect(page.getByRole('dialog', { name: `${name}的成员和顺序`, exact: true })).toBeVisible()
  expect(created).toEqual([{ name }])
})

test('门店按项目记半轮时，设置里能选记半轮的项目，保存后再打开仍是选中的', async ({ page }) => {
  const token = await ownerToken()
  const settings = await api<{ business_date: string, settings: { key: string, value: unknown, is_default: boolean }[] }>(token, 'get_settings', {})
  const current = settings.settings.find(s => s.key === 'rotation_half_rule')!
  // 原来是系统默认就恢复成默认（null），不留一条显式覆盖。
  const before = current.is_default ? null : current.value
  const item = await createItem(token, { name: `半轮项目${uniqueSuffix()}`, kind: 'service', price: '40.00', member_prices: [] })
  const setRule = (value: unknown) => api(token, 'change_setting', { key: 'rotation_half_rule', value, effective_from: settings.business_date })
  try {
    if (current.value === 'by_item') await setRule('none')
    await loginOwner(page, '/settings/rotation')
    await expect(page.getByRole('button', { name: '新建队列' })).toBeVisible()
    await expect(page.getByRole('button', { name: '记半轮的项目' })).toHaveCount(0)

    await setRule('by_item')
    await page.reload()
    await page.getByRole('button', { name: '记半轮的项目' }).click()
    const dialog = page.getByRole('dialog', { name: '记半轮的项目', exact: true })
    await dialog.getByRole('checkbox', { name: item.name }).check()
    await dialog.getByRole('button', { name: '保存' }).click()
    await expect(dialog).toBeHidden()

    await page.getByRole('button', { name: '记半轮的项目' }).click()
    await expect(dialog.getByRole('checkbox', { name: item.name })).toBeChecked()
  } finally {
    await api(token, 'set_half_turn_items', { item_ids: [] })
    await setRule(before)
  }
})
