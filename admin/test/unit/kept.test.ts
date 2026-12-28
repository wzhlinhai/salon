import { ref } from 'vue'
import { describe, expect, it } from 'vitest'
import { keptState, keptStore } from '../../app/utils/kept'

describe('再打开时先摆上次的', () => {
  it('读到过的再打开就有，换了参数或过了 5 分钟就没有', () => {
    let now = 0
    const store = keptStore(() => now)
    const first = ref<string[]>([])
    const page = keptState(store, () => '十二月', { list: first })
    expect(page.restored).toBe(false)
    first.value = ['阿杰']
    page.save()
    first.value.push('后来加的')

    const again = ref<string[]>([])
    expect(keptState(store, () => '十二月', { list: again }).restored).toBe(true)
    expect(again.value).toEqual(['阿杰'])

    const other = ref<string[]>([])
    expect(keptState(store, () => '十一月', { list: other }).restored).toBe(false)
    expect(other.value).toEqual([])

    now = 5 * 60_000 + 1
    expect(keptState(store, () => '十二月', { list: ref([]) }).restored).toBe(false)
  })

  it('这次没读到就撤掉旧的；已经读到过新的，再失败不动它', () => {
    const store = keptStore()
    const seed = ref(1)
    keptState(store, () => 'a', { seed }).save()

    const stale = ref(0)
    const page = keptState(store, () => 'a', { seed: stale })
    expect(stale.value).toBe(1)
    page.drop()
    expect(stale.value).toBe(0)
    expect(store.get('a')).toBeUndefined()

    stale.value = 2
    page.save()
    page.drop()
    expect(stale.value).toBe(2)
  })

  it('清空后什么都不留', () => {
    const store = keptStore()
    store.set('a', { seed: 1 })
    store.clear()
    expect(store.get('a')).toBeUndefined()
  })
})
