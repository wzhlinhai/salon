import { expect, test, type Page } from '@playwright/test'
import { api, apiLogin, cash, hire, login, owner, uniqueSuffix } from './helpers'

interface Draft { id: string, status: string, summary: string, version: number }

// 老板用接口起草一张新建项目分类的草稿，模拟 AI 起草的结果。
async function draftCategory(utterance = '加一个分类') {
  const token = await apiLogin(owner.account, owner.password)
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

interface ChatBody { conversation_id?: string, content: string, sent?: string, editing?: string, draft_id?: string }
const CONVERSATION = '00000000-0000-4000-8000-000000000001'

interface MockMessage { id: string, role: 'user' | 'assistant' | 'event', content: string, editing: string | null, created_at: string, drafts: unknown[], failed: boolean, analyses: unknown[] }
interface MockConversation { title: string, messages: MockMessage[], pendingPolls: number }
// AI 的回答：reply 是回话（failed 为 true 时是后台没办成的失败说明）；status 是发话接口本身出错。
type ChatAnswer = { reply: string, drafts?: unknown[], analyses?: unknown[], failed?: boolean, conversation_id?: string, title?: string, pendingPolls?: number } | { status: number, detail: string }

function mockMessage(role: MockMessage['role'], content: string, extra: Partial<MockMessage> = {}): MockMessage {
  return { id: crypto.randomUUID(), role, content, editing: null, created_at: new Date().toISOString(), drafts: [], failed: false, analyses: [], ...extra }
}

// 模拟员工对话：send_ai_message 存下这句话就返回，AI 的回答放进模拟的对话里；
// get_ai_conversation 取模拟的对话，pendingPolls 次之内还说在办（pending），之后才有回答。没模拟的对话照常请求后端。
async function mockChat(page: Page, answer: (body: ChatBody, n: number) => ChatAnswer | Promise<ChatAnswer>, seed: Record<string, MockConversation> = {}) {
  const conversations = new Map<string, MockConversation>(Object.entries(seed))
  const later = new Map<string, MockMessage[]>()
  let calls = 0
  await page.route('**/api/ops/send_ai_message', async (route) => {
    const body: ChatBody = route.request().postDataJSON()
    const result = await answer(body, ++calls)
    if ('status' in result) {
      await route.fulfill({ status: result.status, json: { detail: result.detail } })
      return
    }
    const id = result.conversation_id ?? body.conversation_id ?? crypto.randomUUID()
    const conversation = conversations.get(id) ?? { title: result.title ?? body.content.slice(0, 30), messages: [], pendingPolls: 0 }
    conversations.set(id, conversation)
    const asked = mockMessage('user', body.content, { editing: body.editing ?? null })
    conversation.messages.push(asked)
    conversation.pendingPolls = result.pendingPolls ?? 0
    later.set(id, [mockMessage('assistant', result.reply, { drafts: result.drafts ?? [], analyses: result.analyses ?? [], failed: result.failed ?? false })])
    await route.fulfill({ json: { conversation_id: id, message_id: asked.id, title: conversation.title } })
  })
  await page.route('**/api/ops/get_ai_conversation', async (route) => {
    const id: string = route.request().postDataJSON().id
    const conversation = conversations.get(id)
    if (!conversation) return route.fallback()
    const pending = conversation.pendingPolls > 0
    if (pending) {
      conversation.pendingPolls--
    } else {
      conversation.messages.push(...later.get(id) ?? [])
      later.delete(id)
    }
    await route.fulfill({ json: { id, title: conversation.title, archived: false, pending, messages: conversation.messages } })
  })
  return { conversations, later }
}

function aiPanel(page: Page) {
  return page.getByRole('dialog', { name: '问 AI' })
}

// 从右下角的 AI 按钮打开面板（已打开就直接说），在面板里说一句。
async function sayToAi(page: Page, text: string) {
  const panel = aiPanel(page)
  if (!await panel.isVisible()) await page.getByTestId('ai-fab').click()
  await panel.getByTestId('ai-input').fill(text)
  await panel.getByTestId('ai-input').press('Enter')
}

test('待处理：草稿卡写清发起人、原话和 AI 理解的结果，确认后计数减一并真正执行', async ({ page }) => {
  // 提醒另有测试；这里不让门店 AI 的提醒混进计数。
  await page.route('**/api/ops/list_my_reminders', route => route.fulfill({ json: { unread_count: 0, items: [] } }))
  const { token, name, draft } = await draftCategory('加一个烫染护理的分类')
  await login(page, owner.account, owner.password)
  const before = await pendingCount(token)
  const nav = page.getByTestId('inbox-nav')
  await expect(nav.getByTestId('inbox-count')).toHaveText(`${before} 件要处理`)

  await nav.getByText('待处理').click()
  await expect(page).toHaveURL(/\/inbox$/)
  const row = page.getByTestId('inbox-confirm').locator(`[data-testid="draft-card"][data-draft-id="${draft.id}"]`)
  await expect(row.getByTestId('draft-initiator')).toHaveText('王老板')
  await expect(row.getByTestId('draft-utterance')).toHaveText('“加一个烫染护理的分类”')
  await expect(row.getByTestId('draft-summary')).toHaveText(`新建项目分类「${name}」`)

  await row.getByTestId('draft-confirm').click()
  await expect(page.getByText('已确认').filter({ visible: true }).first()).toBeVisible()
  await expect(row).toHaveCount(0)
  if (before > 1) await expect(nav.getByTestId('inbox-count')).toHaveText(`${before - 1} 件要处理`)
  else await expect(nav.getByTestId('inbox-count')).toHaveCount(0)

  const { items: categories } = await api<{ items: { name: string }[] }>(token, 'list_item_categories', {})
  expect(categories.map(c => c.name)).toContain(name)

  const done = page.getByTestId('inbox-done')
  await done.locator('summary').click()
  await expect(done.locator(`[data-draft-id="${draft.id}"]`).getByText('已确认')).toBeVisible()
})

test('高风险草稿：卡片标出高风险，详情以代码算的标题和改前改后的数字为主，AI 摘要降为副标题', async ({ page }) => {
  await page.route('**/api/ops/list_my_reminders', route => route.fulfill({ json: { unread_count: 0, items: [] } }))
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const staff = await hire('发型师')
  const { customer } = await api<{ customer: { id: string } }>(token, 'create_customer', { name: `充值顾客${suffix}` })
  const type = await api<{ id: string }>(token, 'create_card_type', { name: `储值卡${suffix}`, kind: 'stored_value', validity_kind: 'none' })
  const card = await api<{ id: string }>(token, 'open_card', { customer_id: customer.id, card_type_id: type.id, principal: '100.00', bonus: '0.00', sales_staff_ids: [staff.id], payments: cash('100.00') })
  const draft = await api<Draft>(token, 'create_draft', {
    operation: 'recharge_card',
    params: { card_id: card.id, principal: '50.00', bonus: '0.00', sales_staff_ids: [staff.id], payments: cash('50.00') },
    utterance: '给他充五十',
    summary: '给顾客充值'
  })

  await login(page, owner.account, owner.password)
  await page.goto('/inbox')
  const row = page.getByTestId('inbox-confirm').locator(`[data-testid="draft-card"][data-draft-id="${draft.id}"]`)
  await expect(row.getByTestId('draft-high-risk')).toHaveText('高风险')
  await row.getByTestId('draft-summary').click()

  const detail = page.getByTestId('draft-detail').getByTestId('draft-card')
  await expect(detail.getByTestId('draft-summary')).toContainText('充值本金 ¥50.00')
  await expect(detail.getByTestId('draft-ai-summary')).toHaveText('AI 摘要：给顾客充值')
  await expect(detail.getByTestId('draft-preview-row').filter({ hasText: '本金' }).first()).toContainText('¥100.00 → ¥150.00')
  await expect(detail.getByTestId('draft-high-risk')).toBeVisible()
})

test('草稿组：按步列出要办的事，不能改；整组确认后每步都办成并打勾', async ({ page }) => {
  await page.route('**/api/ops/list_my_reminders', route => route.fulfill({ json: { unread_count: 0, items: [] } }))
  const token = await apiLogin(owner.account, owner.password)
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
  await login(page, owner.account, owner.password)
  await page.goto('/inbox')
  const row = card(page, draft.id)
  const steps = row.getByTestId('draft-step')
  await expect(steps).toHaveCount(2)
  // 操作说明只取第一句，后面带上要建的名字；确认前没有打勾。
  await expect(row.getByTestId('draft-step-title')).toHaveText(['新建项目类别并设置业绩比例', '新建项目'])
  await expect(steps.nth(0)).toContainText(category)
  await expect(steps.nth(1)).toContainText(item)
  await expect(row.getByLabel('已办成')).toHaveCount(0)
  await expect(row.getByTestId('draft-modify')).toHaveCount(0)
  await expect(row.getByTestId('draft-confirm')).toHaveText('整组确认')

  // 在详情里确认：详情是打开时取的那一份，确认后照样每步打勾。
  await row.getByTestId('draft-summary').click()
  const detail = page.getByTestId('draft-detail')
  await detail.getByTestId('draft-confirm').click()
  await expect(detail.getByLabel('已办成')).toHaveCount(2)
  await page.keyboard.press('Escape')
  await page.getByTestId('inbox-done').locator('summary').click()
  await expect(card(page, draft.id).getByLabel('已办成')).toHaveCount(2)

  const { items: categories } = await api<{ items: { id: string, name: string }[] }>(token, 'list_item_categories', {})
  const made = categories.find(c => c.name === category)
  expect(made).toBeTruthy()
  const { items } = await api<{ items: { name: string, category: { id: string } | null }[] }>(token, 'list_items', {})
  expect(items.find(i => i.name === item)?.category?.id).toBe(made?.id)
})

test('旧地址 /drafts、/reminders 跳到待处理', async ({ page }) => {
  await login(page, owner.account, owner.password)
  for (const old of ['/drafts', '/reminders']) {
    await page.goto(old)
    await expect(page).toHaveURL(/\/inbox$/)
    await expect(page.getByRole('heading', { level: 1, name: '待处理' })).toBeVisible()
  }
})

test('拒绝草稿必须写原因，拒绝后不执行并显示原因', async ({ page }) => {
  const { token, name, draft } = await draftCategory()
  await login(page, owner.account, owner.password)
  await page.goto('/inbox')
  const row = card(page, draft.id)
  await row.getByTestId('draft-reject').click()
  await expect(page.getByTestId('reject-submit')).toBeDisabled()
  await page.getByTestId('reject-reason').fill('分类重复了')
  await page.getByTestId('reject-submit').click()
  await expect(row).toHaveCount(0)

  await page.getByTestId('inbox-done').locator('summary').click()
  await expect(card(page, draft.id)).toContainText('已拒绝')
  await expect(card(page, draft.id)).toContainText('拒绝原因：分类重复了')
  const { items: categories } = await api<{ items: { name: string }[] }>(token, 'list_item_categories', {})
  expect(categories.map(c => c.name)).not.toContain(name)
})

test('首页指令框把话交给 AI，回复里的草稿可在面板里直接确认，后续追问带上前文', async ({ page }) => {
  const { draft } = await draftCategory('加个造型分类')
  const bodies: ChatBody[] = []
  await mockChat(page, (body, n) => {
    bodies.push(body)
    if (n === 1) return { reply: '好的，已起草，请确认。', drafts: [{ ...draft, preview_error: '' }], conversation_id: CONVERSATION, title: '加个造型分类', pendingPolls: 1 }
    if (n === 2) return { reply: 'AI 响应超时，请重试', failed: true }
    return { reply: '今天实收 ¥0。' }
  })
  await login(page, owner.account, owner.password)

  await sayToAi(page, '加个造型分类')
  const panel = aiPanel(page)
  await expect(panel.getByText('好的，已起草，请确认。')).toBeVisible()
  // 首页"待你确认"里也有同一张卡，这里只点面板里的。
  const row = panel.locator(`[data-testid="draft-card"][data-draft-id="${draft.id}"]`)
  await row.getByTestId('draft-confirm').click()
  await expect(row.getByText('已确认')).toBeVisible()
  await expect(row.getByTestId('draft-confirm')).toHaveCount(0)

  // 后台没办成：服务端存下失败说明，红字显示，可以接着说。
  await panel.getByTestId('ai-input').fill('再查一下')
  await panel.getByTestId('ai-input').press('Enter')
  await expect(panel.getByText('AI 响应超时，请重试')).toBeVisible()
  await expect(panel.getByTestId('ai-thinking')).toHaveCount(0)
  await panel.getByTestId('ai-input').fill('今天实收多少')
  await panel.getByTestId('ai-input').press('Enter')
  await expect(panel.getByText('今天实收 ¥0。')).toBeVisible()
  // 第一句是新对话；后面每句只发这一句，带上服务端给的对话编号，前文由服务端取。
  expect(bodies[0]!.conversation_id).toBeUndefined()
  expect(bodies[2]).toMatchObject({ conversation_id: CONVERSATION, content: '今天实收多少' })
  expect(bodies[2]).not.toHaveProperty('messages')
  await expect(panel.getByTestId('ai-history-trigger')).toHaveText('加个造型分类')
})

test('在对话里确认草稿：结果转进对话显示成一行灰字，AI 接着说的话等它办完再出', async ({ page }) => {
  const { draft } = await draftCategory('加个造型分类')
  const chat = await mockChat(page, () => ({ reply: '已起草，请确认。', drafts: [{ ...draft, preview_error: '' }], conversation_id: CONVERSATION, title: '加个造型分类' }))
  await login(page, owner.account, owner.password)
  await sayToAi(page, '加个造型分类')
  const panel = aiPanel(page)
  await expect(panel.getByText('已起草，请确认。')).toBeVisible()
  // 确认后后端把结果放进这个对话的收件箱，AI 接着办：先说还在办，办完才有结果说明和回话。
  chat.conversations.get(CONVERSATION)!.pendingPolls = 1
  chat.later.set(CONVERSATION, [mockMessage('event', `${draft.summary}已确认`), mockMessage('assistant', '分类建好了。')])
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
  await mockChat(page, (body) => {
    sent = body.sent ?? ''
    draftID = body.draft_id ?? ''
    if (++calls === 1) return { status: 503, detail: 'AI 未启用' }
    if (calls === 2) return { reply: 'AI 响应超时，请重试', failed: true }
    return { reply: '已改好。' }
  })
  await login(page, owner.account, owner.password)
  await page.goto('/inbox')
  await card(page, draft.id).getByTestId('draft-modify').click()
  const panel = aiPanel(page)
  await expect(panel.getByTestId('ai-editing')).toContainText(draft.summary)
  // 正在改草稿时不列常用的事，免得点了「今天收了多少」被当成改这张草稿。
  await expect(panel.getByTestId('ai-quick')).toHaveCount(0)
  await panel.getByTestId('ai-input').fill('业绩算八成')
  await panel.getByTestId('ai-input').press('Enter')
  await expect(panel.getByText('AI 未启用')).toBeVisible()
  await expect(panel.getByTestId('ai-editing')).toContainText(draft.summary)
  // 发出去了但后台没办成：同样还在改这张草稿。
  await panel.getByTestId('ai-input').fill('业绩算八成')
  await panel.getByTestId('ai-input').press('Enter')
  await expect(panel.getByText('AI 响应超时，请重试')).toBeVisible()
  await expect(panel.getByTestId('ai-editing')).toContainText(draft.summary)
  await panel.getByTestId('ai-input').fill('业绩算八成')
  await panel.getByTestId('ai-input').press('Enter')
  await expect(panel.getByText('已改好。')).toBeVisible()
  expect(calls).toBe(3)
  expect(sent).toContain(draft.id)
  expect(sent).toContain('业绩算八成')
  // 草稿是之前起草的，后端凭 draft_id 才允许这次对话改它。
  expect(draftID).toBe(draft.id)
  await expect(panel.getByTestId('ai-editing')).toHaveCount(0)
})

test('修改新建顾客草稿：直接弹表单改，卡片标题跟着改，确认后按改后的内容建档', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const before = `顾客${uniqueSuffix()}`
  const after = `顾客${uniqueSuffix()}`
  const phone = `15${String(Date.now()).slice(-8)}${Math.floor(Math.random() * 10)}`
  const draft = await api<Draft>(token, 'create_draft', {
    operation: 'create_customer',
    params: { name: before, phone, gender: 'female' },
    utterance: `新建顾客${before}`,
    summary: `新建顾客：${before}，女`
  })
  await login(page, owner.account, owner.password)
  await page.goto('/inbox')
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
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const first = await api<{ id: string }>(token, 'create_position', { name: `草稿岗位甲${suffix}` })
  const second = await api<{ id: string }>(token, 'create_position', { name: `草稿岗位乙${suffix}` })
  const [stylist, assistant] = [await hire('发型师'), await hire('发型师')]
  const itemName = `草稿项目${suffix}`
  const item = await api<{ id: string }>(token, 'create_item', {
    name: itemName,
    price: '66.00',
    discountable: true,
    labor_fee_amount: null,
    labor_fee_percent: null,
    positions: [{ position_id: first.id, required: true }, { position_id: second.id, required: false }],
    level_prices: []
  })
  const customerName = `草稿顾客${suffix}`
  const { customer } = await api<{ customer: { id: string } }>(token, 'create_customer', { name: customerName, phone: `137${String(Date.now()).slice(-8)}` })
  const items = [{ item_id: item.id, staff: [{ slot: 1, staff_id: stylist.id }, { slot: 2, staff_id: assistant.id }] }]
  const draft = await api<Draft>(token, 'create_draft', {
    operation: 'open_order',
    params: { customer_id: customer.id, gender: 'female', designated: false, items },
    utterance: `${customerName}做${itemName}`,
    summary: `开单：${customerName}，${itemName}`
  })
  await login(page, owner.account, owner.password)
  await page.goto('/inbox')
  await card(page, draft.id).getByTestId('draft-modify').click()
  const modal = page.getByRole('dialog', { name: '修改开单草稿' })
  await expect(modal.getByTestId('draft-edit-customer')).toHaveText(customerName)
  await expect(modal.getByLabel('项目1岗位1员工')).toContainText(stylist.name)
  await expect(modal.getByLabel('项目1岗位2员工')).toContainText(assistant.name)
  await modal.getByRole('checkbox', { name: '顾客点名要谁做' }).click()
  await modal.getByTestId('draft-edit-save').click()
  await expect(modal).toHaveCount(0)
  await expect(card(page, draft.id).getByTestId('draft-summary')).toHaveText(`开单：${customerName}，${itemName}，指定`)
  const { drafts } = await api<{ drafts: (Draft & { params: object })[] }>(token, 'list_drafts', {})
  expect(drafts.find(d => d.id === draft.id)!.params).toEqual({ customer_id: customer.id, gender: 'female', designated: true, items })
})

