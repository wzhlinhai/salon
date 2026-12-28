import { describe, expect, it, vi } from 'vitest'
import { isRead, warmStore } from '../../app/utils/warm'

describe('提前读', () => {
  it('同样的读取接着用一次，第二次重新读；没写的字段和字段顺序不影响', () => {
    const store = warmStore<string>()
    const start = vi.fn(() => '结果')
    store.put('/x', { a: 1, b: 2, c: undefined }, start)
    store.put('/x', { b: 2, a: 1 }, start)
    expect(start).toHaveBeenCalledTimes(1)
    expect(store.take('/x', { b: 2, a: 1 })).toBe('结果')
    expect(store.take('/x', { b: 2, a: 1 })).toBeUndefined()
  })

  it('内容不同、过了几秒、清空后都不接着用', () => {
    let now = 0
    const store = warmStore<string>(() => now)
    store.put('/x', { id: '1' }, () => '一')
    expect(store.take('/x', { id: '2' })).toBeUndefined()
    now = 5001
    expect(store.take('/x', { id: '1' })).toBeUndefined()
    store.put('/x', { id: '1' }, () => '一')
    store.clear()
    expect(store.take('/x', { id: '1' })).toBeUndefined()
  })

  it('不认识的接口一律当成写', () => {
    expect(isRead('/api/ops/get_customer')).toBe(true)
    expect(isRead('/api/ops/list_staff')).toBe(true)
    expect(isRead('/api/ops/checkout')).toBe(false)
    expect(isRead('/api/auth/login')).toBe(false)
  })
})
