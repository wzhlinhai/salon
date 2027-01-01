import { expect, test, type Page } from '@playwright/test'
import { aiPanel, mockAiChat, mockAiMessage, mockNoReminders, sayToAi, sse, type ChatBody } from './fixtures/aiMock'
import { createCustomer, createItem, createPosition, ownerToken, seedValueCard } from './fixtures/seed'
import { deferred, loginOwner, loginRole, openInbox, switchUser } from './fixtures/ui'
import { api, cash, hire, uniquePhone, uniqueSuffix } from './helpers'

interface Draft { id: string, status: string, summary: string, version: number }

const CONVERSATION = '00000000-0000-4000-8000-000000000001'

// 老板用接口起草一张新建项目分类的草稿，模拟 AI 起草的结果。
async function draftCategory(utterance = '加一个分类') {
  const token = await ownerToken()
  const name = `分类${uniqueSuffix()}`
  const draft = await api<Draft>(token, 'create_draft', {
    operation: 'create_item_category',
    params: { name },
    utterance,
    summary: `新建项目分类「${name}」`
  })
  return { token, name, draft }
}

async function pendingCount(token: string) {
  const { drafts } = await api<{ drafts: Draft[] }>(token, 'list_drafts', {})
  return drafts.filter(d => d.status === 'pending').length
}

// 只认看得见的卡：已处理的草稿收在折叠的「已处理的草稿」里，没展开时不算。
function card(page: Page, id: string) {
  return page.locator(`[data-testid="draft-card"][data-draft-id="${id}"]:visible`)
}

test('待处理：草稿卡写清发起人、原话和 AI 理解的结果，确认后计数减一并真正执行', async ({ page }) => {
  // 提醒另有测试；这里不让门店 AI 的提醒混进计数。
  await mockNoReminders(page)
  const { token, name, draft } = await draftCategory('加一个烫染护理的分类')
  await loginOwner(page)
  const before = await pendingCount(token)
  await expect(page.getByTestId('inbox-count')).toHaveText(`${before} 件待处理`)

  const row = await openInbox(page, draft.id)
  await expect(row.getByTestId('draft-initiator')).toHaveText('王老板')
  await expect(row.getByTestId('draft-utterance')).toHaveText('“加一个烫染护理的分类”')
  await expect(row.getByTestId('draft-summary')).toHaveText(`新建项目分类「${name}」`)

  await row.getByTestId('draft-confirm').click()
  await expect(page.getByText('已确认').filter({ visible: true }).first()).toBeVisible()
  await expect(row).toHaveCount(0)
  if (before > 1) await expect(page.getByTestId('inbox-count')).toHaveText(`${before - 1} 件待处理`)
  else await expect(page.getByTestId('inbox-count')).toHaveCount(0)

  const { items: categories } = await api<{ items: { name: string }[] }>(token, 'list_item_categories', {})
  expect(categories.map(c => c.name)).toContain(name)

  const done = page.getByTestId('inbox-done')
  await page.getByTestId('inbox-done-toggle').click()
  await expect(done.locator(`[data-draft-id="${draft.id}"]`).getByText('已确认')).toBeVisible()
})

test('高风险草稿：卡片标出高风险，详情以代码算的标题和改前改后的数字为主，AI 摘要降为副标题', async ({ page }) => {
  await mockNoReminders(page)
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const staff = await hire('发型师')
  const customer = await createCustomer(token, `充值顾客${suffix}`)
  const { card: opened } = await seedValueCard(token, { name: `储值卡${suffix}`, customerId: customer.id, staffId: staff.id })
  const draft = await api<Draft>(token, 'create_draft', {
    operation: 'recharge_card',
    params: { card_id: opened.id, principal: '50.00', bonus: '0.00', sales_staff_ids: [staff.id], payments: cash('50.00') },
    utterance: '给他充五十',
    summary: '给顾客充值'
  })

  await loginOwner(page, '/')
  // 行上不能直接确认高风险草稿，点开核对过数字才能。
  await expect(page.locator(`[data-inbox="${draft.id}"]`)).toContainText('高风险')
  await expect(page.locator(`[data-inbox="${draft.id}"]`).getByTestId('home-inbox-confirm')).toHaveCount(0)
  await expect(page.locator(`[data-inbox="${draft.id}"]`).getByTestId('home-inbox-review')).toHaveText('核对详情')
  const detail = (await openInbox(page, draft.id)).getByTestId('draft-card')
  await expect(detail.getByTestId('draft-summary')).toContainText('充值本金 ¥50.00')
  await expect(detail.getByTestId('draft-ai-summary')).toHaveText('AI 摘要：给顾客充值')
  await expect(detail.getByTestId('draft-preview-row').filter({ hasText: '本金' }).first()).toContainText('¥100.00 → ¥150.00')
  await expect(detail.getByTestId('draft-high-risk')).toBeVisible()
  await expect(detail.getByTestId('draft-confirm')).toBeVisible()
})