test('Ctrl K：输入页面名回车仍打开页面，说一句话回车交给 AI', async ({ page }) => {
  await mockChat(page, () => ({ reply: '收到。' }))
  await login(page, owner.account, owner.password)
  const input = page.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI')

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
  await expect(page.locator('[role=option][data-highlighted]')).toHaveText('问 AI：明天下午谁有空')
  await expect(async () => {
    if (await input.isVisible()) await input.press('Enter')
    await expect(aiPanel(page).getByText('收到。')).toBeVisible({ timeout: 1000 })
  }).toPass()
})

test('换人登录后看不到上一个人的 AI 对话', async ({ page }) => {
  await mockChat(page, () => ({ reply: '上一个人的回复' }))
  const stylist = await hire('发型师')
  await login(page, owner.account, owner.password)
  await sayToAi(page, '老板的问题')
  await expect(aiPanel(page).getByText('上一个人的回复')).toBeVisible()
  await page.keyboard.press('Escape')

  // 在页面里退出再登录，不整页刷新，前一个人的对话还在内存里。
  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '退出登录' }).click()
  await expect(page).toHaveURL(/\/login$/)
  await page.getByLabel('账号').fill(stylist.account)
  await page.getByLabel('密码').fill(stylist.password)
  await page.getByRole('button', { name: '登录' }).click()
  await page.getByTestId('home-greeting').waitFor()
  await sayToAi(page, '你好')
  await expect(aiPanel(page).getByTestId('ai-entry')).toHaveCount(2)
  await expect(aiPanel(page).getByText('老板的问题')).toHaveCount(0)
})

