import { describe, expect, it } from 'vitest'
import { applyStreamEvent, parseSSE } from '~/utils/aiStream'

describe('parseSSE', () => {
  it('按空行拆事件，认 delta、tool、reset、done', () => {
    const { events, rest } = parseSSE('event: delta\ndata: {"text":"你好"}\n\nevent: tool\ndata: {"label":"查顾客"}\n\nevent: reset\ndata: {}\n\nevent: done\ndata: {}\n\n')
    expect(events).toEqual([{ kind: 'delta', text: '你好' }, { kind: 'tool', label: '查顾客' }, { kind: 'reset' }, { kind: 'done', outcome: 'ok' }])
    expect(rest).toBe('')
  })

  it('断在事件中间的留到下一块再拆', () => {
    const first = parseSSE('event: delta\ndata: {"text":"一"}\n\nevent: delta\ndata: {"te')
    expect(first.events).toEqual([{ kind: 'delta', text: '一' }])
    const second = parseSSE(first.rest + 'xt":"二"}\n\n')
    expect(second.events).toEqual([{ kind: 'delta', text: '二' }])
  })

  it('心跳注释、不认识的事件和坏数据都丢掉', () => {
    const { events } = parseSSE(': keep-alive\n\nevent: other\ndata: {}\n\nevent: delta\ndata: {bad\n\nevent: delta\ndata: {"text":"三"}\n\n')
    expect(events).toEqual([{ kind: 'delta', text: '三' }])
  })

  it('认 \\r\\n 换行', () => {
    expect(parseSSE('event: done\r\ndata: {}\r\n\r\n').events).toEqual([{ kind: 'done', outcome: 'ok' }])
  })

  it('plan 是整份清单，状态不对的步骤丢掉', () => {
    const { events } = parseSSE('event: plan\ndata: {"items":[{"step":"查预约","status":"done"},{"step":"回话","status":"in_progress"},{"step":"坏","status":"x"}]}\n\n')
    expect(events).toEqual([{ kind: 'plan', items: [{ step: '查预约', status: 'done' }, { step: '回话', status: 'in_progress' }] }])
  })

  it('每个事件带上 run_id', () => {
    const { events } = parseSSE('event: delta\ndata: {"text":"好","run_id":"r1"}\n\nevent: reset\ndata: {"run_id":"r1"}\n\n')
    expect(events).toEqual([{ kind: 'delta', text: '好', run: 'r1' }, { kind: 'reset', run: 'r1' }])
  })

  it('done 带结果：草稿编号、失败原因；认不出的结果按 ok', () => {
    const { events } = parseSSE([
      'event: done\ndata: {"outcome":"drafts","draft_ids":["d1",2,"d2"],"run_id":"r1"}\n\n',
      'event: done\ndata: {"outcome":"failed","reason":"AI 暂时不可用","run_id":"r2"}\n\n',
      'event: done\ndata: {"outcome":"weird"}\n\n'
    ].join(''))
    expect(events).toEqual([
      { kind: 'done', outcome: 'drafts', draftIds: ['d1', 'd2'], run: 'r1' },
      { kind: 'done', outcome: 'failed', reason: 'AI 暂时不可用', run: 'r2' },
      { kind: 'done', outcome: 'ok' }
    ])
  })

  it('认 action、choices、card 实时事件并丢弃缺关键字段的坏数据', () => {
    const { events } = parseSSE([
      'event: action\ndata: {"action":{"id":"a1","operation":"update_note","summary":"已改：备注","undoable":true,"undone":false,"changes":["customers"]},"run_id":"r1"}\n\n',
      'event: choices\ndata: {"card":{"tool_call_id":"tc1","op":"fill_order","fields":[]},"run_id":"r1"}\n\n',
      'event: card\ndata: {"card":{"tool_call_id":"tc2","kind":"customer","op":"get_customer","params":{"id":"c1"}},"run_id":"r1"}\n\n',
      'event: action\ndata: {"action":{"id":123}}\n\n',
      'event: card\ndata: {"card":{"op":"get_customer"}}\n\n'
    ].join(''))
    expect(events).toHaveLength(3)
    expect(events[0]).toMatchObject({ kind: 'action', run: 'r1', action: { id: 'a1', summary: '已改：备注' } })
    expect(events[1]).toMatchObject({ kind: 'choices', run: 'r1', card: { tool_call_id: 'tc1', op: 'fill_order' } })
    expect(events[2]).toMatchObject({ kind: 'card', run: 'r1', card: { tool_call_id: 'tc2', kind: 'customer', op: 'get_customer' } })
  })
})

describe('applyStreamEvent', () => {
  const showing = { text: '正在回答', tool: '', plan: [{ step: '查预约', status: 'done' as const }], run: 'r1' }

  it('别的轮的 reset 不清正在显示的这轮', () => {
    expect(applyStreamEvent(showing, { kind: 'reset', run: 'r0' })).toEqual(showing)
    expect(applyStreamEvent(showing, { kind: 'reset', run: 'r1' })).toEqual({ text: '', tool: '', plan: [], run: 'r1' })
  })

  it('新一轮的字从空白开始，不接上一轮', () => {
    expect(applyStreamEvent(showing, { kind: 'delta', text: '新', run: 'r2' })).toEqual({ text: '新', tool: '', plan: [], run: 'r2' })
    expect(applyStreamEvent(showing, { kind: 'delta', text: '了', run: 'r1' })).toEqual({ ...showing, text: '正在回答了' })
  })

  it('老后端不带 run：照旧接着拼、reset 照旧清', () => {
    const old = { text: '一', tool: '', plan: [] }
    expect(applyStreamEvent(old, { kind: 'delta', text: '二' })).toEqual({ text: '一二', tool: '', plan: [] })
    expect(applyStreamEvent(old, { kind: 'reset' })).toEqual({ text: '', tool: '', plan: [] })
  })

  it('实时累加并去重 action、choices、card，reset 或换轮时清空', () => {
    const action1 = { id: 'a1', operation: 'op', summary: '改备注', undoable: true, undone: false, changes: ['customers'], undo_deadline: null } as unknown as Parameters<typeof applyStreamEvent>[1] extends infer E ? E extends { kind: 'action', action: infer A } ? A : never : never
    const choice1 = { tool_call_id: 'tc1', op: 'fill_order', fields: [], slots: null } as unknown as Parameters<typeof applyStreamEvent>[1] extends infer E ? E extends { kind: 'choices', card: infer C } ? C : never : never
    const card1 = { tool_call_id: 'tc2', kind: 'customer', op: 'get_customer', params: { id: 'c1' } } as unknown as Parameters<typeof applyStreamEvent>[1] extends infer E ? E extends { kind: 'card', card: infer R } ? R : never : never

    let state = applyStreamEvent(null, { kind: 'action', action: action1, run: 'r1' })
    state = applyStreamEvent(state, { kind: 'action', action: action1, run: 'r1' })
    state = applyStreamEvent(state, { kind: 'choices', card: choice1, run: 'r1' })
    state = applyStreamEvent(state, { kind: 'card', card: card1, run: 'r1' })
    expect(state?.actions).toHaveLength(1)
    expect(state?.choices).toHaveLength(1)
    expect(state?.cards).toHaveLength(1)

    const cleared = applyStreamEvent(state, { kind: 'reset', run: 'r1' })
    expect(cleared).toEqual({ text: '', tool: '', plan: [], run: 'r1' })
  })
})