test('草稿组：按步列出要办的事，不能改；整组确认后每步都办成并打勾', async ({ page }) => {
  await mockNoReminders(page)
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const category = `组类别${suffix}`
  const item = `组项目${suffix}`
  const draft = await api<Draft>(token, 'compose_draft', {
    steps: [
      { operation: 'create_item_category', params: { name: category, performance_ratio: 90 } },
      { operation: 'create_item', params: { name: item, price: '100.00', positions: [], level_prices: [], discountable: true, labor_fee_amount: null, labor_fee_percent: null, category_id: '$1.id' } }
    ],
    summary: `新建类别「${category}」并在里面建项目「${item}」`,
    utterance: '加个类别，再在里面建个项目'
  })
  await loginOwner(page, '/')
  const row = (await openInbox(page, draft.id)).getByTestId('draft-card')
  const steps = row.getByTestId('draft-step')
  await expect(steps).toHaveCount(2)
  // 操作说明只取第一句，后面带上要建的名字；确认前没有打勾。
  await expect(row.getByTestId('draft-step-title')).toHaveText(['新建项目类别并设置业绩比例', '新建项目'])
  await expect(steps.nth(0)).toContainText(category)
  await expect(steps.nth(1)).toContainText(item)
  await expect(row.getByLabel('已执行')).toHaveCount(0)
  await expect(row.getByTestId('draft-modify')).toHaveCount(0)
  await expect(row.getByTestId('draft-confirm')).toHaveText('整组确认')

  // 确认后收进「已处理」，每步打勾。
  await row.getByTestId('draft-confirm').click()
  await expect(row).toHaveCount(0)
  await page.getByTestId('inbox-done-toggle').click()
  await expect(card(page, draft.id).getByLabel('已执行')).toHaveCount(2)

  const { items: categories } = await api<{ items: { id: string, name: string }[] }>(token, 'list_item_categories', {})
  const made = categories.find(c => c.name === category)
  expect(made).toBeTruthy()
  const { items } = await api<{ items: { name: string, category: { id: string } | null }[] }>(token, 'list_items', {})
  expect(items.find(i => i.name === item)?.category?.id).toBe(made?.id)
})

