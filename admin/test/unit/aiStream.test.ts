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
})
