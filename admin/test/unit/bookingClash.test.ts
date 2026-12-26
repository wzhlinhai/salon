import { describe, expect, it } from 'vitest'
import { lateText } from '~/utils/bookingClash'

const at = (clock: string) => `2026-12-12T${clock}:00+08:00`

describe('lateText', () => {
  it('没撞上什么时不写', () => {
    expect(lateText([])).toBe('')
  })

  it('写会晚几分和哪一条预约', () => {
    expect(lateText([{ startsAt: at('15:00'), until: at('15:15'), who: '黄梓涵' }])).toBe('将延迟 15 分钟（15:00 黄梓涵）')
  })

  it('不满一分钟按一分钟算', () => {
    expect(lateText([{ startsAt: at('15:00'), until: '2026-12-12T15:00:20+08:00', who: '黄梓涵' }])).toBe('将延迟 1 分钟（15:00 黄梓涵）')
  })

  it('撞上几条时写最早的那条，后面说还有几条', () => {
    expect(lateText([
      { startsAt: at('15:30'), until: at('16:00'), who: '私约' },
      { startsAt: at('15:00'), until: at('16:00'), who: '黄梓涵' },
      { startsAt: at('15:45'), until: at('16:00'), who: '李一' }
    ])).toBe('将延迟 60 分钟（15:00 黄梓涵，另有 2 条）')
  })

  it('晚不出来的不写，也不算进还有几条', () => {
    expect(lateText([{ startsAt: at('15:00'), until: at('15:00'), who: '黄梓涵' }])).toBe('')
    expect(lateText([
      { startsAt: at('14:00'), until: at('13:50'), who: '李一' },
      { startsAt: at('15:00'), until: at('15:10'), who: '黄梓涵' }
    ])).toBe('将延迟 10 分钟（15:00 黄梓涵）')
  })
})
