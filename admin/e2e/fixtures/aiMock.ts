import type { Page } from '@playwright/test'

interface MockAiMessage {
  id: string
  role: 'user' | 'assistant' | 'event'
  content: string
  editing: string | null
  created_at: string
  drafts: unknown[]
  failed: boolean
  analyses: unknown[]
  actions?: unknown[]
  choices?: unknown[]
  cards?: unknown[]
  scheduled?: boolean
  attachments?: unknown[]
  skill?: string
}

interface MockAiConversation { title: string, messages: MockAiMessage[], pendingPolls: number }

export interface ChatBody {
  conversation_id?: string
  content: string
  sent?: string
  editing?: string
  draft_id?: string
  replace_message_id?: string
  attachment_ids?: string[]
  skill?: string
  context?: { page?: string, kind?: string, id?: string, date?: string }
}

type ChatAnswer = {
  reply: string
  drafts?: unknown[]
  analyses?: unknown[]
  actions?: unknown[]
  cards?: unknown[]
  failed?: boolean
  conversation_id?: string
  title?: string
  pendingPolls?: number
} | { status: number, detail: string }

export function minutesAgo(minutes: number): string {
  return new Date(Date.now() - minutes * 60_000).toISOString()
}

export function aiPanel(page: Page) {
  return page.getByRole('dialog', { name: '问 AI' })
}

export async function sayToAi(page: Page, text: string) {
  const panel = aiPanel(page)
  if (!await panel.isVisible()) await page.getByTestId('ai-fab').click()
  await panel.getByTestId('ai-input').fill(text)
  await panel.getByTestId('ai-input').press('Enter')
  return panel
}

export async function openAiConversation(page: Page, title?: string) {
  await page.getByTestId('ai-fab').click()
  const panel = aiPanel(page)
  await panel.getByTestId('ai-history-trigger').click()
  const items = page.getByTestId('ai-history-item')
  await (title ? items.filter({ hasText: title }) : items).locator('button').first().click()
  return panel
}

export function mockAiMessage(role: MockAiMessage['role'], content: string, extra: Partial<MockAiMessage> = {}): MockAiMessage {
  return {
    id: crypto.randomUUID(), role, content, editing: null, created_at: new Date().toISOString(),
    drafts: [], failed: false, analyses: [], actions: [], choices: [], cards: [], attachments: [], skill: '', ...extra
  }
}

export function mockAiAction(overrides: Partial<{
  id: string
  operation: string
  changes: string[]
  summary: string
  undoable: boolean
  undone: boolean
  undo_deadline: string
}> = {}) {
  return {
    id: crypto.randomUUID(), operation: 'rest_staff', changes: ['rotation'],
    summary: '已改：阿峰休息 20 分钟（剪发牌）', undoable: true, undone: false, undo_deadline: minutesAgo(-60), ...overrides
  }
}

// 模拟历史列表和单个对话详情，支持按当前状态动态生成对话内容。
export async function mockAiConversation(page: Page, opts: {
  id: string
  title: string
  updatedAt?: string
  messages?: object[] | (() => object[])
  conversation?: () => object
}) {
  await page.route('**/api/ops/list_ai_conversations', route => route.fulfill({
    json: { conversations: [{ id: opts.id, title: opts.title, archived: false, updated_at: opts.updatedAt ?? minutesAgo(1) }] }
  }))
  await page.route('**/api/ops/get_ai_conversation', route => route.fulfill({
    json: opts.conversation
      ? opts.conversation()
      : {
          id: opts.id, title: opts.title, archived: false, pending: false,
          messages: typeof opts.messages === 'function' ? opts.messages() : (opts.messages ?? [])
        }
  }))
}

// 模拟一轮对话：记录 send_ai_message 请求体，流接口返回 404 让前端退回轮询。
export async function mockSimpleAiChat(page: Page, opts: {
  reply: string
  cards?: () => object[]
  actions?: () => object[]
}) {
  const sent: ChatBody[] = []
  const conversationID = crypto.randomUUID()
  let asked: ChatBody | null = null
  await page.route('**/api/ops/send_ai_message', async (route) => {
    asked = route.request().postDataJSON() as ChatBody
    sent.push(asked)
    await route.fulfill({ json: { conversation_id: conversationID, message_id: 'm1', title: asked.content.slice(0, 30) } })
  })
  await page.route(`**/api/ai/conversations/${conversationID}/stream`, route => route.fulfill({ status: 404, json: { detail: '没有这个对话' } }))
  await page.route('**/api/ops/get_ai_conversation', route => route.fulfill({
    json: {
      id: conversationID, title: '对话', archived: false, pending: false,
      messages: asked
        ? [
            mockAiMessage('user', asked.content, { id: 'm1', created_at: minutesAgo(1) }),
            mockAiMessage('assistant', opts.reply, {
              id: 'm2', created_at: minutesAgo(0), cards: opts.cards?.() ?? [], actions: opts.actions?.() ?? []
            })
          ]
        : []
    }
  }))
  return sent
}

// 模拟多轮对话：send_ai_message 存下原话，get_ai_conversation 在 pendingPolls 次后吐出回答。
export async function mockAiChat(
  page: Page,
  answer: (body: ChatBody, n: number) => ChatAnswer | Promise<ChatAnswer>,
  seed: Record<string, MockAiConversation> = {}
) {
  const conversations = new Map<string, MockAiConversation>(Object.entries(seed))
  const later = new Map<string, MockAiMessage[]>()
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
    // 修改：这句和之后的消息换成新的。
    if (body.replace_message_id) conversation.messages = conversation.messages.slice(0, conversation.messages.findIndex(m => m.id === body.replace_message_id))
    const asked = mockAiMessage('user', body.content, { editing: body.editing ?? null })
    conversation.messages.push(asked)
    conversation.pendingPolls = result.pendingPolls ?? 0
    later.set(id, [mockAiMessage('assistant', result.reply, {
      drafts: result.drafts ?? [], analyses: result.analyses ?? [], actions: result.actions ?? [],
      cards: result.cards ?? [], failed: result.failed ?? false
    })])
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

export function sse(events: [string, object][]): string {
  return events.map(([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`).join('')
}

export async function mockNoReminders(page: Page) {
  await page.route('**/api/ops/list_my_reminders', route => route.fulfill({ json: { unread_count: 0, items: [] } }))
}
