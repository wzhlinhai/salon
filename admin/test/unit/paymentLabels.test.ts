import { describe, expect, it } from 'vitest'
import { offSiteText } from '~/utils/paymentLabels'

describe('offSiteText', () => {
  const line = (label: string, amount: string) => ({ label, amount })

  it('一两种写名字和金额，再多只写合计', () => {
    expect(offSiteText([])).toBe('')
    expect(offSiteText([line('团购', '74.70')])).toBe('另有团购 ¥74.70')
    expect(offSiteText([line('团购', '74.70'), line('挂账', '10.00')])).toBe('另有团购 ¥74.70、挂账 ¥10.00')
    expect(offSiteText([line('团购', '0.10'), line('挂账', '0.20'), line('红包', '5.00')])).toBe('另有非现场 3 种，共 ¥5.30')
  })
})
