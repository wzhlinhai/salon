import { describe, expect, it } from 'vitest'
import { parseSSE } from '~/utils/aiStream'

describe('parseSSE', () => {
  it('按空行拆事件，认 delta、tool、reset、done', () => {
    const { events, rest } = parseSSE('event: delta\ndata: {"text":"你好"}\n\nevent: tool\ndata: {"label":"查顾客"}\n\nevent: reset\ndata: {}\n\nevent: done\ndata: {}\n\n')
    expect(events).toEqual([{ kind: 'delta', text: '你好' }, { kind: 'tool', label: '查顾客' }, { kind: 'reset' }, { kind: 'done' }])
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
    expect(parseSSE('event: done\r\ndata: {}\r\n\r\n').events).toEqual([{ kind: 'done' }])
  })

  it('plan 是整份清单，状态不对的步骤丢掉', () => {
    const { events } = parseSSE('event: plan\ndata: {"items":[{"step":"查预约","status":"done"},{"step":"回话","status":"in_progress"},{"step":"坏","status":"x"}]}\n\n')
    expect(events).toEqual([{ kind: 'plan', items: [{ step: '查预约', status: 'done' }, { step: '回话', status: 'in_progress' }] }])
  })
})