test('对话里的草稿卡片是旧版本时不能确认，要去看最新内容', async ({ page }) => {
  const { token, draft } = await draftCategory()
  // 回复之后草稿又被改过：对话里的卡片还是旧内容。
  await api(token, 'update_draft_params', { id: draft.id, params: { name: `分类${uniqueSuffix()}` }, summary: '改了分类名' })
  await mockChat(page, () => ({ reply: '已起草。', drafts: [{ ...draft, preview_error: '' }] }))
  await login(page, owner.account, owner.password)
  await sayToAi(page, '加一个分类')
  const row = aiPanel(page).locator(`[data-testid="draft-card"][data-draft-id="${draft.id}"]`)
  await expect(row.getByTestId('draft-stale')).toBeVisible()
  await expect(row.getByTestId('draft-confirm')).toHaveCount(0)
})

test('AI 回了空话，后面的对话照常发，仍在同一个对话里', async ({ page }) => {
  const bodies: ChatBody[] = []
  await mockChat(page, (body) => {
    bodies.push(body)
    return { reply: bodies.length === 1 ? '' : '好的。', conversation_id: CONVERSATION, title: '第一句' }
  })
  await login(page, owner.account, owner.password)
  await sayToAi(page, '第一句')
  const panel = aiPanel(page)
  await expect(panel.getByTestId('ai-entry')).toHaveCount(2)
  await panel.getByTestId('ai-input').fill('第二句')
  await panel.getByTestId('ai-input').press('Enter')
  await expect(panel.getByText('好的。')).toBeVisible()
  expect(bodies[1]).toMatchObject({ conversation_id: CONVERSATION, content: '第二句' })
})

