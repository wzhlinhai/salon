import { describe, expect, it } from 'vitest'
import { isChemical } from '../../app/utils/safetyLabels'

describe('isChemical', () => {
  it('有一项是染或烫就算；剪吹、护理和不认识的项目不算', () => {
    const kinds = { cut: 'cut', dye: 'dye', perm: 'perm', care: 'care' }
    expect(isChemical(kinds, ['cut', 'dye'])).toBe(true)
    expect(isChemical(kinds, ['perm'])).toBe(true)
    expect(isChemical(kinds, ['cut', 'care', 'unknown'])).toBe(false)
    expect(isChemical(kinds, [])).toBe(false)
  })
})
