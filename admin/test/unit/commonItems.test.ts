import { describe, expect, it } from 'vitest'
import { commonItems } from '../../app/utils/commonItems'

const items = ['a', 'b', 'c', 'd', 'e', 'f', 'g', 'h'].map(id => ({ id }))
const ids = (times: [string, number][], picked: string[] = []) => commonItems(items, new Map(times), picked).map(item => item.id).join('')

describe('commonItems', () => {
  it('做得多的排前面，只取六个', () => {
    expect(ids([['h', 9], ['c', 3]])).toBe('hcabde')
  })
  it('没有次数时照列表顺序', () => {
    expect(ids([])).toBe('abcdef')
  })
  it('常用之外选中的补在后面，常用里选中的不重复', () => {
    expect(ids([], ['h', 'a'])).toBe('abcdefh')
  })
})