test('AI 还在回上一句时说的话放进输入框；开新对话后迟到的回复不再出现', async ({ page }) => {
  let release: () => void = () => {}
  const held = new Promise<void>((resolve) => {
    release = resolve
  })
  let calls = 0
  let lastBody: ChatBody | undefined
  await mockChat(page, async (body) => {
    lastBody = body
    if (++calls === 1) {
      await held
      return { reply: '迟到的回复', conversation_id: CONVERSATION, title: '第一句' }
    }
    return { reply: '新回复' }
  })
  await login(page, owner.account, owner.password)
  await sayToAi(page, '第一句')
  const panel = aiPanel(page)
  await expect(panel.getByTestId('ai-thinking')).toBeVisible()

  // 关掉面板，从 Ctrl K 又交给 AI 一句：上一句还没回完，这句放进面板输入框，不丢。
  await page.keyboard.press('Escape')
  await page.keyboard.press('Control+k')
  const search = page.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI')
  await search.fill('第二句')
  await expect(page.locator('[role=option][data-highlighted]')).toHaveText('问 AI：第二句')
  await expect(async () => {
    if (await search.isVisible()) await search.press('Enter')
    await expect(panel.getByTestId('ai-input')).toHaveValue('第二句', { timeout: 1000 })
  }).toPass()

  // 开新对话，再放出上一句的回复：不能出现在新对话里，也不能把新对话接到旧对话上。
  await panel.getByRole('button', { name: '新对话' }).click()
  await expect(panel.getByTestId('ai-thinking')).toHaveCount(0)
  const late = page.waitForResponse('**/api/ops/send_ai_message')
  release()
  await late
  await panel.getByTestId('ai-input').fill('第三句')
  await panel.getByTestId('ai-input').press('Enter')
  await expect(panel.getByText('新回复')).toBeVisible()
  await expect(panel.getByText('迟到的回复')).toHaveCount(0)
  await expect(panel.getByTestId('ai-entry')).toHaveCount(2)
  expect(lastBody?.conversation_id).toBeUndefined()
})

