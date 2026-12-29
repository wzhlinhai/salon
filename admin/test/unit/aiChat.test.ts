import { describe, expect, it, vi } from 'vitest'
import { ref } from 'vue'
import { createAiChatSession, createAiChatState, type AiChatAdapter, type ApiResult } from '../../app/utils/aiChat'
import type { components } from '../../app/utils/api'
import type { StreamEvent } from '../../app/utils/aiStream'

type ConversationDetail = components['schemas']['ConversationDetail']
type Message = ConversationDetail['messages'][number]
type ActionView = components['schemas']['ActionView']

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function makeMessage(id: string, role: Message['role'], content: string, extra: Partial<Message> = {}): Message {
  return { id, role, content, created_at: '2026-01-01T00:00:00Z', ...extra } as Message
}

function makeConversation(id: string, messages: Message[], pending = false, title = '对话'): ConversationDetail {
  return { id, title, pending, messages } as ConversationDetail
}

function makeAction(id: string, changes: ActionView['changes'] = ['appointments']): ActionView {
  return {
    id,
    summary: `操作 ${id}`,
    operation: 'update_appointment',
    changes,
    undoable: true,
    undone: false,
    created_at: '2026-01-01T00:00:00Z'
  } as ActionView
}

function createFakeAdapter(overrides: Partial<AiChatAdapter> = {}) {
  const toasts: Array<{ title: string, color: 'success' | 'error' }> = []
  const changes: Array<readonly string[] | undefined> = []
  const loadDrafts = vi.fn()
  const adapter: AiChatAdapter = {
    hasUser: () => true,
    sendMessage: vi.fn(async () => ({ data: { conversation_id: 'c1', title: '新对话', message_id: 'm1' } })),
    getConversation: vi.fn(async (id: string) => ({ data: makeConversation(id, []) })),
    rewindConversation: vi.fn(async () => ({ data: { emptied: false } })),
    undoAction: vi.fn(async (id: string) => ({ data: { ...makeAction(id), undone: true, undoable: false } })),
    followStream: vi.fn(async () => 'lost'),
    sleep: vi.fn(async () => {}),
    setTimeout: () => 1,
    clearTimeout: () => {},
    describeError: error => (error instanceof Error ? error.message : String(error ?? '操作失败')),
    toast: (title, color) => {
      toasts.push({ title, color })
    },
    notifyDataChanged: (domains) => {
      changes.push(domains)
    },
    loadDrafts,
    currentPageContext: () => undefined,
    ...overrides
  }
  return { adapter, toasts, changes, loadDrafts }
}

