import { describe, expect, it } from 'vitest'
import { runPlanText, runTitle } from '~/utils/aiRuns'

describe('runTitle', () => {
  it('对象在前，事件按出现顺序接在后面', () => {
    expect(runTitle({ subject: { kind: 'aftersale' }, events: { kinds: ['aftersale_created', 'draft_resolved'] } }))
      .toBe('售后单 · 新售后单、草稿处理完')
  })

  it('认不出的种类原样显示', () => {
    expect(runTitle({ subject: { kind: 'new_thing' }, events: { kinds: ['new_event'] } })).toBe('new_thing · new_event')
  })

  it('没有对象也没有事件时有个叫法', () => {
    expect(runTitle({ subject: null, events: { kinds: [] } })).toBe('AI 自己的一次运行')
  })
})

describe('runPlanText', () => {
  it('没有清单不写，有清单写进度', () => {
    expect(runPlanText({ total: 0, done: 0 })).toBe('')
    expect(runPlanText({ total: 5, done: 2 })).toBe('计划 2/5')
  })
})