test('面板空着时列常用的事：开单先填开头和提示，补完再发；问数的直接发；按权限出', async ({ page }) => {
  const bodies: ChatBody[] = []
  await mockChat(page, (body) => {
    bodies.push(body)
    return { reply: '收到。' }
  })
  await login(page, owner.account, owner.password)
  await page.getByTestId('ai-fab').click()
  const panel = aiPanel(page)
  const quick = panel.getByTestId('ai-quick')
  await expect(quick.getByRole('button')).toHaveText(['开单', '约个时间', '会员卡充值', '今天收了多少'])

  // 输入框里已经打了字：点「开单」不覆盖，把开头加在前面。
  const input = panel.getByTestId('ai-input')
  await input.fill('陈女士')
  await quick.getByRole('button', { name: '开单' }).click()
  await expect(input).toHaveValue('开单：陈女士')
  await input.fill('')
  await quick.getByRole('button', { name: '开单' }).click()
  await expect(input).toHaveValue('开单：')
  await expect(input).toBeFocused()
  await expect(panel.getByTestId('ai-starter')).toContainText('说顾客、项目和做的人')
  await input.pressSequentially('陈女士 剪发')
  await input.press('Enter')
  await expect(panel.getByText('收到。')).toBeVisible()
  expect(bodies[0]!.content).toBe('开单：陈女士 剪发')
  await expect(panel.getByTestId('ai-starter')).toHaveCount(0)

  await panel.getByRole('button', { name: '新对话' }).click()
  await quick.getByRole('button', { name: '今天收了多少' }).click()
  await expect.poll(() => bodies.length).toBe(2)
  expect(bodies[1]!.content).toBe('今天实收多少？按付款方式分开说')
})

