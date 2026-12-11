import { describe, expect, it } from 'vitest'
import { cleanPageContext } from '~/utils/pageContext'

const id = '0b6f3c1e-5d1a-4c47-9a8e-2f1d3b4c5a6e'

describe('cleanPageContext', () => {
  it('格式对的原样带上', () => {
    expect(cleanPageContext({ page: '预约看板', date: '2026-12-11', kind: 'appointment', id }))
      .toEqual({ page: '预约看板', date: '2026-12-11', kind: 'appointment', id })
  })

  it('格式不对的部分丢掉，不让整句话发不出去', () => {
    expect(cleanPageContext({ page: '顾客档案', kind: 'customer', id: 'new' })).toEqual({ page: '顾客档案' })
    expect(cleanPageContext({ page: '<b>页面</b>', date: '12/11' })).toBeUndefined()
    expect(cleanPageContext({ page: '收银台', id })).toEqual({ page: '收银台' })
  })

  it('没有内容就不带', () => {
    expect(cleanPageContext(undefined)).toBeUndefined()
    expect(cleanPageContext({})).toBeUndefined()
  })
})
