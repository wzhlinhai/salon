import { describe, expect, it } from 'vitest'
import { coreRules, memoryFileLabel, memoryVersionLabel, utf8Bytes } from '~/utils/aiMemory'

describe('memoryFileLabel', () => {
  it('笔记、进行中和已经告诉过的各有叫法', () => {
    expect(memoryFileLabel('notes/coupon_rules.md')).toBe('笔记 · coupon rules')
    expect(memoryFileLabel('progress/coupon-12ab.md')).toBe('进行中 · coupon 12ab')
    expect(memoryFileLabel('reported.md')).toBe('已告知事项')
    expect(memoryFileLabel('core.md')).toBe('常驻规则（AI 总结）')
  })

  it('认不出的路径原样显示', () => {
    expect(memoryFileLabel('index.md')).toBe('index.md')
  })
})

describe('coreRules', () => {
  it('去掉减号和末尾的主题页路径，空行不要', () => {
    expect(coreRules('- 团购券先找核销的人（topics/coupon.md）\n\n- 提醒早上发（topics/remind_time.md）\n')).toEqual(['团购券先找核销的人', '提醒早上发'])
  })

  it('规矩中间的括号不动，没有路径的行原样留着', () => {
    expect(coreRules('- 烫染（含护理）先问过敏\n- 先问再做')).toEqual(['烫染（含护理）先问过敏', '先问再做'])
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
    expect(memoryVersionLabel({ action: 'overwrite', origin: 'manual', actor_name: '店长', existed: true })).toBe('店长修改了')
    expect(memoryVersionLabel({ action: 'consolidate', origin: 'consolidate', actor_name: '', existed: true })).toBe('AI 整理记忆时改写了')
    expect(memoryVersionLabel({ action: 'delete', origin: 'tool', actor_name: '', existed: true })).toBe('AI 做事时删除了')
    expect(memoryVersionLabel({ action: 'overwrite', origin: 'auto', actor_name: '', existed: true })).toBe('AI 记新内容时修改了')
  })

  it('人工改动没有名字时写「有人」；找回删掉的文件另有说法', () => {
    expect(memoryVersionLabel({ action: 'restore', origin: 'manual', actor_name: '', existed: true })).toBe('有人恢复了旧版')
    expect(memoryVersionLabel({ action: 'restore', origin: 'manual', actor_name: '店长', existed: false })).toBe('店长恢复了已删除的文件')
  })
})
