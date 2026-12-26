import { describe, expect, it } from 'vitest'
import { commonItems, searchItems } from '../../app/utils/commonItems'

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

describe('searchItems', () => {
  const list = [{ name: '剪发', aliases: ['洗剪吹'] }, { name: 'SPA 护理', aliases: [] }]
  const names = (query: string) => searchItems(list, query).map(item => item.name)
  it('名字和别名都能搜，不分大小写和前后空格', () => {
    expect(names('剪发')).toEqual(['剪发'])
    expect(names('洗剪')).toEqual(['剪发'])
    expect(names(' spa ')).toEqual(['SPA 护理'])
  })
  it('没打字或没有匹配时是空的', () => {
    expect(names('  ')).toEqual([])
    expect(names('烫发')).toEqual([])
  })
})
