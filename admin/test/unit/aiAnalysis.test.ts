import { describe, expect, it } from 'vitest'
import { analysisSummary, datasetLabel } from '~/utils/aiAnalysis'

describe('analysisSummary', () => {
  it('数据集名翻成店里的说法，用顿号连起来', () => {
    expect(analysisSummary({ datasets: ['orders', 'card_ledger'], exit_code: 0, timed_out: false })).toBe('AI 写代码分析了订单、卡余额变动数据')
  })

  it('超时和代码出错补一句', () => {
    expect(analysisSummary({ datasets: ['payments'], exit_code: 0, timed_out: true })).toBe('AI 写代码分析了收款数据（超时没跑完）')
    expect(analysisSummary({ datasets: ['payments'], exit_code: 1, timed_out: false })).toBe('AI 写代码分析了收款数据（代码出错）')
  })

  it('没有数据集名时不留空的顿号', () => {
    expect(analysisSummary({ datasets: [], exit_code: 0, timed_out: false })).toBe('AI 写代码分析了数据')
  })
})

describe('datasetLabel', () => {
  it('后端的九个数据集都有中文名，没见过的原样显示', () => {
    for (const name of ['orders', 'order_items', 'items', 'payments', 'performance', 'staff', 'customers', 'cards', 'card_ledger']) {
      expect(datasetLabel(name)).not.toBe(name)
    }
    expect(datasetLabel('new_thing')).toBe('new_thing')
  })
})
