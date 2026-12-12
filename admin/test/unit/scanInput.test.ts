import { describe, expect, it } from 'vitest'
import { scanIntent, scanQuery } from '~/utils/scanInput'

describe('scanIntent', () => {
  it('含汉字的是名字', () => {
    expect(scanIntent('黄梓涵')).toBe('name')
    expect(scanIntent('张姐 0735')).toBe('name')
  })

  it('4 位数字是手机尾号，1 开头的 11 位是手机号', () => {
    expect(scanIntent('0735')).toBe('tail')
    expect(scanIntent('138 0013 8000')).toBe('phone')
    expect(scanIntent('138-0013-8000')).toBe('phone')
  })

  it('其余数字和字母当券码，也照样查人', () => {
    expect(scanIntent('1234567890')).toBe('code')
    expect(scanIntent('1234567890123')).toBe('code')
    expect(scanIntent('23800138000')).toBe('code')
    expect(scanIntent('MT8F2K')).toBe('code')
  })
})

describe('scanQuery', () => {
  it('号码去掉空格和横线，名字只去头尾空白', () => {
    expect(scanQuery(' 138 0013-8000 ')).toBe('13800138000')
    expect(scanQuery(' 黄 梓涵 ')).toBe('黄 梓涵')
  })
})
