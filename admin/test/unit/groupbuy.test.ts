import { describe, expect, it } from 'vitest'
import { dealChoice } from '~/utils/groupbuy'

const NONE = '__none__'
const deal = (id: string, active = true) => ({ id, name: `商品${id}`, purchase_price: '59.00', active })

describe('dealChoice', () => {
  it('只有一个启用的商品时替前台选上', () => {
    const choice = dealChoice([deal('a'), deal('b', false)], NONE)
    expect(choice.initial).toBe('a')
    expect(choice.items).toEqual([{ label: '商品a（购买价 59.00）', value: 'a' }])
  })

  it('两个及以上不默认，第一行是「选择团购商品」', () => {
    const choice = dealChoice([deal('a'), deal('b')], NONE)
    expect(choice.initial).toBe(NONE)
    expect(choice.items.map(i => i.value)).toEqual([NONE, 'a', 'b'])
    expect(choice.items[0]?.label).toBe('选择团购商品')
  })

  it('没有启用的商品时什么也不选', () => {
    expect(dealChoice([deal('a', false)], NONE)).toEqual({ initial: NONE, items: [] })
  })
})
