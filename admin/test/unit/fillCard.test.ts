import { describe, expect, it } from 'vitest'
import { applyChoice, fieldQuestion, fillCardState } from '~/utils/fillCard'
import type { FillCard, OrderSlots } from '~/utils/fillCard'

const slots: OrderSlots = {
  customer: { text: '王姐' },
  items: [{ item: { text: '剪发' }, staff: [{ who: { text: '阿峰' } }, { who: { text: '小李' } }] }]
}

describe('applyChoice', () => {
  it('把编号填进路径指的引用，不改原来那份', () => {
    const next = applyChoice(slots, 'customer', 'c1')
    expect(next?.customer).toEqual({ text: '王姐', id: 'c1' })
    expect(slots.customer?.id).toBeUndefined()
    expect(applyChoice(slots, 'items[0].item', 'i1')?.items?.[0]?.item.id).toBe('i1')
    expect(applyChoice(slots, 'items[0].staff[1].who', 's2')?.items?.[0]?.staff?.[1]?.who.id).toBe('s2')
  })

  it('性别填值，只认 male、female', () => {
    expect(applyChoice(slots, 'gender', 'female')?.gender).toBe('female')
    expect(applyChoice(slots, 'gender', 'x')).toBeNull()
  })

  it('路径对不上返回 null', () => {
    expect(applyChoice(slots, 'items[3].item', 'i1')).toBeNull()
    expect(applyChoice(slots, 'items[0].staff[5].who', 's1')).toBeNull()
    expect(applyChoice({ items: [] }, 'customer', 'c1')).toBeNull()
    expect(applyChoice(slots, 'payments', 'x')).toBeNull()
  })
})

describe('fillCardState 和 fieldQuestion', () => {
  const card: FillCard = { op: 'fill_order', slots, fields: [] }
  it('有草稿是起好了，有待点选的槽位是要选，都没有是还缺东西要在对话里说', () => {
    expect(fillCardState({ ...card, draft_id: 'd1' })).toBe('drafted')
    expect(fillCardState({ ...card, fields: [{ path: 'customer', text: '王姐', candidates: [] }] })).toBe('choose')
    expect(fillCardState({ ...card, ask: '「剪发」谁做？' })).toBe('ask')
  })

  it('按槽位问', () => {
    expect(fieldQuestion({ path: 'customer', text: '王姐', candidates: [] })).toBe('「王姐」是哪位？')
    expect(fieldQuestion({ path: 'gender', text: '男客还是女客', candidates: [] })).toBe('是男客还是女客？')
    expect(fieldQuestion({ path: 'items[0].item', text: '剪发', candidates: [] })).toBe('「剪发」是哪个？')
    expect(fieldQuestion({ path: 'items[0].staff[0].who', text: '阿峰', candidates: [] })).toBe('「阿峰」是哪位？')
    expect(fieldQuestion({ path: 'items[0].staff[0].who', text: '大工', question: '「剪发」谁做？', candidates: [] })).toBe('「剪发」谁做？')
  })
})