test('面板常用的事按权限出：发型师没有充值和报表', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await page.getByTestId('ai-fab').click()
  const quick = aiPanel(page).getByTestId('ai-quick')
  await expect(quick.getByRole('button', { name: '会员卡充值' })).toHaveCount(0)
  await expect(quick.getByRole('button', { name: '今天收了多少' })).toHaveCount(0)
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
  const chat = await mockChat(page, (body) => {
    bodies.push(body)
    return { reply: '接着说。' }
  }, {
    [OLD]: {
      title: '上个月的对话',
      // 上次说的话还在办：打开时先等，办完才出回话。
      pendingPolls: 1,
      messages: [
        mockMessage('user', '加个分类', { created_at: older.toISOString() }),
        mockMessage('assistant', '已起草。', { created_at: older.toISOString(), drafts: [{ ...draft, preview_error: '' }] })
      ]
    }
  })
  chat.later.set(OLD, [mockMessage('assistant', '后来办完的回话')])
  await login(page, owner.account, owner.password)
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
  await panel.getByTestId('ai-input').fill('再加一个')
  await panel.getByTestId('ai-input').press('Enter')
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
  await expect(history.getByText('没有归档的对话')).toBeVisible()
  await history.getByTestId('ai-history-archived').click()
  await expect(history.getByTestId('ai-history-item')).toHaveCount(2)
})

