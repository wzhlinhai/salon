import { describe, expect, it } from 'vitest'
import { memoryFileLabel, memoryVersionLabel, utf8Bytes } from '~/utils/aiMemory'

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

describe('memoryVersionLabel', () => {
  it('写出谁做了什么', () => {
    expect(memoryVersionLabel({ action: 'overwrite', origin: 'manual', actor_name: '店长', existed: true })).toBe('店长改了')
    expect(memoryVersionLabel({ action: 'consolidate', origin: 'consolidate', actor_name: '', existed: true })).toBe('AI 整理记忆时改写了')
    expect(memoryVersionLabel({ action: 'delete', origin: 'tool', actor_name: '', existed: true })).toBe('AI 做事时删了')
    expect(memoryVersionLabel({ action: 'overwrite', origin: 'auto', actor_name: '', existed: true })).toBe('AI 记新内容时改了')
  })

  it('人工改动没有名字时写「有人」；找回删掉的文件另有说法', () => {
    expect(memoryVersionLabel({ action: 'restore', origin: 'manual', actor_name: '', existed: true })).toBe('有人恢复了旧版')
    expect(memoryVersionLabel({ action: 'restore', origin: 'manual', actor_name: '店长', existed: false })).toBe('店长找回了删掉的文件')
  })
})
