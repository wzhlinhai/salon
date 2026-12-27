import { describe, expect, it } from 'vitest'
import { pendingDays } from '../../app/utils/pendingDays'

const close = (business_date: string) => ({ business_date }) as Parameters<typeof pendingDays>[0]['items'][number]

describe('还没日结的日子', () => {
  it('只留有营业、没日结、没封账的，早的在前', () => {
    expect(pendingDays({
      business_days: ['2026-12-25', '2026-12-20', '2026-12-22', '2026-12-24'],
      items: [close('2026-12-24')],
      sealed_through: '2026-12-20'
    })).toEqual(['2026-12-22', '2026-12-25'])
  })

  it('从没封过账时，没日结的都算', () => {
    expect(pendingDays({ business_days: ['2026-12-20'], items: [], sealed_through: null })).toEqual(['2026-12-20'])
  })
})
