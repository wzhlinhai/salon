import { describe, expect, it } from 'vitest'
import { isImeKey } from '~/utils/ime'

describe('isImeKey', () => {
  it('选字中的按键归输入法', () => {
    expect(isImeKey({ isComposing: true, keyCode: 13 })).toBe(true)
  })

  it('Safari 选字结束后才到的回车只剩 keyCode 229，也归输入法', () => {
    expect(isImeKey({ isComposing: false, keyCode: 229 })).toBe(true)
  })

  it('普通回车不归输入法', () => {
    expect(isImeKey({ isComposing: false, keyCode: 13 })).toBe(false)
  })
})
