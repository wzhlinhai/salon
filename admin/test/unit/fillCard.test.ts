import { describe, expect, it } from 'vitest'
import { fieldQuestion, fillCardState } from '~/utils/fillCard'
import type { FillCard } from '~/utils/fillCard'

describe('fillCardState 和 fieldQuestion', () => {
  const card: FillCard = { op: 'fill_order', fields: [] }
  it('有草稿是起好了，有待点选的槽位是要选，都没有是还缺东西要在对话里说', () => {
    expect(fillCardState({ ...card, draft_id: 'd1' })).toBe('drafted')
    expect(fillCardState({ ...card, fields: [{ path: 'customer', text: '王姐', candidates: [] }] })).toBe('choose')
    expect(fillCardState({ ...card, ask: '「剪发」谁做？' })).toBe('ask')
  })

  it('按槽位问', () => {
    expect(fieldQuestion({ path: 'customer', text: '王姐', candidates: [] })).toBe('请选择「王姐」对应的人员')
    expect(fieldQuestion({ path: 'gender', text: '男客还是女客', candidates: [] })).toBe('请选择男客或女客')
    expect(fieldQuestion({ path: 'items[0].item', text: '剪发', candidates: [] })).toBe('请选择「剪发」对应的选项')
    expect(fieldQuestion({ path: 'items[0].staff[0].who', text: '阿峰', candidates: [] })).toBe('请选择「阿峰」对应的人员')
    expect(fieldQuestion({ path: 'staff', text: '小李', candidates: [] })).toBe('请选择「小李」对应的人员')
    expect(fieldQuestion({ path: 'items[1]', text: '洗头', candidates: [] })).toBe('请选择「洗头」对应的选项')
    expect(fieldQuestion({ path: 'appointment', text: '王姐的预约', question: '改哪一个预约？', candidates: [] })).toBe('改哪一个预约？')
    expect(fieldQuestion({ path: 'items[0].staff[0].who', text: '大工', question: '「剪发」谁做？', candidates: [] })).toBe('「剪发」谁做？')
  })
})