test('AI 面板全屏和侧栏一键切换，刷新后照上次的样子', async ({ page }) => {
  await login(page, owner.account, owner.password)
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
  let release: () => void = () => {}
  const held = new Promise<void>((resolve) => {
    release = resolve
  })
  await page.route('**/api/ops/list_ai_conversations', route => route.fulfill({ json: { conversations: [
    { id: A, title: '对话甲', updated_at: now, archived: false },
    { id: B, title: '对话乙', updated_at: now, archived: false }
  ] } }))
  await page.route('**/api/ops/get_ai_conversation', async (route) => {
    const id = route.request().postDataJSON().id
    if (id === A) await held
    const name = id === A ? '甲' : '乙'
    await route.fulfill({ json: { id, title: `对话${name}`, archived: false, pending: false, messages: [
      { id: `${name}1`, role: 'user', content: `${name}的问题`, editing: null, created_at: now, drafts: [], failed: false }
    ] } })
  })
  const stylist = await hire('发型师')
  await login(page, owner.account, owner.password)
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
  release()
  await late
  await expect(panel.getByText('甲的问题')).toHaveCount(0)
  await expect(panel.getByTestId('ai-history-trigger')).toHaveText('对话乙')
  // 点面板的关闭按钮关面板：Esc 要看焦点落在哪一层，点完历史下拉后不稳。
  await panel.getByRole('button', { name: '关闭', exact: true }).click()
  await expect(panel).toHaveCount(0)

  await page.unroute('**/api/ops/list_ai_conversations')
  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '退出登录' }).click()
  await expect(page).toHaveURL(/\/login$/)
  await page.getByLabel('账号').fill(stylist.account)
  await page.getByLabel('密码').fill(stylist.password)
  await page.getByRole('button', { name: '登录' }).click()
  await page.getByTestId('home-greeting').waitFor()
  await page.getByTestId('ai-fab').click()
  await expect(panel.getByTestId('ai-history-trigger')).toHaveText('新的 AI 对话')
  await expect(panel.getByTestId('ai-entry')).toHaveCount(0)
  await panel.getByTestId('ai-history-trigger').click()
  await expect(history.getByText('还没有对话')).toBeVisible()
})

