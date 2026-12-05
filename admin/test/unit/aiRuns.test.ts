import { describe, expect, it } from 'vitest'
import { runCostText, runPlanText, runTitle, runUsageText } from '~/utils/aiRuns'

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

describe('runCostText', () => {
  const base = { calls: 2, input_tokens: 1200, cached_input_tokens: 0, output_tokens: 300 }

  it('没调过模型不写', () => {
    expect(runCostText({ ...base, calls: 0, estimated_cost: null })).toBe('')
  })

  it('估不出花费写未估算，不写 0', () => {
    expect(runCostText({ ...base, estimated_cost: null })).toBe('花费未估算')
  })

  it('估出花费写人民币', () => {
    expect(runCostText({ ...base, estimated_cost: '0.0123' })).toBe('¥0.0123')
  })
})

describe('runUsageText', () => {
  it('写调用次数、输入（含缓存命中）、输出和花费', () => {
    expect(runUsageText({ calls: 3, input_tokens: 12000, cached_input_tokens: 8000, output_tokens: 450, estimated_cost: '0.0050' }))
      .toBe('调了 3 次模型 · 输入 12,000 token（缓存命中 8,000） · 输出 450 token · ¥0.0050')
  })

  it('没调过模型不写', () => {
    expect(runUsageText({ calls: 0, input_tokens: 0, cached_input_tokens: 0, output_tokens: 0, estimated_cost: null })).toBe('')
  })
})
