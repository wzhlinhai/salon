import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { GREETINGS, greetingAt } from '~/utils/greeting'

const at = (time: string, day = '2026-12-30') => greetingAt(new Date(`${day}T${time}:00+08:00`))

describe('greetingAt', () => {
  it('按门店的钟点分段，边界归后一段', () => {
    expect(at('00:30')).toBe('夜深了，早点歇')
    expect(at('04:59')).toBe('夜深了，早点歇')
    expect(at('05:00')).toBe('早上好，起得真早')
    expect(at('12:00')).toBe('中午好，吃了吗？')
    expect(at('21:59')).toBe('晚上好，辛苦了')
    expect(at('22:00')).toBe('晚上好，夜猫子')
    expect(at('23:59')).toBe('晚上好，夜猫子')
  })

  it('隔天换一句', () => {
    expect(at('20:00', '2026-12-31')).toBe('晚上好，还在忙？')
  })

  it('一行放得下，用到的字都切进了字体', () => {
    const css = readFileSync(new URL('../../app/assets/css/main.css', import.meta.url), 'utf8')
    const range = css.match(/font-family: "Greeting";[^}]*unicode-range: ([^;]+);/)![1]!
    const has = new Set(range.split(',').map(code => String.fromCodePoint(parseInt(code.trim().slice(2), 16))))
    for (const line of GREETINGS.flatMap(([, lines]) => lines)) {
      expect(line.length, line).toBeLessThanOrEqual(8)
      expect([...line].filter(char => !has.has(char)), line).toEqual([])
    }
  })
})
