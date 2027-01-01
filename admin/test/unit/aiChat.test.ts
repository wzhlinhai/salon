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
    uploadAttachment: vi.fn(async (file: File) => ({ data: { id: `f-${file.name}`, kind: 'image' as const, name: file.name, truncated: false } })),
    rewindConversation: vi.fn(async () => ({ data: { emptied: false } })),
    stopConversation: vi.fn(async () => ({ data: { stopped: true } })),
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

  // AI 正在回第一句：流没结束，getConversation 由各用例控制。
  function running(overrides: Partial<AiChatAdapter> = {}) {
    const streams: Array<ReturnType<typeof deferred<'lost' | { kind: 'done', outcome: 'ok' }>>> = []
    const fake = createFakeAdapter({
      followStream: vi.fn(() => {
        const gate = deferred<'lost' | { kind: 'done', outcome: 'ok' }>()
        streams.push(gate)
        return gate.promise
      }),
      ...overrides
    })
    const state = ref(createAiChatState())
    const chat = createAiChatSession(state, fake.adapter)
    return { ...fake, state, chat, streams }
  }

  const done = { kind: 'done', outcome: 'ok' } as const

  it('回话中补充的话马上显示，没赶上这次回答时重新接流', async () => {
    let round = 0
    const { adapter, chat, streams } = running({
      sendMessage: vi.fn(async body => ({ data: { conversation_id: 'c1', title: '第一句', message_id: body.content === '第一句' ? 'u1' : 'u2' } })),
      getConversation: vi.fn(async (id: string) => {
        const first = [makeMessage('u1', 'user', '第一句'), makeMessage('u2', 'user', '补一句'), makeMessage('a1', 'assistant', '答一')]
        return { data: ++round === 1 ? makeConversation(id, first, true) : makeConversation(id, [...first, makeMessage('a2', 'assistant', '答二')]) }
      })
    })
    const sent = chat.send('第一句')
    await vi.waitFor(() => expect(streams).toHaveLength(1))
    expect(chat.canSteer()).toBe(true)
    await chat.send('补一句')
    expect(chat.entries.value.map(e => [e.content, e.id])).toEqual([['第一句', 'u1'], ['补一句', 'u2']])
    expect(adapter.sendMessage).toHaveBeenLastCalledWith(expect.objectContaining({ conversation_id: 'c1', content: '补一句' }))

    streams[0]!.resolve(done)
    await vi.waitFor(() => expect(streams).toHaveLength(2))
    expect(chat.sending.value).toBe(true)
    expect(chat.entries.value.map(e => e.content)).toEqual(['第一句', '补一句', '答一'])
    streams[1]!.resolve(done)
    await sent
    expect(chat.entries.value.map(e => e.content)).toEqual(['第一句', '补一句', '答一', '答二'])
  })

  it('取回的旧记录里还没有补充的话时留着，有了就不显示两遍', async () => {
    const post = deferred<ApiResult<{ conversation_id: string, title: string, message_id: string }>>()
    const stale = deferred<ApiResult<ConversationDetail>>()
    const u1 = makeMessage('u1', 'user', '第一句')
    const { chat, streams } = running({
      sendMessage: vi.fn(body => body.content === '第一句' ? Promise.resolve({ data: { conversation_id: 'c1', title: '第一句', message_id: 'u1' } }) : post.promise),
      getConversation: vi.fn()
        .mockImplementationOnce(() => stale.promise)
        .mockImplementation(async (id: string) => ({ data: makeConversation(id, [u1, makeMessage('a1', 'assistant', '答一'), makeMessage('u2', 'user', '补一句'), makeMessage('a2', 'assistant', '答二')]) }))
    })
    const sent = chat.send('第一句')
    await vi.waitFor(() => expect(streams).toHaveLength(1))
    const steered = chat.send('补一句')
    streams[0]!.resolve('lost')
    stale.resolve({ data: makeConversation('c1', [u1, makeMessage('a1', 'assistant', '答一')], false) })
    await sent
    expect(chat.entries.value.map(e => e.content)).toEqual(['第一句', '答一', '补一句'])
    post.resolve({ data: { conversation_id: 'c1', title: '第一句', message_id: 'u2' } })
    await vi.waitFor(() => expect(streams).toHaveLength(2))
    streams[1]!.resolve(done)
    await steered
    expect(chat.entries.value.map(e => e.content)).toEqual(['第一句', '答一', '补一句', '答二'])
  })

  it('补充的话没发成：气泡收回，字回到输入框，AI 照常回话', async () => {
    const { chat, streams, toasts } = running({
      sendMessage: vi.fn(async body => body.content === '第一句' ? { data: { conversation_id: 'c1', title: '第一句', message_id: 'u1' } } : { error: new Error('断网') })
    })
    void chat.send('第一句')
    await vi.waitFor(() => expect(streams).toHaveLength(1))
    chat.input.value = '又打的字'
    await chat.send('补一句')
    expect(chat.entries.value.map(e => e.content)).toEqual(['第一句'])
    expect(chat.input.value).toBe('补一句\n又打的字')
    expect(toasts).toEqual([{ title: '断网', color: 'error' }])
    expect(chat.sending.value).toBe(true)
  })

  it('停止：只发一次，停下来前显示正在停止，没停成时恢复', async () => {
    const stop = vi.fn<AiChatAdapter['stopConversation']>(async () => ({ error: new Error('断网') }))
    const { chat, streams, toasts } = running({
      stopConversation: stop,
      getConversation: vi.fn(async (id: string) => ({ data: makeConversation(id, [makeMessage('m1', 'user', '第一句'), makeMessage('a1', 'assistant', '已停止。')]) }))
    })
    await chat.stop()
    expect(stop).not.toHaveBeenCalled()
    const sent = chat.send('第一句')
    await vi.waitFor(() => expect(streams).toHaveLength(1))
    await chat.stop()
    expect(chat.stopping.value).toBe(false)
    expect(toasts).toHaveLength(1)

    stop.mockResolvedValue({ data: { stopped: true } })
    await chat.stop()
    await chat.stop()
    expect(stop).toHaveBeenCalledTimes(2)
    expect(chat.stopping.value).toBe(true)
    streams[0]!.resolve(done)
    await sent
    expect(chat.stopping.value).toBe(false)
    expect(chat.entries.value.at(-1)?.content).toBe('已停止。')
  })

  it('修改：一次提交换掉这句和之后的；没提交成时原来的问答都在', async () => {
    const send = vi.fn<AiChatAdapter['sendMessage']>(async () => ({ error: new Error('AI 正在处理，请先停止再修改') }))
    const { adapter, toasts } = createFakeAdapter({
      sendMessage: send,
      getConversation: vi.fn(async (id: string) => ({ data: makeConversation(id, [makeMessage('u9', 'user', '改过的'), makeMessage('a9', 'assistant', '新答')]) }))
    })
    const state = ref(createAiChatState())
    state.value.conversationId = 'c1'
    state.value.entries = [{ id: 'u1', role: 'user', content: '原话' }, { id: 'a1', role: 'assistant', content: '旧答' }]
    const chat = createAiChatSession(state, adapter)
    expect(await chat.revise(0, '改过的')).toBe(false)
    expect(chat.entries.value.map(e => e.content)).toEqual(['原话', '旧答'])
    expect(toasts[0]?.title).toBe('AI 正在处理，请先停止再修改')

    send.mockResolvedValue({ data: { conversation_id: 'c1', title: '改过的', message_id: 'u9' } })
    expect(await chat.revise(0, ' 改过的 ')).toBe(true)
    expect(send).toHaveBeenLastCalledWith(expect.objectContaining({ conversation_id: 'c1', content: '改过的', replace_message_id: 'u1' }))
    expect(adapter.rewindConversation).not.toHaveBeenCalled()
    expect(chat.entries.value.map(e => e.content)).toEqual(['改过的', '新答'])
    expect(chat.input.value).toBe('')
  })

  const image = (name: string) => new File(['x'], name, { type: 'image/png' })
  const skill = { name: 'daily_close', title: '日结对账', summary: '', store: false }

  it('附件和技能：传好才能发，没打字也能发，发出后输入框清空', async () => {
    const gate = deferred<ApiResult<{ id: string, kind: 'image', name: string, truncated: boolean }>>()
    const { adapter } = createFakeAdapter({ uploadAttachment: vi.fn(() => gate.promise) })
    const chat = createAiChatSession(ref(createAiChatState()), adapter)
    const adding = chat.attach([image('单.png')])
    expect(chat.canSubmit()).toBe(false)
    await chat.submit()
    expect(adapter.sendMessage).not.toHaveBeenCalled()
    gate.resolve({ data: { id: 'f1', kind: 'image', name: '单.png', truncated: false } })
    await adding
    expect(chat.canSubmit()).toBe(true)
    const sending = chat.submit()
    expect(chat.entries.value[0]).toMatchObject({ content: '看一下这张图', attachments: [{ id: 'f1', kind: 'image', name: '单.png' }] })
    expect(chat.attachments.value).toEqual([])
    await sending
    expect(adapter.sendMessage).toHaveBeenCalledWith(expect.objectContaining({ content: '看一下这张图', attachment_ids: ['f1'], skill: undefined }))

    chat.skill.value = skill
    await chat.submit()
    expect(adapter.sendMessage).toHaveBeenLastCalledWith(expect.objectContaining({ content: '日结对账', attachment_ids: undefined, skill: 'daily_close' }))
    expect(chat.skill.value).toBeNull()
  })

  it('一句话最多 4 个附件；传不成的去掉并说明原因；传的过程中去掉的不再回来', async () => {
    const gate = deferred<ApiResult<{ id: string, kind: 'image', name: string, truncated: boolean }>>()
    const uploadAttachment = vi.fn(async (file: File): Promise<ApiResult<{ id: string, kind: 'image', name: string, truncated: boolean }>> =>
      file.name === '坏' ? { error: new Error('图片超过 2 MB') } : file.name === '慢' ? gate.promise : { data: { id: file.name, kind: 'image', name: file.name, truncated: false } })
    const { adapter, toasts } = createFakeAdapter({ uploadAttachment })
    const chat = createAiChatSession(ref(createAiChatState()), adapter)
    const adding = chat.attach(['1', '2', '坏', '慢', '5'].map(image))
    expect(uploadAttachment).toHaveBeenCalledTimes(4)
    chat.detach(chat.attachments.value.find(a => a.name === '慢')!.key)
    gate.resolve({ data: { id: '慢', kind: 'image', name: '慢', truncated: false } })
    await adding
    expect(chat.attachments.value.map(a => a.id)).toEqual(['1', '2'])
    expect(toasts.map(t => t.title)).toEqual(['一句话最多带 4 个附件', '图片超过 2 MB'])
  })

  it('没发成时附件和技能放回输入框；AI 回话时补充的也一样', async () => {
    const { adapter } = createFakeAdapter({ sendMessage: vi.fn(async () => ({ error: new Error('断网') })) })
    const state = ref(createAiChatState())
    const chat = createAiChatSession(state, adapter)
    for (const steering of [false, true]) {
      state.value.conversationId = steering ? 'c1' : null
      state.value.sending = steering
      state.value.attachments = []
      await chat.attach([image('单.png')])
      chat.skill.value = skill
      await chat.submit()
      expect(chat.attachments.value.map(a => a.id)).toEqual(['f-单.png'])
      expect(chat.skill.value).toEqual(skill)
    }
  })

  it('修改一句话时原来的附件和技能照样显示；换人登录时没发的附件不留', async () => {
    const gate = deferred<ApiResult<{ conversation_id: string, title: string, message_id: string }>>()
    const { adapter } = createFakeAdapter({ sendMessage: vi.fn(() => gate.promise) })
    const state = ref(createAiChatState())
    state.value.conversationId = 'c1'
    const attachments = [{ id: 'f1', kind: 'image' as const, name: '单.png', truncated: false }]
    state.value.entries = [{ id: 'u1', role: 'user', content: '开单', attachments, skill: '开单结账' }]
    const chat = createAiChatSession(state, adapter)
    const revising = chat.revise(0, '开单并结账')
    expect(chat.entries.value[0]).toMatchObject({ content: '开单并结账', attachments, skill: '开单结账' })
    gate.resolve({ error: new Error('断网') })
    await revising
    await chat.attach([image('b.png')])
    chat.skill.value = skill
    chat.reset()
    expect([chat.attachments.value, chat.skill.value]).toEqual([[], null])
  })
})