describe('aiChatSession', () => {
  it('撤回时来了 refresh：撤回期间先记下，撤回完成后自动补跟', async () => {
    const rewindGate = deferred<ApiResult<{ emptied: boolean }>>()
    const getGate = deferred<ApiResult<ConversationDetail>>()
    const { adapter } = createFakeAdapter({
      rewindConversation: vi.fn(() => rewindGate.promise),
      getConversation: vi.fn(() => getGate.promise)
    })
    const state = ref(createAiChatState())
    state.value.conversationId = 'c1'
    state.value.entries = [
      { id: 'u1', role: 'user', content: '第一句' },
      { id: 'a1', role: 'assistant', content: '回复一' },
      { id: 'u2', role: 'user', content: '第二句' }
    ]
    const chat = createAiChatSession(state, adapter)

    const rewindPromise = chat.rewind(2)
    expect(chat.rewinding.value).toBe(true)

    // 撤回进行中来了 refresh：不会立刻发 getConversation 或 followStream
    await chat.refresh()
    expect(adapter.getConversation).not.toHaveBeenCalled()
    expect(adapter.followStream).not.toHaveBeenCalled()

    // 撤回完成：entries 截断到 u2 之前，随后补上 refresh
    rewindGate.resolve({ data: { emptied: false } })
    expect(await rewindPromise).toBe(true)
    expect(chat.entries.value.map(e => e.id)).toEqual(['u1', 'a1'])

    // 等待微任务让 catchUp -> refresh -> followStream -> poll 走到 getConversation
    await vi.waitFor(() => expect(adapter.getConversation).toHaveBeenCalledTimes(1))
    expect(chat.syncing.value).toBe(true)

    getGate.resolve({
      data: makeConversation('c1', [
        makeMessage('u1', 'user', '第一句'),
        makeMessage('a1', 'assistant', '回复一'),
        makeMessage('e1', 'event', '草稿已确认')
      ])
    })
    await vi.waitFor(() => expect(chat.syncing.value).toBe(false))
    expect(chat.entries.value.map(e => e.id)).toEqual(['u1', 'a1', 'e1'])
  })

  it('换对话时旧结果迟到：丢弃旧对话响应，不覆盖新对话', async () => {
    const convA = deferred<ApiResult<ConversationDetail>>()
    const convB = deferred<ApiResult<ConversationDetail>>()
    const { adapter } = createFakeAdapter({
      getConversation: vi.fn((id: string) => (id === 'a' ? convA.promise : convB.promise))
    })
    const state = ref(createAiChatState())
    const chat = createAiChatSession(state, adapter)

    const openA = chat.openConversation('a')
    expect(chat.conversationId.value).toBe('a')

    const openB = chat.openConversation('b')
    expect(chat.conversationId.value).toBe('b')

    // 新对话先返回
    convB.resolve({ data: makeConversation('b', [makeMessage('mb1', 'assistant', '对话 B')], false, 'B') })
    await openB
    expect(chat.title.value).toBe('B')
    expect(chat.entries.value.map(e => e.content)).toEqual(['对话 B'])

    // 旧对话迟到返回，必须丢弃
    convA.resolve({ data: makeConversation('a', [makeMessage('ma1', 'assistant', '对话 A')], false, 'A') })
    await openA
    expect(chat.conversationId.value).toBe('b')
    expect(chat.title.value).toBe('B')
    expect(chat.entries.value.map(e => e.content)).toEqual(['对话 B'])
  })

  it('发送中再次发送：忽略第二次 send；ask 则把话暂存到输入框', async () => {
    const sendGate = deferred<ApiResult<{ conversation_id: string, title: string, message_id: string }>>()
    const { adapter } = createFakeAdapter({
      sendMessage: vi.fn(() => sendGate.promise),
      getConversation: vi.fn(async () => ({
        data: makeConversation('c1', [
          makeMessage('m1', 'user', '第一句'),
          makeMessage('m2', 'assistant', '好了')
        ])
      }))
    })
    const state = ref(createAiChatState())
    const chat = createAiChatSession(state, adapter)

    const first = chat.send('第一句')
    expect(chat.sending.value).toBe(true)

    await chat.send('第二句')
    expect(adapter.sendMessage).toHaveBeenCalledTimes(1)

    chat.ask('第三句')
    expect(chat.open.value).toBe(true)
    expect(chat.input.value).toBe('第三句')
    expect(adapter.sendMessage).toHaveBeenCalledTimes(1)

    sendGate.resolve({ data: { conversation_id: 'c1', title: '新对话', message_id: 'm1' } })
    await first
    expect(chat.sending.value).toBe(false)
    expect(chat.entries.value.map(e => e.content)).toEqual(['第一句', '好了'])
  })

  it('确认草稿后 AI 接着说话：refresh 跟流并拉回最新记录，清掉流式草稿并通知数据变更', async () => {
    let streamEvents: (event: StreamEvent) => void = () => {}
    const streamGate = deferred<undefined>()
    const { adapter, changes, loadDrafts } = createFakeAdapter({
      followStream: vi.fn(async (_id, _signal, onEvent) => {
        streamEvents = onEvent
        await streamGate.promise
        return 'done'
      }),
      getConversation: vi.fn(async () => ({
        data: makeConversation('c1', [
          makeMessage('e1', 'event', '草稿已确认'),
          makeMessage('a1', 'assistant', '已经帮你约好了', {
            actions: [makeAction('act1', ['appointments'])],
            drafts: [{ id: 'd2', status: 'pending' } as NonNullable<Message['drafts']>[number]]
          })
        ], false, '预约对话')
      }))
    })
    const state = ref(createAiChatState())
    state.value.conversationId = 'c1'
    const chat = createAiChatSession(state, adapter)

    const refreshing = chat.refresh()
    expect(chat.syncing.value).toBe(true)

    // AI 边想边说
    streamEvents({ kind: 'delta', text: '已经帮你' })
    expect(chat.streaming.value?.text).toBe('已经帮你')
    expect(chat.sending.value).toBe(true)

    // 流结束，轮询取回最终记录并清掉流式文本
    streamGate.resolve(undefined)
    await refreshing

    expect(chat.syncing.value).toBe(false)
    expect(chat.sending.value).toBe(false)
    expect(chat.streaming.value).toBeNull()
    expect(chat.entries.value.map(e => e.content)).toEqual(['草稿已确认', '已经帮你约好了'])
    expect(changes).toContainEqual(['appointments'])
    expect(loadDrafts).toHaveBeenCalledTimes(1)
  })

  it('撤回直接操作后记住已撤回，迟到的旧快照不会重新给出撤回按钮', async () => {
    const { adapter, toasts, changes } = createFakeAdapter({
      getConversation: vi.fn(async () => ({
        data: makeConversation('c1', [
          makeMessage('a1', 'assistant', '已改', { actions: [makeAction('act1', ['appointments'])] })
        ])
      }))
    })
    const state = ref(createAiChatState())
    state.value.conversationId = 'c1'
    const action = makeAction('act1', ['appointments'])
    state.value.entries = [{ id: 'a1', role: 'assistant', content: '已改', actions: [action] }]
    const chat = createAiChatSession(state, adapter)

    await chat.undoAction(action)
    expect(action.undone).toBe(true)
    expect(action.undoable).toBe(false)
    expect(changes).toContainEqual(['appointments'])
    expect(toasts).toContainEqual({ title: '已撤回', color: 'success' })

    // 迟到的旧快照里仍然标 undoable: true，刷新后仍应保持已撤回
    await chat.reload()
    expect(chat.entries.value[0]?.actions?.[0]?.undone).toBe(true)
    expect(chat.entries.value[0]?.actions?.[0]?.undoable).toBe(false)
  })

  it('send 失败时把用户的话标为 failed 并恢复正在修改的草稿', async () => {
    const { adapter } = createFakeAdapter({
      sendMessage: vi.fn(async () => ({ error: new Error('网络断了') }))
    })
    const state = ref(createAiChatState())
    state.value.editing = { id: 'd1', summary: '开单' }
    const chat = createAiChatSession(state, adapter)

    await chat.send('改价格')

    expect(chat.sending.value).toBe(false)
    expect(chat.entries.value[0]).toMatchObject({ role: 'user', content: '改价格', editing: '开单', failed: true })
    expect(chat.entries.value[1]).toMatchObject({ role: 'assistant', content: '网络断了', failed: true })
    expect(chat.editing.value).toEqual({ id: 'd1', summary: '开单' })
  })

  it('撤回进行中调用 ask：把话暂存到输入框，不能静默丢消息', async () => {
    const rewindGate = deferred<ApiResult<{ emptied: boolean }>>()
    const { adapter } = createFakeAdapter({
      rewindConversation: vi.fn(() => rewindGate.promise)
    })
    const state = ref(createAiChatState())
    state.value.conversationId = 'c1'
    state.value.entries = [{ id: 'u1', role: 'user', content: '第一句' }]
    const chat = createAiChatSession(state, adapter)

    const rewinding = chat.rewind(0)
    expect(chat.rewinding.value).toBe(true)

    chat.ask('帮我查明天的预约')
    expect(chat.open.value).toBe(true)
    expect(adapter.sendMessage).not.toHaveBeenCalled()
    expect(chat.input.value).toBe('帮我查明天的预约')

    rewindGate.resolve({ data: { emptied: true } })
    await rewinding
  })

  it('撤回清空整段对话（emptied=true）时，撤回期间排队的 refresh 不能再对已删对话拉流或覆盖空状态', async () => {
    const rewindGate = deferred<ApiResult<{ emptied: boolean }>>()
    const { adapter } = createFakeAdapter({
      rewindConversation: vi.fn(() => rewindGate.promise)
    })
    const state = ref(createAiChatState())
    state.value.conversationId = 'c1'
    state.value.entries = [{ id: 'u1', role: 'user', content: '唯一一句' }]
    const chat = createAiChatSession(state, adapter)

    const rewinding = chat.rewind(0)
    await chat.refresh()

    rewindGate.resolve({ data: { emptied: true } })
    expect(await rewinding).toBe(true)
    await Promise.resolve()

    expect(chat.conversationId.value).toBeNull()
    expect(chat.entries.value).toEqual([])
    expect(chat.syncing.value).toBe(false)
    expect(adapter.followStream).not.toHaveBeenCalled()
    expect(adapter.getConversation).not.toHaveBeenCalled()
  })
})