test('撤回和修改自己说的话：撤回删掉这句和之后的；删空回到新对话，修改把原话放回输入框', async ({ page }) => {
  const bodies: ChatBody[] = []
  let said = 0
  const chat = await mockChat(page, (body) => {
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
  await login(page, owner.account, owner.password)
  const panel = aiPanel(page)
  await sayToAi(page, '第一句')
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

  // 修改第一句：对话删空，回到新对话，原话放回输入框；再发出去时不带旧对话编号。
  const first = panel.locator('[data-role="user"]').first()
  await first.hover()
  await first.getByTestId('ai-revise').click()
  await expect(panel.getByTestId('ai-entry')).toHaveCount(0)
  expect(rewinds[1]).toEqual({ id: CONVERSATION, message_id: rewound[1]![0] })
  await expect(panel.getByTestId('ai-input')).toHaveValue('第一句')
  await expect(panel.getByTestId('ai-history-trigger')).toHaveText('新的 AI 对话')
  await panel.getByTestId('ai-input').fill('第一句改了')
  await panel.getByTestId('ai-input').press('Enter')
  await expect(panel.getByText('回3')).toBeVisible()
  expect(bodies[2]).toEqual({ content: '第一句改了' })
})

test('没发成的话只能复制，不能撤回和修改', async ({ page }) => {
  await mockChat(page, () => ({ status: 503, detail: 'AI 未启用' }))
  await login(page, owner.account, owner.password)
  const panel = aiPanel(page)
  await sayToAi(page, '没发成')
  const asked = panel.locator('[data-role="user"]').first()
  await asked.hover()
  await expect(asked.getByRole('button', { name: '复制' })).toBeVisible()
  await expect(asked.getByTestId('ai-rewind')).toHaveCount(0)
  await expect(asked.getByTestId('ai-revise')).toHaveCount(0)
})

// #627：回话里的加粗、列表照样排出来，尖括号和脚本当字显示。
test('AI 回话的加粗和列表排好版，带脚本的原话当字显示', async ({ page }) => {
  const reply = '今天实收 **¥1,280**：\n- 现金 ¥300\n- 微信 ¥980\n\n顾客备注：<script>window.__injected = 1</script>'
  await mockChat(page, () => ({ reply, conversation_id: CONVERSATION }))
  await login(page, owner.account, owner.password)
  await sayToAi(page, '今天收了多少')
  const answer = aiPanel(page).getByTestId('ai-reply')
  await expect(answer.locator('strong')).toHaveText('¥1,280')
  await expect(answer.getByRole('listitem')).toHaveText(['现金 ¥300', '微信 ¥980'])
  await expect(answer).toContainText('顾客备注：<script>window.__injected = 1</script>')
  await expect(answer).not.toContainText('**')
  expect(await page.evaluate(() => (window as unknown as { __injected?: number }).__injected)).toBeUndefined()
})

// #464：AI 边想边说。流里的事件一次给完、不发 done，流结束后面板退回轮询，轮询放行前能看到流式显示的样子。
function sse(events: [string, object][]) {
  return events.map(([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`).join('')
}

test('流里的字先显示，重试清掉重来，计划清单和转圈旁写正在做什么；存库后换成记录里的回答', async ({ page }) => {
  const { conversations } = await mockChat(page, () => ({ reply: '张三今天下午三点有预约。', conversation_id: CONVERSATION, pendingPolls: 1000 }))
  let auth: string | undefined
  await page.route(`**/api/ai/conversations/${CONVERSATION}/stream`, async (route) => {
    auth = route.request().headers().authorization
    await route.fulfill({
      headers: { 'Content-Type': 'text/event-stream' },
      body: ': keep-alive\n\n' + sse([['delta', { text: '先说错的' }], ['reset', {}], ['delta', { text: '我先查一下' }], ['plan', { items: [{ step: '查张三的预约', status: 'done' }, { step: '告诉店长几点', status: 'in_progress' }] }], ['tool', { label: '查预约' }], ['delta', { text: '张三今天' }], ['delta', { text: '下午' }]])
    })
  })
  await login(page, owner.account, owner.password)
  await sayToAi(page, '张三今天几点来')
  const panel = aiPanel(page)
  // 调工具前的过渡话（我先查一下）在工具开始时清掉，只留工具之后的回答。
  await expect(panel.getByTestId('ai-streaming')).toHaveText('张三今天下午')
  await expect(panel.getByTestId('ai-thinking')).toHaveText('正在想…')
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
  await mockChat(page, () => ({ reply: '上个月一共 3 单。', analyses: [analysis], conversation_id: CONVERSATION }))
  // 第一次读图失败，点一下重读。
  let auth: string | undefined
  let reads = 0
  await page.route(`**/api/ai/conversations/${CONVERSATION}/images/${image}`, (route) => {
    auth = route.request().headers()['authorization']
    if (++reads === 1) return route.fulfill({ status: 500, body: '' })
    return route.fulfill({ contentType: 'image/png', body: PIXEL })
  })
  await login(page, owner.account, owner.password)
  await sayToAi(page, '上个月多少单')
  const panel = aiPanel(page)
  const block = panel.getByTestId('ai-analysis')
  await expect(block.getByTestId('ai-analysis-image')).toHaveText('图没有读出来，点一下再试')
  await block.getByRole('button', { name: '重新读图：每周收款' }).click()
  await expect(block.getByRole('img', { name: '每周收款' })).toBeVisible()
  expect(auth).toMatch(/^Bearer /)

  await expect(block.getByTestId('ai-analysis-summary')).toHaveText('AI 写代码分析了订单、收款数据')
  await expect(block.getByTestId('ai-analysis-code')).toBeHidden()
  await block.getByTestId('ai-analysis-summary').click()
  await expect(block.getByTestId('ai-analysis-code')).toContainText('print(len(orders))')
  await expect(block.getByTestId('ai-analysis-output')).toHaveText('共 3 单')

  await block.getByRole('button', { name: '放大看：每周收款' }).click()
  await expect(page.getByTestId('ai-analysis-zoomed')).toBeVisible()
})

test('正在调工具时转圈旁写工具名，之前的过渡话不再显示', async ({ page }) => {
  await mockChat(page, () => ({ reply: '查好了。', conversation_id: CONVERSATION, pendingPolls: 1000 }))
  await page.route(`**/api/ai/conversations/${CONVERSATION}/stream`, route => route.fulfill({
    headers: { 'Content-Type': 'text/event-stream' },
    body: sse([['delta', { text: '我先查一下' }], ['tool', { label: '查预约' }]])
  }))
  await login(page, owner.account, owner.password)
  await sayToAi(page, '张三今天几点来')
  const panel = aiPanel(page)
  await expect(panel.getByTestId('ai-thinking')).toHaveText('正在查预约…')
  await expect(panel.getByTestId('ai-streaming')).toHaveCount(0)
})

test('流连不上时照旧每秒取一次对话，回答照样出来', async ({ page }) => {
  await mockChat(page, () => ({ reply: '好的，记下了。', conversation_id: CONVERSATION, pendingPolls: 2 }))
  let streams = 0
  await page.route('**/api/ai/conversations/*/stream', async (route) => {
    streams++
    await route.fulfill({ status: 503, json: { detail: 'unavailable' } })
  })
  await login(page, owner.account, owner.password)
  await sayToAi(page, '记一下')
  const panel = aiPanel(page)
  await expect(panel.getByText('好的，记下了。')).toBeVisible()
  await expect(panel.getByTestId('ai-streaming')).toHaveCount(0)
  expect(streams).toBe(1)
})
