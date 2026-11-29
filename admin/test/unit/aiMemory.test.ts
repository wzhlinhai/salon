import { describe, expect, it } from 'vitest'
import { memoryFileLabel, utf8Bytes } from '~/utils/aiMemory'

describe('memoryFileLabel', () => {
  it('笔记、进行中和已经告诉过的各有叫法', () => {
    expect(memoryFileLabel('notes/coupon_rules.md')).toBe('笔记 · coupon rules')
    expect(memoryFileLabel('progress/coupon-12ab.md')).toBe('进行中 · coupon 12ab')
    expect(memoryFileLabel('reported.md')).toBe('已经告诉过的')
  })

  it('认不出的路径原样显示', () => {
    expect(memoryFileLabel('index.md')).toBe('index.md')
  })
})

describe('utf8Bytes', () => {
  it('中文一个字算 3 个字节', () => {
    expect(utf8Bytes('ab')).toBe(2)
    expect(utf8Bytes('规矩')).toBe(6)
  })
})
