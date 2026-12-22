import { describe, expect, it } from 'vitest'
import { autoSealText } from '../../app/utils/autoSeal'

const auto = (over = {}) => ({ days: 3, resumes_on: null, open_order_date: null, ...over })

describe('autoSealText', () => {
  it('写明这天哪天自动封账', () => {
    expect(autoSealText('2026-10-09', '2026-10-10', auto())).toEqual({ text: '10月13日自动封账，之后不能再改价、撤单、补录', blocked: false })
  })
  it('已经到期、等下一轮的日子不写过去的日期', () => {
    expect(autoSealText('2026-10-06', '2026-10-10', auto()).text).toBe('即将自动封账')
    expect(autoSealText('2026-10-07', '2026-10-10', auto()).text).toContain('10月11日')
  })
  it('撤销封账后写恢复的日子', () => {
    expect(autoSealText('2026-10-06', '2026-10-10', auto({ resumes_on: '2026-10-14' })).text).toContain('10月14日')
    expect(autoSealText('2026-10-12', '2026-10-13', auto({ resumes_on: '2026-10-14' })).text).toContain('10月16日')
  })
  it('只有过期的挂单才说封账被挡住', () => {
    expect(autoSealText('2026-10-09', '2026-10-10', auto({ open_order_date: '2026-10-06' }))).toEqual({ text: '10月6日还有挂单没结，结掉或撤掉后才会自动封账', blocked: true })
    expect(autoSealText('2026-10-09', '2026-10-10', auto({ open_order_date: '2026-10-07' })).blocked).toBe(false)
    expect(autoSealText('2026-10-05', '2026-10-10', auto({ open_order_date: '2026-10-06' })).blocked).toBe(false)
  })
})