test('旧地址 /inbox、/drafts、/reminders 跳到今天的待处理', async ({ page }) => {
  await loginOwner(page)
  for (const old of ['/inbox', '/drafts', '/reminders']) {
    await page.goto(old)
    await expect(page).toHaveURL(/\/#inbox$/)
    await expect(page.getByRole('heading', { name: '待处理' })).toBeVisible()
  }
})

test('拒绝草稿必须写原因，拒绝后不执行并显示原因', async ({ page }) => {
  const { token, name, draft } = await draftCategory()
  await loginOwner(page, '/')
  const row = (await openInbox(page, draft.id)).getByTestId('draft-card')
  await row.getByTestId('draft-reject').click()
  await expect(page.getByTestId('reject-submit')).toBeDisabled()
  await page.getByTestId('reject-reason').fill('分类重复了')
  await page.getByTestId('reject-submit').click()
  await expect(row).toHaveCount(0)

  await page.getByTestId('inbox-done-toggle').click()
  await expect(card(page, draft.id)).toContainText('已拒绝')
  await expect(card(page, draft.id)).toContainText('拒绝原因：分类重复了')
  const { items: categories } = await api<{ items: { name: string }[] }>(token, 'list_item_categories', {})
  expect(categories.map(c => c.name)).not.toContain(name)
})

test('首页指令框把话交给 AI，回复里的草稿可在面板里直接确认，后续追问带上前文', async ({ page }) => {
  const { draft } = await draftCategory('加个造型分类')
  const bodies: ChatBody[] = []
  await mockAiChat(page, (body, n) => {
    bodies.push(body)
    if (n === 1) return { reply: '好的，已起草，请确认。', drafts: [{ ...draft, preview_error: '' }], conversation_id: CONVERSATION, title: '加个造型分类', pendingPolls: 1 }
    if (n === 2) return { reply: 'AI 响应超时，请重试', failed: true }
    return { reply: '今天实收 ¥0。' }
  })
  await loginOwner(page)

  const panel = await sayToAi(page, '加个造型分类')
  await expect(panel.getByText('好的，已起草，请确认。')).toBeVisible()
  // 首页"待你确认"里也有同一张卡，这里只点面板里的。
  const row = panel.locator(`[data-testid="draft-card"][data-draft-id="${draft.id}"]`)
  await row.getByTestId('draft-confirm').click()
  await expect(row.getByText('已确认')).toBeVisible()
  await expect(row.getByTestId('draft-confirm')).toHaveCount(0)

  // 后台没办成：服务端存下失败说明，红字显示，可以接着说。
  await sayToAi(page, '再查一下')
  await expect(panel.getByText('AI 响应超时，请重试')).toBeVisible()
  await expect(panel.getByTestId('ai-thinking')).toHaveCount(0)
  await sayToAi(page, '今天实收多少')
  await expect(panel.getByText('今天实收 ¥0。')).toBeVisible()
  // 第一句是新对话；后面每句只发这一句，带上服务端给的对话编号，前文由服务端取。
  expect(bodies[0]!.conversation_id).toBeUndefined()
  expect(bodies[2]).toMatchObject({ conversation_id: CONVERSATION, content: '今天实收多少' })
  expect(bodies[2]).not.toHaveProperty('messages')
  await expect(panel.getByTestId('ai-history-trigger')).toHaveText('加个造型分类')
})

test('在对话里确认草稿：结果转进对话显示成一行灰字，AI 接着说的话等它办完再出', async ({ page }) => {
  const { draft } = await draftCategory('加个造型分类')
  const chat = await mockAiChat(page, () => ({ reply: '已起草，请确认。', drafts: [{ ...draft, preview_error: '' }], conversation_id: CONVERSATION, title: '加个造型分类' }))
  await loginOwner(page)
  const panel = await sayToAi(page, '加个造型分类')
  await expect(panel.getByText('已起草，请确认。')).toBeVisible()
  // 确认后后端把结果放进这个对话的收件箱，AI 接着办：先说还在办，办完才有结果说明和回话。
  chat.conversations.get(CONVERSATION)!.pendingPolls = 1
  chat.later.set(CONVERSATION, [mockAiMessage('event', `${draft.summary}已确认`), mockAiMessage('assistant', '分类建好了。')])
  await panel.locator(`[data-testid="draft-card"][data-draft-id="${draft.id}"]`).getByTestId('draft-confirm').click()
  await expect(panel.getByTestId('ai-event')).toHaveText(`${draft.summary}已确认`)
  await expect(panel.getByText('分类建好了。')).toBeVisible()
  await expect(panel.getByTestId('ai-thinking')).toHaveCount(0)
})

test('修改：在面板里说怎么改，发给 AI 的话带上草稿编号；没发成时重说仍带编号', async ({ page }) => {
  const { draft } = await draftCategory()
  let sent = ''
  let draftID = ''
  let calls = 0
  await mockAiChat(page, (body) => {
    sent = body.sent ?? ''
    draftID = body.draft_id ?? ''
    if (++calls === 1) return { status: 503, detail: 'AI 未启用' }
    if (calls === 2) return { reply: 'AI 响应超时，请重试', failed: true }
    return { reply: '改好了。' }
  })
  await loginOwner(page, '/')
  await openInbox(page, draft.id)
  await card(page, draft.id).getByTestId('draft-modify').click()
  const panel = aiPanel(page)
  await expect(panel.getByTestId('ai-editing')).toContainText(draft.summary)
  // 正在改草稿时不列常用的事，免得点了「今天收了多少」被当成改这张草稿。
  await expect(panel.getByTestId('ai-quick')).toHaveCount(0)
  for (const expected of ['AI 未启用', 'AI 响应超时，请重试']) {
    await sayToAi(page, '业绩算八成')
    await expect(panel.getByText(expected)).toBeVisible()
    await expect(panel.getByTestId('ai-editing')).toContainText(draft.summary)
  }
  await sayToAi(page, '业绩算八成')
  await expect(panel.getByText('改好了。')).toBeVisible()
  expect(calls).toBe(3)
  expect(sent).toContain(draft.id)
  expect(sent).toContain('业绩算八成')
  // 草稿是之前起草的，后端凭 draft_id 才允许这次对话改它。
  expect(draftID).toBe(draft.id)
  await expect(panel.getByTestId('ai-editing')).toHaveCount(0)
})

test('修改新建顾客草稿：直接弹表单改，卡片标题跟着改，确认后按改后的内容建档', async ({ page }) => {
  const token = await ownerToken()
  const before = `顾客${uniqueSuffix()}`
  const after = `顾客${uniqueSuffix()}`
  const phone = uniquePhone()
  const draft = await api<Draft>(token, 'create_draft', {
    operation: 'create_customer',
    params: { name: before, phone, gender: 'female' },
    utterance: `新建顾客${before}`,
    summary: `新建顾客：${before}，女`
  })
  await loginOwner(page, '/')
  await openInbox(page, draft.id)
  await card(page, draft.id).getByTestId('draft-modify').click()
  await expect(aiPanel(page)).toHaveCount(0)
  const modal = page.getByRole('dialog', { name: '修改新建顾客草稿' })
  await expect(modal.getByLabel('姓名')).toHaveValue(before)
  await modal.getByLabel('姓名').fill(after)
  await modal.getByRole('radio', { name: '男客' }).click()
  await modal.getByTestId('draft-edit-save').click()
  await expect(modal).toHaveCount(0)
  await expect(card(page, draft.id).getByTestId('draft-summary')).toHaveText(`新建顾客：${after}，男`)
  await card(page, draft.id).getByTestId('draft-confirm').click()
  // 待确认页默认只列未处理的，确认后卡片离开列表；状态用接口核对。
  await expect(card(page, draft.id)).toHaveCount(0)
  const { drafts } = await api<{ drafts: (Draft & { params: { name: string, phone: string, gender: string } })[] }>(token, 'list_drafts', { status: 'decided' })
  const done = drafts.find(d => d.id === draft.id)!
  expect(done.status).toBe('confirmed_modified')
  expect(done.params).toMatchObject({ name: after, phone, gender: 'male' })
})

test('修改开单草稿：表单带出顾客、项目和各岗位的人，只改「指定」保存后其余参数原样', async ({ page }) => {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const first = await createPosition(token, `草稿岗位甲${suffix}`)
  const second = await createPosition(token, `草稿岗位乙${suffix}`)
  const [stylist, assistant] = [await hire('发型师'), await hire('发型师')]
  const itemName = `草稿项目${suffix}`
  const item = await createItem(token, {
    name: itemName,
    price: '66.00',
    positions: [{ position_id: first.id, required: true }, { position_id: second.id, required: false }]
  })
  const customerName = `草稿顾客${suffix}`
  const customer = await createCustomer(token, customerName, { phone: uniquePhone() })
  const items = [{ item_id: item.id, staff: [{ slot: 1, staff_id: stylist.id }, { slot: 2, staff_id: assistant.id }] }]
  const draft = await api<Draft>(token, 'create_draft', {
    operation: 'open_order',
    params: { customer_id: customer.id, gender: 'female', designated: false, items },
    utterance: `${customerName}做${itemName}`,
    summary: `开单：${customerName}，${itemName}`
  })
  await loginOwner(page, '/')
  await openInbox(page, draft.id)
  await card(page, draft.id).getByTestId('draft-modify').click()
  const modal = page.getByRole('dialog', { name: '修改开单草稿' })
  await expect(modal.getByTestId('draft-edit-customer')).toHaveText(customerName)
  await expect(modal.getByLabel('项目1岗位1员工')).toContainText(stylist.name)
  await expect(modal.getByLabel('项目1岗位2员工')).toContainText(assistant.name)
  await modal.getByRole('checkbox', { name: '顾客指定' }).click()
  await modal.getByTestId('draft-edit-save').click()
  await expect(modal).toHaveCount(0)
  // 点开后标题是代码按参数算的，改过的摘要写在下面。
  await expect(card(page, draft.id).getByTestId('draft-ai-summary')).toHaveText(`AI 摘要：开单：${customerName}，${itemName}，指定`)
  const { drafts } = await api<{ drafts: (Draft & { params: object })[] }>(token, 'list_drafts', {})
  expect(drafts.find(d => d.id === draft.id)!.params).toEqual({ customer_id: customer.id, gender: 'female', designated: true, items })
})

test('Ctrl K：输入页面名回车仍打开页面，点「问 AI」才交给 AI', async ({ page }) => {
  await mockAiChat(page, () => ({ reply: '收到。' }))
  await loginOwner(page)
  const input = page.getByPlaceholder('搜索顾客、员工、设置、页面，或向 AI 发送指令')

  await page.keyboard.press('Control+k')
  await input.fill('收银')
  await expect(page.locator('[role=option][data-highlighted]')).toHaveText(/收银/)
  // 列表在输入后几十毫秒内还会重排，这时的回车可能落空（组件行为，真人选字后再回车碰不到）；落空就再按一次。
  await expect(async () => {
    if (!page.url().endsWith('/cashier')) await input.press('Enter')
    await expect(page).toHaveURL(/\/cashier$/, { timeout: 1000 })
  }).toPass()

  await page.keyboard.press('Control+k')
  await input.fill('明天下午谁有空')
  await page.getByRole('button', { name: /^问 AI：明天下午谁有空/ }).click()
  await expect(aiPanel(page).getByText('收到。')).toBeVisible()
})

test('换人登录后看不到上一个人的 AI 对话', async ({ page }) => {
  await mockAiChat(page, () => ({ reply: '上一个人的回复' }))
  const stylist = await hire('发型师')
  await loginOwner(page)
  await sayToAi(page, '老板的问题')
  await expect(aiPanel(page).getByText('上一个人的回复')).toBeVisible()
  await page.keyboard.press('Escape')

  // 在页面里退出再登录，不整页刷新，前一个人的对话还在内存里。
  await switchUser(page, stylist.account, stylist.password)
  await sayToAi(page, '你好')
  await expect(aiPanel(page).getByTestId('ai-entry')).toHaveCount(2)
  await expect(aiPanel(page).getByText('老板的问题')).toHaveCount(0)
})

test('对话里的草稿卡片是旧版本时不能确认，要去看最新内容', async ({ page }) => {
  const { token, draft } = await draftCategory()
  // 回复之后草稿又被改过：对话里的卡片还是旧内容。
  await api(token, 'update_draft_params', { id: draft.id, params: { name: `分类${uniqueSuffix()}` }, summary: '改了分类名' })
  await mockAiChat(page, () => ({ reply: '已起草。', drafts: [{ ...draft, preview_error: '' }] }))
  await loginOwner(page)
  await sayToAi(page, '加一个分类')
  const row = aiPanel(page).locator(`[data-testid="draft-card"][data-draft-id="${draft.id}"]`)
  await expect(row.getByTestId('draft-stale')).toBeVisible()
  await expect(row.getByTestId('draft-confirm')).toHaveCount(0)
})

test('AI 回了空话，后面的对话照常发，仍在同一个对话里', async ({ page }) => {
  const bodies: ChatBody[] = []
  await mockAiChat(page, (body) => {
    bodies.push(body)
    return { reply: bodies.length === 1 ? '' : '好的。', conversation_id: CONVERSATION, title: '第一句' }
  })
  await loginOwner(page)
  const panel = await sayToAi(page, '第一句')
  await expect(panel.getByTestId('ai-entry')).toHaveCount(2)
  await sayToAi(page, '第二句')
  await expect(panel.getByText('好的。')).toBeVisible()
  expect(bodies[1]).toMatchObject({ conversation_id: CONVERSATION, content: '第二句' })
})

test('AI 还在回上一句时说的话放进输入框；开新对话后迟到的回复不再出现', async ({ page }) => {
  const held = deferred()
  let calls = 0
  let lastBody: ChatBody | undefined
  await mockAiChat(page, async (body) => {
    lastBody = body
    if (++calls === 1) {
      await held.promise
      return { reply: '迟到的回复', conversation_id: CONVERSATION, title: '第一句' }
    }
    return { reply: '新回复' }
  })
  await loginOwner(page)
  const panel = await sayToAi(page, '第一句')
  await expect(panel.getByTestId('ai-thinking')).toBeVisible()

  // 关掉面板，从 Ctrl K 又交给 AI 一句：上一句还没回完，这句放进面板输入框，不丢。
  await page.keyboard.press('Escape')
  await page.keyboard.press('Control+k')
  const search = page.getByPlaceholder('搜索顾客、员工、设置、页面，或向 AI 发送指令')
  await search.fill('第二句')
  await page.getByRole('button', { name: /^问 AI：第二句/ }).click()
  await expect(panel.getByTestId('ai-input')).toHaveValue('第二句')

  // 开新对话，再放出上一句的回复：不能出现在新对话里，也不能把新对话接到旧对话上。
  await panel.getByRole('button', { name: '新对话' }).click()
  await expect(panel.getByTestId('ai-thinking')).toHaveCount(0)
  const late = page.waitForResponse('**/api/ops/send_ai_message')
  held.resolve()
  await late
  await sayToAi(page, '第三句')
  await expect(panel.getByText('新回复')).toBeVisible()
  await expect(panel.getByText('迟到的回复')).toHaveCount(0)
  await expect(panel.getByTestId('ai-entry')).toHaveCount(2)
  expect(lastBody?.conversation_id).toBeUndefined()
})

test('面板空着时列常用的事：开单先填开头和提示，补完再发；问数的直接发；按权限出', async ({ page }) => {
  const bodies: ChatBody[] = []
  await mockAiChat(page, (body) => {
    bodies.push(body)
    return { reply: '收到。' }
  })
  await loginOwner(page)
  await page.getByTestId('ai-fab').click()
  const panel = aiPanel(page)
  const quick = panel.getByTestId('ai-quick')
  await expect(quick.getByRole('button')).toHaveText(['开单', '预约', '会员卡充值', '今日实收'])

  // 输入框里已经打了字：点「开单」不覆盖，把开头加在前面。
  const input = panel.getByTestId('ai-input')
  await input.fill('陈女士')
  await quick.getByRole('button', { name: '开单' }).click()
  await expect(input).toHaveValue('开单：陈女士')
  await input.fill('')
  await quick.getByRole('button', { name: '开单' }).click()
  await expect(input).toHaveValue('开单：')
  await expect(input).toBeFocused()
  await expect(panel.getByTestId('ai-starter')).toContainText('输入顾客、项目和服务人员')
  await input.pressSequentially('陈女士 剪发')
  await input.press('Enter')
  await expect(panel.getByText('收到。')).toBeVisible()
  expect(bodies[0]!.content).toBe('开单：陈女士 剪发')
  await expect(panel.getByTestId('ai-starter')).toHaveCount(0)

  await panel.getByRole('button', { name: '新对话' }).click()
  await quick.getByRole('button', { name: '今日实收' }).click()
  await expect.poll(() => bodies.length).toBe(2)
  expect(bodies[1]!.content).toBe('查询今日实收，按付款方式列出')
})

test('全屏时常用的事按类列：换一类换一列，换一条只换开头', async ({ page }) => {
  const bodies: ChatBody[] = []
  await mockAiChat(page, (body) => {
    bodies.push(body)
    return { reply: '收到。' }
  })
  await loginOwner(page)
  await page.getByTestId('ai-fab').click()
  const panel = aiPanel(page)
  await panel.getByTestId('ai-expand').click()
  const groups = panel.getByTestId('ai-quick-groups')
  const quick = panel.getByTestId('ai-quick')
  const input = panel.getByTestId('ai-input')
  await expect(groups.getByRole('button')).toHaveText(['开单', '预约', '会员', '经营', '定时任务'])
  await expect(groups.getByRole('button', { name: '开单' })).toHaveAttribute('aria-pressed', 'true')

  await quick.getByRole('button', { name: '给顾客开单' }).click()
  await expect(input).toBeFocused()
  await input.pressSequentially('陈女士')
  await groups.getByRole('button', { name: '会员' }).click()
  await quick.getByRole('button', { name: '会员卡充值' }).click()
  await expect(input).toHaveValue('充值：陈女士')
  await expect(panel.getByTestId('ai-starter')).toContainText('输入顾客和金额')
  // 展开动画完了再量：换类、提示出现和收起时输入卡都不跳。
  const top = async () => (await panel.getByTestId('ai-composer').boundingBox())!.y
  const before = await top()
  await input.fill('')

  await groups.getByRole('button', { name: '经营' }).click()
  await expect(panel.getByTestId('ai-starter')).toHaveCount(0)
  expect(await top()).toBe(before)
  await quick.getByRole('button', { name: '查询今日实收' }).click()
  await expect.poll(() => bodies.length).toBe(1)
  expect(bodies[0]!.content).toBe('查询今日实收，按付款方式列出')
  await expect(groups).toHaveCount(0)
})

test('面板常用的事按权限出：发型师没有充值和报表', async ({ page }) => {
  await loginRole(page, '发型师')
  await page.getByTestId('ai-fab').click()
  const quick = aiPanel(page).getByTestId('ai-quick')
  await expect(quick.getByRole('button', { name: '会员卡充值' })).toHaveCount(0)
  await expect(quick.getByRole('button', { name: '今日实收' })).toHaveCount(0)
})

test('历史对话：分组列出，打开接着聊带上对话编号；归档后从列表里去掉，在已归档里能取消归档', async ({ page }) => {
  const { draft } = await draftCategory()
  const now = new Date()
  const older = new Date(now.getTime() - 30 * 86400000)
  const OLD = '00000000-0000-4000-8000-000000000002'
  const list = {
    active: [
      { id: CONVERSATION, title: '今天的对话', updated_at: now.toISOString(), archived: false },
      { id: OLD, title: '上个月的对话', updated_at: older.toISOString(), archived: false }
    ],
    archived: [] as { id: string, title: string, updated_at: string, archived: boolean }[]
  }
  const queries: string[] = []
  await page.route('**/api/ops/list_ai_conversations', async (route) => {
    const body = route.request().postDataJSON()
    if (body.q) queries.push(body.q)
    const rows = body.archived ? list.archived : list.active
    await route.fulfill({ json: { conversations: rows.filter(c => !body.q || c.title.includes(body.q)) } })
  })
  await page.route('**/api/ops/archive_ai_conversation', async (route) => {
    const moved = list.active.splice(list.active.findIndex(c => c.id === route.request().postDataJSON().id), 1)[0]!
    list.archived.push({ ...moved, archived: true })
    await route.fulfill({ json: { ...moved, archived: true } })
  })
  await page.route('**/api/ops/unarchive_ai_conversation', async (route) => {
    const moved = list.archived.splice(list.archived.findIndex(c => c.id === route.request().postDataJSON().id), 1)[0]!
    list.active.push({ ...moved, archived: false })
    await route.fulfill({ json: { ...moved, archived: false } })
  })
  const bodies: ChatBody[] = []
  const chat = await mockAiChat(page, (body) => {
    bodies.push(body)
    return { reply: '接着说。' }
  }, {
    [OLD]: {
      title: '上个月的对话',
      // 上次说的话还在办：打开时先等，办完才出回话。
      pendingPolls: 1,
      messages: [
        mockAiMessage('user', '加个分类', { created_at: older.toISOString() }),
        mockAiMessage('assistant', '已起草。', { created_at: older.toISOString(), drafts: [{ ...draft, preview_error: '' }] })
      ]
    }
  })
  chat.later.set(OLD, [mockAiMessage('assistant', '后来办完的回话')])
  await loginOwner(page)
  await page.getByTestId('ai-fab').click()
  const panel = aiPanel(page)
  await expect(panel.getByTestId('ai-history-trigger')).toHaveText('新的 AI 对话')

  await panel.getByTestId('ai-history-trigger').click()
  const history = page.getByTestId('ai-history')
  await expect(history.getByText('今天', { exact: true })).toBeVisible()
  await expect(history.getByText('更早', { exact: true })).toBeVisible()
  await expect(history.getByTestId('ai-history-item')).toHaveCount(2)
  // 搜索平时是右上角的放大镜，点了才出输入框。
  await history.getByTestId('ai-history-search-open').click()
  await history.getByTestId('ai-history-search').fill('上个月')
  await expect(history.getByTestId('ai-history-item')).toHaveCount(1)
  expect(queries).toContain('上个月')

  // 打开旧对话：消息和草稿卡片都在，草稿按现在的状态显示（这张还没确认，能确认）。
  await history.getByRole('button', { name: '上个月的对话' }).click()
  await expect(history).toHaveCount(0)
  await expect(panel.getByTestId('ai-history-trigger')).toHaveText('上个月的对话')
  await expect(panel.getByText('后来办完的回话')).toBeVisible()
  await expect(panel.getByTestId('ai-entry')).toHaveCount(3)
  await expect(panel.locator(`[data-testid="draft-card"][data-draft-id="${draft.id}"]`).getByTestId('draft-confirm')).toBeVisible()
  await sayToAi(page, '再加一个')
  await expect(panel.getByText('接着说。')).toBeVisible()
  expect(bodies[0]).toMatchObject({ conversation_id: OLD, content: '再加一个' })

  // 归档正开着的对话：列表里去掉，面板换成新对话。
  await panel.getByTestId('ai-history-trigger').click()
  const row = history.getByTestId('ai-history-item').filter({ hasText: '上个月的对话' })
  await row.hover()
  await row.getByRole('button', { name: '归档' }).click()
  await expect(history.getByTestId('ai-history-item')).toHaveCount(1)
  await expect(panel.getByTestId('ai-entry')).toHaveCount(0)
  await expect(panel.getByTestId('ai-history-trigger')).toHaveText('新的 AI 对话')

  await history.getByTestId('ai-history-archived').click()
  const archivedRow = history.getByTestId('ai-history-item').filter({ hasText: '上个月的对话' })
  await expect(archivedRow).toHaveCount(1)
  await archivedRow.hover()
  await archivedRow.getByRole('button', { name: '取消归档' }).click()
  await expect(history.getByText('暂无归档的对话')).toBeVisible()
  await history.getByTestId('ai-history-archived').click()
  await expect(history.getByTestId('ai-history-item')).toHaveCount(2)
})

test('AI 面板全屏和侧栏一键切换，刷新后照上次的样子', async ({ page }) => {
  await loginOwner(page)
  await page.getByTestId('ai-fab').click()
  const panel = aiPanel(page)
  // 打开时在滑出动画里量的宽度可能差零点几像素，退出全屏后比它宽不超过 1px 就算回到侧栏。
  const narrow = (await panel.boundingBox())!.width
  await panel.getByRole('button', { name: '全屏' }).click()
  await expect(panel.getByRole('button', { name: '退出全屏' })).toBeVisible()
  await expect.poll(async () => (await panel.boundingBox())!.width).toBeGreaterThan(narrow + 200)

  await page.reload()
  await page.getByTestId('ai-fab').click()
  await expect(panel.getByRole('button', { name: '退出全屏' })).toBeVisible()
  await panel.getByRole('button', { name: '退出全屏' }).click()
  await expect(panel.getByRole('button', { name: '全屏' })).toBeVisible()
  await expect.poll(async () => (await panel.boundingBox())!.width).toBeLessThanOrEqual(narrow + 1)
})

test('先点的历史对话迟到时不盖住后点的；换人登录后历史列表不留上一个人的', async ({ page }) => {
  const now = new Date().toISOString()
  const A = '00000000-0000-4000-8000-00000000000a'
  const B = '00000000-0000-4000-8000-00000000000b'
  const held = deferred()
  await page.route('**/api/ops/list_ai_conversations', route => route.fulfill({ json: { conversations: [
    { id: A, title: '对话甲', updated_at: now, archived: false },
    { id: B, title: '对话乙', updated_at: now, archived: false }
  ] } }))
  await page.route('**/api/ops/get_ai_conversation', async (route) => {
    const id = route.request().postDataJSON().id
    if (id === A) await held.promise
    const name = id === A ? '甲' : '乙'
    await route.fulfill({ json: { id, title: `对话${name}`, archived: false, pending: false, messages: [
      mockAiMessage('user', `${name}的问题`, { id: `${name}1`, created_at: now })
    ] } })
  })
  const stylist = await hire('发型师')
  await loginOwner(page)
  await page.getByTestId('ai-fab').click()
  const panel = aiPanel(page)
  const history = page.getByTestId('ai-history')
  // 不等滑出动画完就点历史：动画结束时不能把焦点抢回输入框、关掉刚打开的下拉。
  await panel.getByTestId('ai-history-trigger').click()
  await history.getByRole('button', { name: '对话甲' }).click()
  await panel.getByTestId('ai-history-trigger').click()
  await history.getByRole('button', { name: '对话乙' }).click()
  await expect(panel.getByText('乙的问题')).toBeVisible()
  const late = page.waitForResponse('**/api/ops/get_ai_conversation')
  held.resolve()
  await late
  await expect(panel.getByText('甲的问题')).toHaveCount(0)
  await expect(panel.getByTestId('ai-history-trigger')).toHaveText('对话乙')
  // 点面板的关闭按钮关面板：Esc 要看焦点落在哪一层，点完历史下拉后不稳。
  await panel.getByRole('button', { name: '关闭', exact: true }).click()
  await expect(panel).toHaveCount(0)

  await page.unroute('**/api/ops/list_ai_conversations')
  await switchUser(page, stylist.account, stylist.password)
  await page.getByTestId('ai-fab').click()
  await expect(panel.getByTestId('ai-history-trigger')).toHaveText('新的 AI 对话')
  await expect(panel.getByTestId('ai-entry')).toHaveCount(0)
  await panel.getByTestId('ai-history-trigger').click()
  await expect(history.getByText('暂无对话')).toBeVisible()
})

test('撤回和修改自己说的话：撤回删掉这句和之后的；修改在原处改，一次发出', async ({ page }) => {
  const bodies: ChatBody[] = []
  let said = 0
  const chat = await mockAiChat(page, (body) => {
    bodies.push(body)
    said++
    return { reply: `回${said}`, conversation_id: CONVERSATION, title: '第一句' }
  })
  const userIds = () => chat.conversations.get(CONVERSATION)!.messages.filter(m => m.role === 'user').map(m => m.id)
  const rewinds: { id: string, message_id: string }[] = []
  const rewound: string[][] = []
  await page.route('**/api/ops/rewind_ai_conversation', async (route) => {
    const body = route.request().postDataJSON()
    rewinds.push(body)
    rewound.push(userIds())
    const conversation = chat.conversations.get(body.id)!
    conversation.messages = conversation.messages.slice(0, conversation.messages.findIndex(m => m.id === body.message_id))
    const emptied = conversation.messages.length === 0
    if (emptied) chat.conversations.delete(body.id)
    await route.fulfill({ json: { conversation_id: body.id, emptied } })
  })
  await loginOwner(page)
  const panel = await sayToAi(page, '第一句')
  await expect(panel.getByText('回1')).toBeVisible()
  await sayToAi(page, '第二句')
  await expect(panel.getByText('回2')).toBeVisible()
  await expect(panel.getByTestId('ai-entry')).toHaveCount(4)

  // 撤回第二句：它和 AI 的回话都没了，前面的留着。
  const second = panel.locator('[data-role="user"]').nth(1)
  await second.hover()
  await second.getByTestId('ai-rewind').click()
  await expect(panel.getByTestId('ai-entry')).toHaveCount(2)
  expect(rewinds[0]).toEqual({ id: CONVERSATION, message_id: rewound[0]![1] })

  // 修改第一句：气泡原位变成输入框；Esc 取消不动原来的问答，也不关面板。
  const first = panel.locator('[data-role="user"]').first()
  const input = panel.getByTestId('ai-revise-input')
  await first.hover()
  await first.getByTestId('ai-revise').click()
  await expect(input).toHaveValue('第一句')
  await expect(input).toBeFocused()
  await input.fill('不要了')
  await input.press('Escape')
  await expect(input).toHaveCount(0)
  await expect(panel.getByTestId('ai-entry')).toHaveText([/第一句/, /回1/])

  // 改完回车就发出：带着对话编号和被改的那句，不用再到底部输入框里按发送，也不另调撤回。
  const firstId = userIds()[0]
  await first.hover()
  await first.getByTestId('ai-revise').click()
  await input.fill('第一句改了')
  await input.press('Enter')
  await expect(panel.getByText('回3')).toBeVisible()
  await expect(panel.getByTestId('ai-entry')).toHaveText([/第一句改了/, /回3/])
  await expect(panel.getByTestId('ai-input')).toHaveValue('')
  expect(rewinds).toHaveLength(1)
  expect(bodies[2]).toEqual({ conversation_id: CONVERSATION, content: '第一句改了', replace_message_id: firstId, context: { page: '今天', date: expect.any(String) } })
})

test('没发成的话只能复制，不能撤回和修改', async ({ page }) => {
  await mockAiChat(page, () => ({ status: 503, detail: 'AI 未启用' }))
  await loginOwner(page)
  const panel = await sayToAi(page, '没发成')
  const asked = panel.locator('[data-role="user"]').first()
  await asked.hover()
  await expect(asked.getByRole('button', { name: '复制' })).toBeVisible()
  await expect(asked.getByTestId('ai-rewind')).toHaveCount(0)
  await expect(asked.getByTestId('ai-revise')).toHaveCount(0)
})

// #627：回话里的加粗、列表照样排出来，尖括号和脚本当字显示。
test('AI 回话的加粗和列表排好版，带脚本的原话当字显示', async ({ page }) => {
  const reply = '今天实收 **¥1,280**：\n- 现金 ¥300\n- 微信 ¥980\n\n顾客备注：<script>window.__injected = 1</script>'
  await mockAiChat(page, () => ({ reply, conversation_id: CONVERSATION }))
  await loginOwner(page)
  await sayToAi(page, '今日实收')
  const answer = aiPanel(page).getByTestId('ai-reply')
  await expect(answer.locator('strong')).toHaveText('¥1,280')
  await expect(answer.getByRole('listitem')).toHaveText(['现金 ¥300', '微信 ¥980'])
  await expect(answer).toContainText('顾客备注：<script>window.__injected = 1</script>')
  await expect(answer).not.toContainText('**')
  expect(await page.evaluate(() => (window as unknown as { __injected?: number }).__injected)).toBeUndefined()
})

// #464：AI 边想边说。流里的事件一次给完、不发 done，流结束后面板退回轮询，轮询放行前能看到流式显示的样子。
test('流里的字先显示，重试清掉重来，计划清单和转圈旁写正在做什么；存库后换成记录里的回答', async ({ page }) => {
  const { conversations } = await mockAiChat(page, () => ({ reply: '张三今天下午三点有预约。', conversation_id: CONVERSATION, pendingPolls: 1000 }))
  let auth: string | undefined
  await page.route(`**/api/ai/conversations/${CONVERSATION}/stream`, async (route) => {
    auth = route.request().headers().authorization
    await route.fulfill({
      headers: { 'Content-Type': 'text/event-stream' },
      body: ': keep-alive\n\n' + sse([['delta', { text: '先说错的' }], ['reset', {}], ['delta', { text: '我先查一下' }], ['plan', { items: [{ step: '查张三的预约', status: 'done' }, { step: '告诉店长几点', status: 'in_progress' }] }], ['tool', { label: '查预约' }], ['delta', { text: '张三今天' }], ['delta', { text: '下午' }]])
    })
  })
  await loginOwner(page)
  const panel = await sayToAi(page, '张三今天几点来')
  // 调工具前的过渡话（我先查一下）在工具开始时清掉，只留工具之后的回答。
  await expect(panel.getByTestId('ai-streaming')).toHaveText('张三今天下午')
  await expect(panel.getByTestId('ai-thinking')).toHaveText('处理中…')
  const plan = panel.getByTestId('ai-plan').getByRole('listitem')
  await expect(plan).toHaveText(['查张三的预约', '告诉店长几点'])
  await expect(plan.nth(0)).toHaveAttribute('data-status', 'done')
  await expect(plan.nth(1)).toHaveAttribute('data-status', 'in_progress')
  expect(auth).toMatch(/^Bearer /)

  conversations.get(CONVERSATION)!.pendingPolls = 0
  await expect(panel.getByText('张三今天下午三点有预约。')).toBeVisible()
  await expect(panel.getByTestId('ai-streaming')).toHaveCount(0)
  await expect(panel.getByTestId('ai-thinking')).toHaveCount(0)
  await expect(panel.getByTestId('ai-plan')).toHaveCount(0)
  await expect(panel.getByTestId('ai-entry')).toHaveCount(2)
})

// 1×1 的 PNG，模拟 AI 分析时画的图。
const PIXEL = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64')

test('AI 写代码分析过数据：回答下面有图，点开放大；一行说明分析了哪些数据，展开看代码和结果', async ({ page }) => {
  const image = '00000000-0000-4000-8000-0000000000a1'
  const analysis = {
    id: '00000000-0000-4000-8000-0000000000b1',
    datasets: ['orders', 'payments'],
    code: 'import pandas as pd\nprint(len(orders))',
    output: '共 3 单',
    exit_code: 0,
    timed_out: false,
    truncated: false,
    created_at: new Date().toISOString(),
    images: [{ id: image, title: '每周收款', created_at: new Date().toISOString() }]
  }
  await mockAiChat(page, () => ({ reply: '上个月一共 3 单。', analyses: [analysis], conversation_id: CONVERSATION }))
  // 第一次读图失败，点一下重读。
  let auth: string | undefined
  let reads = 0
  await page.route(`**/api/ai/conversations/${CONVERSATION}/images/${image}`, (route) => {
    auth = route.request().headers()['authorization']
    if (++reads === 1) return route.fulfill({ status: 500, body: '' })
    return route.fulfill({ contentType: 'image/png', body: PIXEL })
  })
  await loginOwner(page)
  const panel = await sayToAi(page, '上个月多少单')
  const block = panel.getByTestId('ai-analysis')
  await expect(block.getByTestId('ai-analysis-image')).toHaveText('图片加载失败，点击重试')
  await block.getByRole('button', { name: '重新加载图片：每周收款' }).click()
  await expect(block.getByRole('img', { name: '每周收款' })).toBeVisible()
  expect(auth).toMatch(/^Bearer /)

  await expect(block.getByTestId('ai-analysis-summary')).toHaveText('AI 代码分析：订单、收款数据')
  await expect(block.getByTestId('ai-analysis-code')).toBeHidden()
  await block.getByTestId('ai-analysis-summary').click()
  await expect(block.getByTestId('ai-analysis-code')).toContainText('print(len(orders))')
  await expect(block.getByTestId('ai-analysis-output')).toHaveText('共 3 单')

  await block.getByRole('button', { name: '查看大图：每周收款' }).click()
  await expect(page.getByTestId('ai-analysis-zoomed')).toBeVisible()
})

test('正在调工具时转圈旁写工具名，之前的过渡话不再显示', async ({ page }) => {
  await mockAiChat(page, () => ({ reply: '查好了。', conversation_id: CONVERSATION, pendingPolls: 1000 }))
  await page.route(`**/api/ai/conversations/${CONVERSATION}/stream`, route => route.fulfill({
    headers: { 'Content-Type': 'text/event-stream' },
    body: sse([['delta', { text: '我先查一下' }], ['tool', { label: '查预约' }]])
  }))
  await loginOwner(page)
  const panel = await sayToAi(page, '张三今天几点来')
  await expect(panel.getByTestId('ai-thinking')).toHaveText('正在查预约…')
  await expect(panel.getByTestId('ai-streaming')).toHaveCount(0)
})

test('流连不上时照旧每秒取一次对话，回答照样出来', async ({ page }) => {
  await mockAiChat(page, () => ({ reply: '好的，记下了。', conversation_id: CONVERSATION, pendingPolls: 2 }))
  let streams = 0
  await page.route('**/api/ai/conversations/*/stream', async (route) => {
    streams++
    await route.fulfill({ status: 503, json: { detail: 'unavailable' } })
  })
  await loginOwner(page)
  const panel = await sayToAi(page, '记一下')
  await expect(panel.getByText('好的，记下了。')).toBeVisible()
  await expect(panel.getByTestId('ai-streaming')).toHaveCount(0)
  expect(streams).toBe(1)
})
